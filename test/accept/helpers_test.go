// Package accept_test 是验收测试：网关（新核心 + 转换器）→ 假 Codex 服务。配置只用选项：codex 上游的
// model_map 同 examples/codex（claude-* → gpt-6.1-sol），删计费头、错误表是 Codex 转换器的默认值；
// 客户端回复用 testsupport/claudesse 严格检查。
//
// 真实抓包在 testdata/private/cap/（含用户对话，不提交）。没有这个目录时，用抓包的测试跳过。
package accept_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"rosetta/app"
	"rosetta/store"
	"rosetta/store/sqlite"
	"rosetta/testsupport/claudesse"
	"rosetta/testsupport/fakecodex"
	"rosetta/testsupport/pluginids"
)

const testKey = "accept-client-key"

// capDir 是真实抓包目录。
const capDir = "../../testdata/private/cap"

// capture 是一个抓包：文件名、解析好的请求体、请求体原文。
type capture struct {
	Name string
	Body map[string]any
	Raw  []byte
}

// loadCaptures 读全部抓包，按文件名排序。没有目录时跳过测试。
func loadCaptures(t testing.TB) []capture {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(capDir, "*.json"))
	if len(files) == 0 {
		t.Skipf("没有真实抓包（%s），跳过", capDir)
	}
	sort.Strings(files)
	out := make([]capture, 0, len(files))
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatalf("%s：%v", f, err)
		}
		out = append(out, capture{Name: strings.TrimSuffix(filepath.Base(f), ".json"), Body: m, Raw: b})
	}
	return out
}

// env 是一套环境：假 Codex 服务 + 网关。
type env struct {
	t   testing.TB
	fc  *fakecodex.Server
	gw  *app.Gateway
	dir string
}

// envOpt 是建环境的选项。
type envOpt struct {
	accounts []string
	options  string       // codex 上游 options 里另加的键（流式写法，例：system_prompt: {prepend: [甲]}）
	client   *http.Client // 不为空时执行器用它（测性能用，不走网络）
}

func newEnv(t testing.TB, o envOpt) *env {
	t.Helper()
	e := &env{t: t, fc: fakecodex.New(t), dir: t.TempDir()}
	opts := `model_map: {"claude-*": gpt-6.1-sol}`
	if !strings.Contains(o.options, "transport:") {
		opts += ", transport: websocket" // 订阅号的官方形状：WebSocket（假上游不是 chatgpt.com，所以写明）
	}
	if o.options != "" {
		opts += ", " + o.options
	}
	var b strings.Builder
	b.WriteString("listen: 127.0.0.1:0\ndatabase: data/rosetta.db\n")
	fmt.Fprintf(&b, "plugin_settings:\n  openai: {models: [\"gpt-*\"], base_url: %q, token_url: %q, %s}\n",
		e.fc.URL+"/backend-api/codex", e.fc.URL+"/oauth/token", opts)
	b.WriteString("limits: {first_byte_timeout: 10s, idle_timeout: 10s, max_retry_wait: 1s}\n")
	e.write("rosetta.yaml", b.String())
	e.seed(o.accounts)
	pluginids.Seed(t, e.dir)
	gw, err := app.New(e.dir, app.Options{Poll: -1, Client: o.client})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = gw.Close() })
	e.gw = gw
	return e
}

func (e *env) write(name, body string) {
	p := filepath.Join(e.dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		e.t.Fatal(err)
	}
}

// seed 在临时目录的数据库里加 key tester 和账号。凭据是假的，1 小时后过期（不会触发刷新）。
func (e *env) seed(accounts []string) {
	ctx := context.Background()
	st, err := sqlite.Open(ctx, filepath.Join(e.dir, "data", "rosetta.db"))
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	if err := st.AddUser(ctx, store.User{Name: "tester", Enabled: true}); err != nil {
		e.t.Fatal(err)
	}
	if err := st.AddKey(ctx, store.Key{Name: "tester", SHA256: sha256.Sum256([]byte(testKey)), User: "tester"}); err != nil {
		e.t.Fatal(err)
	}
	for _, a := range accounts {
		c := store.Credential{AccessToken: "test-access-" + a, RefreshToken: "test-refresh-" + a, AccountID: "acct-" + a,
			ExpiresAt: time.Now().Add(time.Hour), State: store.StateOK}
		if err := st.AddAccount(ctx, store.Account{ID: a, Plugin: "openai", Enabled: true}, c); err != nil {
			e.t.Fatal(err)
		}
	}
}

