package app_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"rosetta/testsupport/fakecodex"
)

// 1B 验收：本机假 Codex 上，同一组场景走新网关（新核心 + 选项），上游收到的请求（路径、请求头、请求体）
// 和客户端收到的回复（状态码、内容类型、报文体）和以前的网关（server + pipeline + 规则）逐字节相同。
// 以前网关的结果在切换前用 ROSETTA_RECORD=1 记进 testdata/golden1b/codex-e2e.json（record1b_test.go，切换时已删）。
// 场景含：Claude → Codex 流式和非流式、工具调用、推理；Responses → Codex 流式（直通）和非流式；
// 401 刷新；换节点（usage_limit）；同节点再试（临时限流）；strip_thinking；上游截断；流里失败；过载换号。

// call 是场景里的一次客户端请求。
type call struct {
	path, body string
}

type scenario struct {
	name     string
	accounts []string
	replies  []fakecodex.Reply
	tokens   []fakecodex.Reply
	calls    []call
}

// 计费头 + Claude 模型名：新网关靠选项和默认值、旧网关靠规则，结果应该一样。
const claudeSystem = `"system":[{"type":"text","text":"x-anthropic-billing-header: cc_version=9.9.9; cch=1;"},{"type":"text","text":"You are a helpful agent."}]`

func claudeReq(stream bool, extra string) call {
	return call{"/v1/messages", fmt.Sprintf(`{"model":"claude-sonnet-4-5","max_tokens":1000,"stream":%v,%s,"messages":[{"role":"user","content":"你好"}]%s}`,
		stream, claudeSystem, extra)}
}

const toolsExtra = `,"tools":[{"name":"read_file","description":"读文件","input_schema":{"type":"object","properties":{"path":{"type":"string"}}}}]`

// thinkingHistory 是带上一轮推理签名的第二轮请求（rs1 包是 codex 的 encrypted_content）。
func thinkingHistory(stream bool) call {
	return call{"/v1/messages", fmt.Sprintf(`{"model":"gpt-6.1-sol","max_tokens":1000,"stream":%v,"messages":[`+
		`{"role":"user","content":"一"},{"role":"assistant","content":[{"type":"thinking","thinking":"想","signature":"sig-x"},{"type":"text","text":"答"}]},`+
		`{"role":"user","content":"二"}]}`, stream)}
}

func respReq(stream bool) call {
	return call{"/v1/responses", fmt.Sprintf(`{"model":"gpt-6.1-sol","stream":%v,"input":"你好","store":true,"metadata":{"a":"b"}}`, stream)}
}

// truncated 是没有 response.completed 就断了的流。
func truncated() fakecodex.Reply {
	r := fakecodex.Text("resp_cut", "半截")
	r.Events = r.Events[:len(r.Events)-2]
	return r
}

// resetAt 是 usage_limit 的重置时刻：固定值，记下的期望值才不随时间变。
var resetAt = time.Unix(4102444800, 0) // 2100-01-01

