package app

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"testing"
	"time"

	"rosetta/account"
	"rosetta/store"
	"rosetta/store/sqlite"
	"rosetta/testsupport/fakeag"

	"rosetta/testsupport/pluginids"
)

// 替号发的后台请求（刷新令牌、取账号资料、开通项目、拉模型清单）用这个号所在节点自己的客户端（core.Server.NodeClient），
// 不同的号不共用上游连接。三家各两个号，都指向同一个假上游；令牌都是合成的假值，不发任何真实请求。

// bgUp 是假上游：三家的令牌接口、Anthropic 的 profile、Google 的 loadCodeAssist、三家的模型清单。
// 按请求里的令牌认是哪个号（test-access-<号>-<n>、test-refresh-<号>），记下每个号每种请求用过的连接（对方地址）。
type bgUp struct {
	mu    sync.Mutex
	conns map[string]map[string]map[string]bool // 请求种类 → 号 → 连接
}

var bgAcctRe = regexp.MustCompile(`test-(?:access|refresh)-([a-z0-9]+)`)

func (u *bgUp) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	m := bgAcctRe.FindStringSubmatch(r.Header.Get("Authorization") + " " + string(body))
	if m == nil {
		http.NotFound(w, r)
		return
	}
	id := m[1]
	var kind, reply string
	switch r.URL.Path {
	case "/codex/token", "/claude/token":
		kind = "refresh"
		reply = fmt.Sprintf(`{"access_token":"test-access-%s-1","refresh_token":"test-refresh-%s","expires_in":3600}`, id, id)
	case "/ag/token":
		kind = "refresh"
		reply = fmt.Sprintf(`{"access_token":"test-access-%s-1","expires_in":3600}`, id)
	case "/claude/api/oauth/profile":
		kind = "profile"
		reply = `{"account":{"uuid":"11111111-2222-4333-8444-` + fmt.Sprintf("%012x", sha256.Sum256([]byte(id)))[:12] + `"}}`
	case "/ag/v1internal:loadCodeAssist":
		kind = "project"
		reply = `{"cloudaicompanionProject":"test-project-` + id + `"}`
	case "/codex/models":
		kind = "models"
		reply = `{"models":[{"slug":"gpt-6.1-sol","visibility":"list","priority":1,"minimal_client_version":"0.1.0"}]}`
	case "/claude/v1/models":
		kind = "models"
		reply = `{"data":[{"id":"claude-test-1"}],"has_more":false}`
	case "/ag/v1internal:fetchAvailableModels":
		kind = "models"
		reply = `{"models":{"gemini-test-1":{}}}`
	default:
		http.NotFound(w, r)
		return
	}
	u.mu.Lock()
	if u.conns[kind] == nil {
		u.conns[kind] = map[string]map[string]bool{}
	}
	if u.conns[kind][id] == nil {
		u.conns[kind][id] = map[string]bool{}
	}
	u.conns[kind][id][r.RemoteAddr] = true
	u.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, reply)
}

// TestBackgroundOwnConns：两个号的刷新（Codex、Anthropic 走 core.SendHTTP，Google 走 core.Fetcher 带 TLS 档案）、
// Anthropic 取账号资料、Google 开通项目、三家拉模型清单，都各走各的连接。改回执行器共用的客户端时，
// 第二个号会复用第一个号的空闲连接，这个测试失败。
func TestBackgroundOwnConns(t *testing.T) {
	up := &bgUp{conns: map[string]map[string]map[string]bool{}}
	srv := httptest.NewServer(up)
	defer srv.Close()
	g := newBGGateway(t, srv.URL)
	ctx := context.Background()
	for _, name := range []string{pluginids.OpenAI, pluginids.Anthropic, pluginids.Google} { // 拉清单：先刷新（Google 再开通），再拉
		rs, err := g.Catalog.Sync(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range rs[0].Accounts {
			if a.Error != "" || a.Count != 1 {
				t.Fatalf("%s 的号 %s 拉清单：%d 个，%s", name, a.Account, a.Count, a.Error)
			}
		}
	}
	for _, id := range []string{"cc01", "cc02"} { // 取凭据：取账号资料
		if _, err := g.creds.Get(ctx, id, 0); err != nil {
			t.Fatal(err)
		}
	}
	up.mu.Lock()
	defer up.mu.Unlock()
	for _, c := range []struct{ kind, a, b string }{
		{"refresh", "cx01", "cx02"}, {"refresh", "cc01", "cc02"}, {"refresh", "ag01", "ag02"},
		{"profile", "cc01", "cc02"}, {"project", "ag01", "ag02"},
		{"models", "cx01", "cx02"}, {"models", "cc01", "cc02"}, {"models", "ag01", "ag02"},
	} {
		ca, cb := up.conns[c.kind][c.a], up.conns[c.kind][c.b]
		if len(ca) == 0 || len(cb) == 0 {
			t.Fatalf("%s：两个号都要发过（%s %d 条连接，%s %d 条）", c.kind, c.a, len(ca), c.b, len(cb))
		}
		for addr := range ca {
			if cb[addr] {
				t.Errorf("%s：号 %s、%s 共用了连接 %s", c.kind, c.a, c.b, addr)
			}
		}
	}
}

// newBGGateway 建网关：三个插件 openai、anthropic、google 都指向 base（版本号写死，不查版本号），每个插件两个 oauth 号。
// 号的令牌 1 分钟后过期（不到 3 分钟就刷新），没有账号编号、项目编号：取凭据、拉清单时先刷新，再取资料、开通。
func newBGGateway(t *testing.T, base string) *Gateway {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		// 合成的资源（第 1 层默认的资源名；真的原文是官方提示，不进仓库）
		"resources/claude-code/2.1.331/subscriber-extras.json": `{"tools":{"cli":[{"name":"Artifact","description":"synthetic","input_schema":{"type":"object"}}]},` +
			`"user_email":"<system-reminder>email {email}</system-reminder>"}`,
		"resources/agy/1.5.18/prompt.json": fakeag.Prompt,
		"rosetta.yaml": "listen: 127.0.0.1:0\ndatabase: data/rosetta.db\nplugin_settings:\n" +
			fmt.Sprintf("  openai: {models: [\"gpt-*\"], base_url: %q, token_url: %q}\n", base+"/codex", base+"/codex/token") +
			fmt.Sprintf("  anthropic: {models: [\"claude-*\"], base_url: %q, token_url: %q}\n", base+"/claude", base+"/claude/token") +
			fmt.Sprintf("  google: {models: [\"gemini-*\"], base_url: %q, token_url: %q}\n", base+"/ag", base+"/ag/token"),
	}
	for name, body := range files {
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
	for _, id := range []string{"cx01", "cx02", "cc01", "cc02", "ag01", "ag02"} {
		plugin := map[string]string{"cx": "openai", "cc": "anthropic", "ag": "google"}[id[:2]]
		c := store.Credential{AccessToken: "test-access-" + id + "-0", RefreshToken: "test-refresh-" + id,
			ExpiresAt: time.Now().Add(5 * time.Second), State: store.StateOK} // 比三家的提前量都短（google 是 10 秒）
		if err := st.AddAccount(ctx, store.Account{ID: id, Plugin: plugin, Auth: account.AuthOAuth, Enabled: true}, c); err != nil {
			t.Fatal(err)
		}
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
