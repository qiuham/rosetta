package app

import (
	"context"
	"crypto/sha256"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"rosetta/account"
	"rosetta/store"
	"rosetta/store/sqlite"
	"rosetta/testsupport/fakeapi"

	"rosetta/testsupport/pluginids"
)

// fakeProxy 是假的 HTTP 代理：把发给 upstream.invalid（不经代理就解析不了）的请求转到假上游 target。
// 普通请求（绝对地址）照转；CONNECT（核心按 TLS 档案拨号时走它）拨到 target 再双向拷贝。记下经过的每一条。
type fakeProxy struct {
	*httptest.Server
	mu   sync.Mutex
	seen []string
}

func newFakeProxy(t *testing.T, target string) *fakeProxy {
	u, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	p := &fakeProxy{}
	p.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		p.seen = append(p.seen, r.Method+" "+r.Host+r.URL.Path)
		p.mu.Unlock()
		if r.Method == http.MethodConnect {
			up, err := net.Dial("tcp", u.Host)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadGateway)
				return
			}
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				_ = up.Close()
				return
			}
			_, _ = io.WriteString(conn, "HTTP/1.1 200 Connection established\r\n\r\n")
			go func() { _, _ = io.Copy(up, conn); _ = up.Close() }()
			go func() { _, _ = io.Copy(conn, up); _ = conn.Close() }()
			return
		}
		out := r.Clone(r.Context())
		out.RequestURI, out.URL.Scheme, out.URL.Host = "", "http", u.Host
		res, err := http.DefaultTransport.RoundTrip(out)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer func() { _ = res.Body.Close() }()
		for k, vs := range res.Header {
			w.Header()[k] = vs
		}
		w.WriteHeader(res.StatusCode)
		_, _ = io.Copy(w, res.Body)
	}))
	t.Cleanup(p.Close)
	return p
}

func (p *fakeProxy) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.seen)
}

// 号的代理用在这个号的全部请求（用户 11-26 定）：对话、刷新令牌、取身份（profile）、拉模型清单、网页登录换令牌，5 种都经代理。
// 号的地址写成 upstream.invalid（不经代理就连不上），假代理把它转到假上游：假上游收到的请求都是经代理来的。
// 反例：号不写代理时一条也到不了假上游。
func TestProxyAllRequests(t *testing.T) {
	fa := fakeapi.New(t, "test-api-key")
	px := newFakeProxy(t, fa.URL)
	if status, got := proxyRound(t, fa, px.URL); status != http.StatusOK || got != "刷新 取身份 对话 拉清单 换令牌" || px.count() == 0 {
		t.Fatalf("经代理：对话 %d，假上游收到 %s，代理收到 %d 条", status, got, px.count())
	}
	fa = fakeapi.New(t, "test-api-key")
	if status, got := proxyRound(t, fa, ""); status == http.StatusOK || got != "" {
		t.Fatalf("不写代理时连不上 upstream.invalid：对话 %d，假上游收到 %q", status, got)
	}
}

// proxyRound 在号的代理是 proxy 时把 5 种请求各发一次，返回对话的状态码和假上游收到的请求（按种类、按先后，去重）。
func proxyRound(t *testing.T, fa *fakeapi.Server, proxy string) (int, string) {
	t.Helper()
	g := newProxyGateway(t, fa, proxy)
	srv := httptest.NewServer(g.Handler)
	t.Cleanup(srv.Close)
	// ① 刷新令牌（令牌 1 分钟后过期，取凭据时先刷新）② 取身份（profile，没有账号编号）③ 对话
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/messages",
		strings.NewReader(`{"model":"claude-opus-4-6","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("X-Api-Key", "test-client-key")
	req.Header.Set("Anthropic-Version", "2023-06-01")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(res.Body)
	_ = res.Body.Close()
	// ④ 拉模型清单
	_, _ = g.Catalog.Sync(context.Background(), pluginids.Anthropic)
	// ⑤ 网页登录换令牌（code 是假的，假上游回 400；只看请求到没到）
	l, cl, err := g.login(pluginids.Anthropic, proxy)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = l.Redeem(context.Background(), cl, "code-x", "verifier-x", "state-x")
	var kinds []string
	for _, r := range fa.Requests() {
		if k := requestKind(r); !slices.Contains(kinds, k) {
			kinds = append(kinds, k)
		}
	}
	return res.StatusCode, strings.Join(kinds, " ")
}

// requestKind 是假上游收到的一条请求属于哪一种。
func requestKind(r fakeapi.Recorded) string {
	switch k := r.Method + " " + r.Path; {
	case strings.HasPrefix(k, "POST /v1/oauth/token") && strings.Contains(string(r.Body), `"grant_type":"refresh_token"`):
		return "刷新"
	case strings.HasPrefix(k, "POST /v1/oauth/token"):
		return "换令牌"
	case strings.HasPrefix(k, "GET /api/oauth/profile"):
		return "取身份"
	case strings.HasPrefix(k, "GET /v1/models"):
		return "拉清单"
	case strings.HasPrefix(k, "POST /v1/messages"):
		return "对话"
	default:
		return k
	}
}

// newProxyGateway 建网关：插件 anthropic 的地址和换令牌地址都是 upstream.invalid；号 cc01 是 oauth 号，令牌 1 分钟后过期、
// 没有账号编号，代理是 proxy（空表示不走代理）。
func newProxyGateway(t *testing.T, fa *fakeapi.Server, proxy string) *Gateway {
	t.Helper()
	dir := t.TempDir()
	for name, body := range map[string]string{
		"rosetta.yaml": "listen: 127.0.0.1:0\ndatabase: data/rosetta.db\nplugin_settings:\n" +
			"  anthropic: {base_url: \"http://upstream.invalid\", token_url: \"http://upstream.invalid/v1/oauth/token\", models: [\"claude-*\"]}\n" +
			"limits: {first_byte_timeout: 5s, idle_timeout: 5s, max_retry_wait: 1s, max_attempts: 1}\n",
		"resources/claude-code/2.1.331/subscriber-extras.json": `{"tools":{"cli":[{"name":"Artifact","description":"synthetic","input_schema":{"type":"object"}}]},` +
			`"user_email":"<system-reminder>email {email}</system-reminder>"}`,
	} {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	st, err := sqlite.Open(ctx, filepath.Join(dir, "data", "rosetta.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddUser(ctx, store.User{Name: "tester", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := st.AddKey(ctx, store.Key{Name: "tester", SHA256: sha256.Sum256([]byte("test-client-key")), User: "tester"}); err != nil {
		t.Fatal(err)
	}
	c := store.Credential{AccessToken: "test-oauth-access-0", RefreshToken: "test-oauth-refresh-0", ExpiresAt: time.Now().Add(time.Minute),
		State: store.StateOK}
	fa.AddOAuth(c.AccessToken, c.RefreshToken)
	// 刷新的回复不带账号编号（真上游有时也不带），之后取身份要调 profile。
	fa.AddOAuth("test-oauth-access-9", "test-oauth-refresh-9")
	fa.PushToken(fakeapi.Reply{Status: http.StatusOK, Body: `{"token_type":"Bearer","access_token":"test-oauth-access-9",` +
		`"refresh_token":"test-oauth-refresh-9","expires_in":28800}`})
	if err := st.AddAccount(ctx, store.Account{ID: "cc01", Plugin: "anthropic", Auth: account.AuthOAuth, Proxy: proxy, Enabled: true}, c); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()
	pluginids.Seed(t, dir)
	g, err := New(dir, Options{Poll: -1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = g.Close() })
	return g
}