func scenarios() []scenario {
	ok := fakecodex.Text("resp_1", "你好呀")
	return []scenario{
		{name: "claude-stream", accounts: []string{"cx01"}, replies: []fakecodex.Reply{ok}, calls: []call{claudeReq(true, "")}},
		{name: "claude-nonstream", accounts: []string{"cx01"}, replies: []fakecodex.Reply{ok}, calls: []call{claudeReq(false, "")}},
		{name: "claude-tool", accounts: []string{"cx01"}, replies: []fakecodex.Reply{fakecodex.ToolCall("resp_t", "call_1", "read_file", `{"path":"/tmp/a"}`)},
			calls: []call{claudeReq(true, toolsExtra)}},
		{name: "claude-reasoning", accounts: []string{"cx01"}, replies: []fakecodex.Reply{fakecodex.Reasoning("resp_r", "想了想", "gAAAenc", "答案")},
			calls: []call{claudeReq(true, ""), claudeReq(false, "")}},
		{name: "responses-stream-direct", accounts: []string{"cx01"}, replies: []fakecodex.Reply{ok}, calls: []call{respReq(true)}},
		{name: "responses-nonstream", accounts: []string{"cx01"}, replies: []fakecodex.Reply{ok}, calls: []call{respReq(false)}},
		{name: "401-refresh", accounts: []string{"cx01"}, replies: []fakecodex.Reply{fakecodex.Unauthorized(), ok},
			tokens: []fakecodex.Reply{fakecodex.Token("new-access", "new-refresh", "acct-cx01", time.Hour)}, calls: []call{claudeReq(true, "")}},
		{name: "usage-limit-switch", accounts: []string{"cx01", "cx02"}, replies: []fakecodex.Reply{fakecodex.UsageLimit(429, resetAt, 0), ok},
			calls: []call{claudeReq(true, ""), claudeReq(true, "")}},
		{name: "rate-limited-retry-same", accounts: []string{"cx01"}, replies: []fakecodex.Reply{fakecodex.RateLimited("0"), ok}, calls: []call{claudeReq(true, "")}},
		{name: "strip-thinking", accounts: []string{"cx01"}, replies: []fakecodex.Reply{fakecodex.InvalidEncryptedContent(), ok}, calls: []call{thinkingHistory(true)}},
		{name: "truncated", accounts: []string{"cx01"}, replies: []fakecodex.Reply{truncated()}, calls: []call{claudeReq(true, ""), claudeReq(false, "")}},
		{name: "truncated-direct", accounts: []string{"cx01"}, replies: []fakecodex.Reply{truncated()}, calls: []call{respReq(true)}},
		{name: "stream-failed", accounts: []string{"cx01"}, replies: []fakecodex.Reply{fakecodex.Failed("resp_f", "context_length_exceeded", "太长")},
			calls: []call{claudeReq(true, ""), respReq(true), respReq(false)}},
		{name: "overloaded-switch", accounts: []string{"cx01", "cx02"}, replies: []fakecodex.Reply{fakecodex.Overloaded(false), ok}, calls: []call{claudeReq(false, "")}},
		{name: "all-failed", accounts: []string{"cx01"}, replies: []fakecodex.Reply{fakecodex.ServerError()}, calls: []call{claudeReq(true, ""), respReq(true)}},
	}
}

// observed 是一个场景里看到的全部东西。
type observed struct {
	Upstream []string `json:"upstream"` // 每个上游请求：路径、请求头、请求体
	Client   []string `json:"client"`   // 每个客户端回复：状态码、内容类型、报文体
}

// idPattern 是网关自己生成的请求编号（16 个十六进制字符）出现的地方：上游没给回复编号时用它。两边随机，对照前换成固定串。
var idPattern = regexp.MustCompile(`(msg_|resp_|"id":"|请求编号 )[0-9a-f]{16}\b`)