// reply 是客户端收到的回复。
type reply struct {
	Status int
	Header http.Header
	Body   []byte
}

// post 直接调网关的 Handler（不经网络），返回完整回复。
func (e *env) post(body []byte) reply {
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Api-Key", testKey)
	rec := httptest.NewRecorder()
	e.gw.Handler.ServeHTTP(rec, req)
	return reply{Status: rec.Code, Header: rec.Header(), Body: rec.Body.Bytes()}
}

// stream 检查回复是合法的 claude 格式 SSE，返回拼好的回复。
func stream(t testing.TB, r reply) *claudesse.Message {
	t.Helper()
	if r.Status != http.StatusOK || !strings.HasPrefix(r.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("回复 %d %s：%s", r.Status, r.Header.Get("Content-Type"), short(r.Body))
	}
	evs, err := claudesse.Parse(r.Body)
	if err != nil {
		t.Fatalf("SSE 切不开：%v", err)
	}
	m, err := claudesse.Validate(evs)
	if err != nil {
		t.Fatalf("不是合法的 claude 格式 SSE：%v", err)
	}
	return m
}

// responses 返回假服务收到的模型请求（不含刷新令牌的请求）。
func (e *env) responses() []fakecodex.Recorded {
	var out []fakecodex.Recorded
	for _, r := range e.fc.Requests() {
		if strings.HasSuffix(r.Path, "/responses") {
			out = append(out, r)
		}
	}
	return out
}

func upBody(t testing.TB, r fakecodex.Recorded) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(r.Body, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func mustJSON(t testing.TB, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func short(b []byte) string {
	if len(b) > 300 {
		return string(b[:300]) + "…"
	}
	return string(b)
}

// sseBytes 把假服务的一个回复写成 SSE 字节（测性能时由 RoundTripper 直接回，不走网络）。
func sseBytes(rep fakecodex.Reply) []byte {
	var b bytes.Buffer
	for _, ev := range rep.Events {
		b.WriteString("event: " + ev.Name + "\ndata: " + ev.Data + "\n\n")
	}
	return b.Bytes()
}

// memTransport 不走网络：拨号拿到内存里的一对管道（net.Pipe），另一头是假上游，按顺序回排好的 SSE 回复（HTTP/1.1）。
// 核心发上游的请求照常写成 HTTP/1.1 字节、读回复（带 TLS 档案时是核心自己的 HTTP/1.1 客户端），只是不经过网络栈。
type memTransport struct {
	mu      sync.Mutex
	replies [][]byte
}

// client 是拨号走内存管道的客户端。
func (m *memTransport) client() *http.Client {
	return &http.Client{Transport: &http.Transport{Proxy: nil, DisableCompression: true,
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			c, s := net.Pipe()
			go m.serve(s)
			return c, nil
		}}}
}

// serve 是假上游：一条连接上一个接一个地读请求、回回复。
func (m *memTransport) serve(c net.Conn) {
	defer func() { _ = c.Close() }()
	br := bufio.NewReader(c)
	for {
		r, err := http.ReadRequest(br)
		if err != nil {
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
		m.mu.Lock()
		var body []byte
		if len(m.replies) > 0 {
			body, m.replies = m.replies[0], m.replies[1:]
		}
		m.mu.Unlock()
		head := "HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nContent-Length: " + strconv.Itoa(len(body)) + "\r\n\r\n"
		if _, err := c.Write(append([]byte(head), body...)); err != nil {
			return
		}
	}
}

func (m *memTransport) push(b []byte) {
	m.mu.Lock()
	m.replies = append(m.replies, b)
	m.mu.Unlock()
}