func run(t *testing.T, e *env, sc scenario) observed {
	e.fc.Push(sc.replies...)
	e.fc.PushToken(sc.tokens...)
	var o observed
	for _, c := range sc.calls {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, e.srv.URL+c.path, strings.NewReader(c.body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Api-Key", testKey)
		req.Header.Set("X-Claude-Code-Session-Id", "sess-e2e-1")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		body := idPattern.ReplaceAllString(string(b), "${1}REQID")
		o.Client = append(o.Client, fmt.Sprintf("%d %s\n%s", res.StatusCode, res.Header.Get("Content-Type"), body))
	}
	for _, r := range e.fc.Requests() {
		h := r.Header.Clone()
		h.Del("Content-Length")
		keys := make([]string, 0, len(h))
		for k := range h {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var hs strings.Builder
		for _, k := range keys {
			fmt.Fprintf(&hs, "%s: %s\n", k, strings.Join(h[k], ", "))
		}
		o.Upstream = append(o.Upstream, fmt.Sprintf("%s\n%s%s", r.Path, hs.String(), r.Body))
	}
	return o
}

const e2eGolden = "testdata/golden1b/codex-e2e.json"

func loadGolden(t *testing.T, path string) map[string]observed {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]observed
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// 第 2 步：Codex 照官方 0.172.0 组装，上游请求有意变了（照官方的握手头、WebSocket 消息；fakecodex 记握手的头和正式请求帧）。
// 上游请求的期望值用 ROSETTA_RECORD2=1 重新生成进 testdata/golden2/codex-e2e.json（待用户批）；客户端回复不许变，照旧和第 1 步的比。
// 请求里按时刻、随机请求编号算的值（UUID、create_time、turn_started_at_unix_ms、服务端形状的编号）对照前换成固定串。
const e2eGolden2 = "testdata/golden2/codex-e2e.json"

var dynPatterns = []struct {
	re  *regexp.Regexp
	rep string
}{
	{regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`), "<uuid>"},
	{regexp.MustCompile(`("create_time":)[0-9.]+`), "${1}<t>"},
	{regexp.MustCompile(`(turn_started_at_unix_ms\\?":)[0-9]+`), "${1}<t>"},
	{regexp.MustCompile(`\b(msg|fc|rs)_[0-9a-f]{50}\b`), "${1}_<id>"},
	{regexp.MustCompile(`(Sec-Websocket-Key: )\S+`), "${1}<key>"},
	{regexp.MustCompile(`(x-codex-ws-stream-request-start-ms\\?":\\?")[0-9]+`), "${1}<t>"},
}

func normalize(s string) string {
	for _, p := range dynPatterns {
		s = p.re.ReplaceAllString(s, p.rep)
	}
	return s
}

func TestCodexE2E(t *testing.T) {
	old := loadGolden(t, e2eGolden)
	if os.Getenv("ROSETTA_RECORD2") == "1" {
		recordE2E(t, old)
		return
	}
	want := loadGolden(t, e2eGolden2)
	n := 0
	for _, sc := range scenarios() {
		t.Run(sc.name, func(t *testing.T) {
			got := runNormalized(t, sc, old)
			w := want[sc.name]
			if len(w.Upstream) != len(got.Upstream) {
				t.Fatalf("上游请求个数不同：期望 %d 新 %d", len(w.Upstream), len(got.Upstream))
			}
			for i := range w.Upstream {
				if w.Upstream[i] != got.Upstream[i] {
					t.Errorf("第 %d 个上游请求不同：\n期望 %s\n新 %s", i+1, w.Upstream[i], got.Upstream[i])
				}
			}
			n += len(w.Upstream) + len(got.Client)
		})
	}
	t.Logf("新网关端到端：%d 个场景，上游请求加客户端回复共 %d 个，逐字节比（上游请求和第 2 步的期望值比，客户端回复和第 1 步的比）", len(scenarios()), n)
}

// runNormalized 跑一个场景：上游请求里的动态值换成固定串；客户端回复和第 1 步的期望值逐字节比（不许变）。
func runNormalized(t *testing.T, sc scenario, old map[string]observed) observed {
	t.Helper()
	o, ok := old[sc.name]
	if !ok {
		t.Fatal("没有记下的期望值")
	}
	got := run(t, newEnv(t, sc.accounts, conf{}), sc)
	for i := range got.Upstream {
		got.Upstream[i] = normalize(got.Upstream[i])
	}
	if len(o.Client) != len(got.Client) {
		t.Fatalf("客户端回复个数不同：旧 %d 新 %d", len(o.Client), len(got.Client))
	}
	for i := range o.Client {
		if o.Client[i] != got.Client[i] {
			t.Errorf("第 %d 个客户端回复不同：\n旧 %s\n新 %s", i+1, o.Client[i], got.Client[i])
		}
	}
	return got
}

// recordE2E 重新生成上游请求的期望值，打出和第 1 步比的差异统计。
func recordE2E(t *testing.T, old map[string]observed) {
	fresh := map[string]observed{}
	stats := map[string]int{}
	n, changed := 0, 0
	for _, sc := range scenarios() {
		t.Run(sc.name, func(t *testing.T) {
			got := runNormalized(t, sc, old)
			fresh[sc.name] = got
			o := old[sc.name]
			if len(o.Upstream) != len(got.Upstream) {
				stats[fmt.Sprintf("上游请求个数变了（%s）", sc.name)]++
			}
			for i := range min(len(o.Upstream), len(got.Upstream)) {
				if o.Upstream[i] != got.Upstream[i] {
					changed++
					upstreamDiff(stats, o.Upstream[i], got.Upstream[i])
				}
			}
			n += len(got.Upstream)
		})
	}
	b, err := json.MarshalIndent(fresh, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll("testdata/golden2", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e2eGolden2, b, 0o644); err != nil {
		t.Fatal(err)
	}
	keys := make([]string, 0, len(stats))
	for k := range stats {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var sb strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&sb, "  %s：%d\n", k, stats[k])
	}
	t.Logf("重新生成 %s：上游请求 %d 个，和第 1 步不同的 %d 个\n%s", e2eGolden2, n, changed, sb.String())
}

// upstreamDiff 统计一个上游请求新旧的差异：请求头的名字（多出、缺少），请求体顶层的键（多出、缺少）。
func upstreamDiff(stats map[string]int, a, b string) {
	parse := func(s string) (map[string]bool, map[string]bool) {
		lines := strings.Split(s, "\n")
		hs, body := map[string]bool{}, map[string]bool{}
		for _, l := range lines[1:] {
			if strings.HasPrefix(l, "{") {
				var m map[string]json.RawMessage
				if json.Unmarshal([]byte(strings.ReplaceAll(l, "<t>", "0")), &m) == nil {
					for k := range m {
						body[k] = true
					}
				}
				break
			}
			if k, _, ok := strings.Cut(l, ": "); ok {
				hs[k] = true
			}
		}
		return hs, body
	}
	ha, ba := parse(a)
	hb, bb := parse(b)
	for k := range hb {
		if !ha[k] {
			stats["请求头 多出 "+k]++
		}
	}
	for k := range ha {
		if !hb[k] {
			stats["请求头 缺少（以前有）"+k]++
		}
	}
	for k := range bb {
		if !ba[k] {
			stats["请求体顶层 多出 "+k]++
		}
	}
	for k := range ba {
		if !bb[k] {
			stats["请求体顶层 缺少（以前有）"+k]++
		}
	}
}

// 401 刷新：刷新只发一次，第二次用新令牌。
func TestNext401Refresh(t *testing.T) {
	e := newEnv(t, []string{"cx01"}, conf{})
	e.fc.Push(fakecodex.Unauthorized(), fakecodex.Text("resp_1", "好"))
	e.fc.PushToken(fakecodex.Token("new-access", "new-refresh", "acct-cx01", time.Hour))
	res := e.post(context.Background(), claudeReq(true, "").body)
	if res.StatusCode != 200 {
		t.Fatalf("状态码 %d", res.StatusCode)
	}
	_, _ = io.ReadAll(res.Body)
	rs := e.responses()
	if len(rs) != 2 || e.tokenRequests() != 1 {
		t.Fatalf("上游请求 %d 个、刷新 %d 次，要 2 和 1", len(rs), e.tokenRequests())
	}
	bearer(t, rs[0], "test-access-cx01")
	bearer(t, rs[1], "new-access")
}

// 换节点：cx01 回 usage_limit 以后摘除，本请求换 cx02；下一个请求也不再挑 cx01。
func TestNextSwitchNode(t *testing.T) {
	e := newEnv(t, []string{"cx01", "cx02"}, conf{})
	e.fc.Push(fakecodex.UsageLimit(429, time.Now().Add(time.Hour), 0), fakecodex.Text("resp_1", "好"), fakecodex.Text("resp_2", "好"))
	for range 2 {
		res := e.post(context.Background(), claudeReq(true, "").body)
		_, _ = io.ReadAll(res.Body)
		if res.StatusCode != 200 {
			t.Fatalf("状态码 %d", res.StatusCode)
		}
	}
	rs := e.responses()
	if len(rs) != 3 {
		t.Fatalf("上游请求 %d 个，要 3", len(rs))
	}
	bearer(t, rs[0], "test-access-cx01")
	bearer(t, rs[1], "test-access-cx02")
	bearer(t, rs[2], "test-access-cx02")
}
