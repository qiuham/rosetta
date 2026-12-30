package admin_test

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"rosetta/app"
	"rosetta/store"
	"rosetta/testsupport/fakeag"
)

// 网页登录加号（/api/oauth/start、finish）：三家都走一遍；假的授权服务器是一个 TLS 的 httptest 服务，
// 网关的客户端把任何主机都拨到它（Options.Client），所以执行器用的是代码里的默认地址（令牌地址、取资料的地址），
// 这里按 Host 和路径分开处理，顺便核对默认地址。令牌、邮箱全是合成的。

// fakeAuth 是假的授权服务器。challenge 按 code 记 PKCE 的挑战（测试在 start 以后写）；换令牌时核对 verifier。
type fakeAuth struct {
	t         *testing.T
	srv       *httptest.Server
	mu        sync.Mutex
	challenge map[string]string
	n         int // 收到第几个请求（令牌带上它，每次都不一样）
}

func newFakeAuth(t *testing.T) *fakeAuth {
	f := &fakeAuth{t: t, challenge: map[string]string{}}
	f.srv = httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

// client 把任何主机都拨到假服务器，证书按 example.com 校验（httptest 的证书写的名字）。
func (f *fakeAuth) client() *http.Client {
	pool := x509.NewCertPool()
	pool.AddCert(f.srv.Certificate())
	addr := f.srv.Listener.Addr().String()
	return &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		},
		TLSClientConfig: &tls.Config{RootCAs: pool, ServerName: "example.com"},
	}}
}

// 同一个号的身份：code 里带 other 时登进去的是另一个号。
func who(code string) (email, acct, org string) {
	if strings.Contains(code, "other") {
		return "other@example.com", "acct-other", "org-other"
	}
	return "user@example.com", "acct-1", "org-1"
}

func (f *fakeAuth) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.n++
	n := f.n
	f.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	switch r.Host + r.URL.Path {
	case "platform.claude.com/v1/oauth/token":
		f.claudeToken(w, r, body, n)
	case "api.anthropic.com/api/oauth/profile":
		// 资料里只有套餐（账号编号、邮箱、组织用换令牌回复里的）：Max 5x
		reply(w, map[string]any{"account": map[string]any{"has_claude_max": true},
			"organization": map[string]any{"rate_limit_tier": "default_claude_max_5x"}})
	case "auth.openai.com/oauth/token":
		f.codexToken(w, r, body, n)
	case "oauth2.googleapis.com/token":
		f.googleToken(w, body, n)
	case "www.googleapis.com/oauth2/v2/userinfo":
		f.mu.Lock()
		email, _, _ := who(f.challenge["ag-email"])
		if strings.Contains(f.challenge["ag-email"], "noemail") {
			email = ""
		}
		f.mu.Unlock()
		reply(w, map[string]string{"email": email})
	case "daily-cloudcode-pa.googleapis.com/v1internal:loadCodeAssist":
		reply(w, map[string]any{"cloudaicompanionProject": "proj-1", "paidTier": map[string]string{"id": "g1-pro-tier"}})
	default:
		f.t.Errorf("没想到的请求：%s %s", r.Method, r.Host+r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}
}

func reply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// claudeToken：JSON 请求体，键的顺序照 CPA；头是 axios 的。
func (f *fakeAuth) claudeToken(w http.ResponseWriter, r *http.Request, body []byte, n int) {
	var b map[string]string
	_ = json.Unmarshal(body, &b)
	if r.Header.Get("User-Agent") != "axios/1.15.2" || !strings.HasPrefix(string(body), `{"grant_type":"authorization_code","code":`) ||
		b["redirect_uri"] != "http://localhost:54545/callback" || b["client_id"] != "9d1c250a-e61b-44d9-88ed-5944d1962f5e" || b["state"] == "" {
		f.t.Errorf("Claude 换令牌的请求不对：%s %s", r.Header.Get("User-Agent"), body)
	}
	if !f.verify(w, b["code"], b["code_verifier"]) {
		return
	}
	email, acct, org := who(b["code"])
	reply(w, map[string]any{"access_token": fmt.Sprintf("cc-access-%d", n), "refresh_token": fmt.Sprintf("cc-refresh-%d", n), "expires_in": 3600,
		"account": map[string]string{"uuid": acct, "email_address": email}, "organization": map[string]string{"uuid": org, "name": "Org"}})
}

// codexToken：表单；头带 Originator；回的 id_token 里有账号编号、邮箱、套餐。
func (f *fakeAuth) codexToken(w http.ResponseWriter, r *http.Request, body []byte, n int) {
	q, _ := url.ParseQuery(string(body))
	if q.Get("grant_type") != "authorization_code" || q.Get("redirect_uri") != "http://localhost:1455/auth/callback" ||
		q.Get("client_id") != "app_EMoamEEZ73f0CkXaXp7hrann" || r.Header.Get("Originator") != "codex_cli_rs" {
		f.t.Errorf("Codex 换令牌的请求不对：%v %s", r.Header, body)
	}
	if !f.verify(w, q.Get("code"), q.Get("code_verifier")) {
		return
	}
	email, acct, _ := who(q.Get("code"))
	claims, _ := json.Marshal(map[string]any{"email": email, "exp": time.Now().Add(time.Hour).Unix(),
		"https://api.openai.com/auth": map[string]string{"chatgpt_account_id": acct, "chatgpt_plan_type": "plus"}})
	jwt := "e30." + base64.RawURLEncoding.EncodeToString(claims) + ".sig"
	reply(w, map[string]any{"access_token": fmt.Sprintf("cx-access-%d", n), "refresh_token": fmt.Sprintf("cx-refresh-%d", n), "id_token": jwt, "expires_in": 3600})
}

// googleToken：表单，带 client_secret，不带 PKCE。
func (f *fakeAuth) googleToken(w http.ResponseWriter, body []byte, n int) {
	q, _ := url.ParseQuery(string(body))
	if q.Get("grant_type") != "authorization_code" || q.Get("redirect_uri") != "http://localhost:51121/oauth-callback" ||
		q.Get("client_secret") == "" || q.Has("code_verifier") {
		f.t.Errorf("Google 换令牌的请求不对：%s", body)
	}
	if strings.Contains(q.Get("code"), "bad") {
		w.WriteHeader(http.StatusBadRequest)
		reply(w, map[string]string{"error": "invalid_grant", "error_description": "Bad Request"})
		return
	}
	f.mu.Lock()
	f.challenge["ag-email"] = q.Get("code") // userinfo 按这次的 code 回邮箱
	f.mu.Unlock()
	reply(w, map[string]any{"access_token": fmt.Sprintf("ag-access-%d", n), "refresh_token": fmt.Sprintf("ag-refresh-%d", n), "expires_in": 3599})
}

// verify 核对 PKCE：code 坏的回 400 invalid_grant；verifier 的 S256 要等于 start 时地址里的挑战。
func (f *fakeAuth) verify(w http.ResponseWriter, code, verifier string) bool {
	if strings.Contains(code, "bad") {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"bad code"}`))
		return false
	}
	sum := sha256.Sum256([]byte(verifier))
	f.mu.Lock()
	want := f.challenge[code]
	f.mu.Unlock()
	if want == "" || base64.RawURLEncoding.EncodeToString(sum[:]) != want {
		f.t.Errorf("code %s 的 PKCE 对不上", code)
	}
	return true
}

// newOAuthEnv 建环境：平台 anthropic、openai（带 seed 的 cx01、cx02）、google，都不同步。
func newOAuthEnv(t *testing.T) (*env, *fakeAuth) {
	t.Helper()
	f := newFakeAuth(t)
	dir := t.TempDir()
	write(t, filepath.Join(dir, "resources/agy/1.5.18/prompt.json"), fakeag.Prompt) // 合成的资源
	write(t, filepath.Join(dir, "resources/claude-code/2.1.358/subscriber-extras.json"),
		`{"tools":{"cli":[{"name":"Artifact","description":"synthetic","input_schema":{"type":"object"}}]},"user_email":"synthetic {email}"}`)
	write(t, filepath.Join(dir, "rosetta.yaml"), "listen: 127.0.0.1:0\ndatabase: data/rosetta.db\nplatforms:\n"+
		"  anthropic: {models: [\"claude-*\"]}\n"+
		"  openai: {models: [\"gpt-*\"]}\n"+
		"  google: {models: [\"gemini-*\"]}\n")
	seed(t, filepath.Join(dir, "data", "rosetta.db"), true)
	c := &clock{now: start}
	return openOAuthGateway(t, f, dir, c), f
}

// openOAuthGateway 在目录 dir 上起一套新网关（同一个数据库、新的进程内状态），用来验证重启后还能完成登录。
func openOAuthGateway(t *testing.T, f *fakeAuth, dir string, c *clock) *env {
	t.Helper()
	gw, err := app.New(dir, app.Options{Poll: -1, Now: c.Now, Client: f.client()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = gw.Close() })
	srv := httptest.NewServer(gw.Handler)
	t.Cleanup(srv.Close)
	e := &env{t: t, srv: srv, st: gw.Store, clock: c, dir: dir}
	e.admin = e.login("boss", adminPassword)
	return e
}

// TestOAuthLoginSurvivesRestart：start 在旧进程里，finish 落在新进程（新的网关、内存里没有这次 login）；靠库里
// oauth_logins 的这一行接着换令牌、加号（plan-web-v2 5.1：一次登录在库里存一行，不放内存）。
func TestOAuthLoginSurvivesRestart(t *testing.T) {
	e, f := newOAuthEnv(t)
	state, _ := e.startLogin(f, `{"platform":"openai","account":"cx07"}`, "c-restart")
	e2 := openOAuthGateway(t, f, e.dir, e.clock)
	status, r := e2.finish(e2.admin, cb("c-restart", state))
	if status != http.StatusCreated || r["account"] != "cx07" {
		t.Fatalf("重启后完成登录：%d %v", status, r)
	}
	if a, err := e2.st.Credential(context.Background(), "cx07", "oauth"); err != nil || a.Email != "user@example.com" {
		t.Fatalf("新号凭据：%+v %v", a, err)
	}
}

// startLogin 调 start，要 200；把地址里的挑战记给 code。返回 state 和授权地址。
func (e *env) startLogin(f *fakeAuth, body, code string) (string, *url.URL) {
	e.t.Helper()
	status, b := e.do(http.MethodPost, "/api/oauth/start", e.admin, body)
	if status != http.StatusOK {
		e.t.Fatalf("start %s：%d %s", body, status, b)
	}
	var r struct {
		URL       string `json:"url"`
		State     string `json:"state"`
		ExpiresAt string `json:"expires_at"`
	}
	must(e.t, json.Unmarshal([]byte(b), &r))
	u, err := url.Parse(r.URL)
	must(e.t, err)
	if u.Query().Get("state") != r.State || len(r.State) != 43 || r.ExpiresAt != e.clock.Now().Add(10*time.Minute).In(time.FixedZone("", 8*3600)).Format(time.RFC3339) {
		e.t.Fatalf("start 的回复不对：%s", b)
	}
	f.mu.Lock()
	f.challenge[code] = u.Query().Get("code_challenge")
	f.mu.Unlock()
	return r.State, u
}

func (e *env) finish(session, callback string) (int, map[string]string) {
	e.t.Helper()
	body, _ := json.Marshal(map[string]string{"callback": callback})
	status, b := e.do(http.MethodPost, "/api/oauth/finish", session, string(body))
	var r map[string]string
	_ = json.Unmarshal([]byte(b), &r)
	return status, r
}

func cb(code, state string) string {
	return "http://localhost:1455/auth/callback?code=" + url.QueryEscape(code) + "&state=" + state
}

// 三家各登录一个新号：授权地址是各家的默认地址，带 client_id、回调地址（Google 不带 PKCE）；换完令牌存成号，
// 邮箱、账号编号、组织、项目编号、套餐照各家的回复。
func TestOAuthLoginThree(t *testing.T) {
	e, f := newOAuthEnv(t)
	ctx := context.Background()
	cases := []struct {
		platform, account, code, authURL, plan string
		pkce                                   bool
		check                                  func(c store.Credential) bool
	}{
		{"anthropic", "cc01", "c-claude", "https://claude.ai/oauth/authorize", "Max 5x", true, func(c store.Credential) bool {
			return strings.HasPrefix(c.AccessToken, "cc-access-") && c.AccountID == "acct-1" && c.OrganizationUUID == "org-1" &&
				c.OrganizationName == "Org" && c.ExpiresAt.Equal(start.Add(time.Hour))
		}},
		{"openai", "cx03", "c-codex", "https://auth.openai.com/oauth/authorize", "Plus", true, func(c store.Credential) bool {
			return strings.HasPrefix(c.AccessToken, "cx-access-") && c.AccountID == "acct-1" && c.IDToken != ""
		}},
		{"google", "ag01", "c-ag", "https://accounts.google.com/o/oauth2/v2/auth", "Pro", false, func(c store.Credential) bool {
			return strings.HasPrefix(c.AccessToken, "ag-access-") && c.ProjectID == "proj-1" && c.ExpiresAt.Equal(start.Add(3599*time.Second))
		}},
	}
	for _, tc := range cases {
		e.loginOne(f, tc.platform, tc.account, tc.code, tc.authURL, tc.plan, tc.pkce, tc.check)
	}
	accts, err := e.st.Accounts(ctx)
	must(t, err)
	if len(accts) != 5 {
		t.Fatalf("应该有 5 个号：%+v", accts)
	}
	// 登录时认出的套餐记进库（平台选项 plans 的显示名；v4-integ 补上登录时认套餐）
	ps, err := e.st.Plans(ctx)
	must(t, err)
	got := map[string]string{}
	for _, p := range ps {
		got[p.Account] = p.Name
	}
	if got["cc01"] != "Max 5x" || got["cx03"] != "Plus" || got["ag01"] != "Pro" {
		t.Fatalf("登录时记的套餐：%v", got)
	}
}

// loginOne 登录加一个新号，查授权地址、回复和存下的凭据。
func (e *env) loginOne(f *fakeAuth, platform, account, code, authURL, plan string, pkce bool, check func(store.Credential) bool) {
	e.t.Helper()
	state, u := e.startLogin(f, fmt.Sprintf(`{"platform":%q,"account":%q}`, platform, account), code)
	q := u.Query()
	if got := u.Scheme + "://" + u.Host + u.Path; got != authURL || q.Get("client_id") == "" || q.Get("redirect_uri") == "" ||
		(q.Get("code_challenge") != "") != pkce {
		e.t.Fatalf("%s 的授权地址不对：%s", platform, u)
	}
	status, r := e.finish(e.admin, cb(code, state))
	if status != http.StatusCreated || r["account"] != account || r["email"] != "user@example.com" || r["plan"] != plan {
		e.t.Fatalf("%s finish：%d %v", platform, status, r)
	}
	c, err := e.st.Credential(context.Background(), account, "oauth")
	must(e.t, err)
	if c.State != store.StateOK || c.Email != "user@example.com" || c.RefreshToken == "" || !check(c) {
		e.t.Fatalf("%s 存下的凭据不对：%+v", platform, c)
	}
}

// 重复登录同一个号（照 CPA：同一个身份更新凭据）：新登录的身份和已有的号一样时不新建，换掉那个号的令牌，回 200；
// 重新登录（只写编号）换令牌；重新登录登进去的是别的号回 409，令牌不动。
func TestOAuthRelogin(t *testing.T) {
	e, f := newOAuthEnv(t)
	ctx := context.Background()
	state, _ := e.startLogin(f, `{"platform":"anthropic","account":"cc01"}`, "c-1")
	if status, r := e.finish(e.admin, cb("c-1", state)); status != http.StatusCreated {
		t.Fatalf("第一次：%d %v", status, r)
	}
	first, err := e.st.Credential(ctx, "cc01", "oauth")
	must(t, err)

	state, _ = e.startLogin(f, `{"platform":"anthropic","account":"cc02"}`, "c-2")
	status, r := e.finish(e.admin, cb("c-2", state))
	second, err := e.st.Credential(ctx, "cc01", "oauth")
	must(t, err)
	if status != http.StatusOK || r["account"] != "cc01" || second.AccessToken == first.AccessToken {
		t.Fatalf("同一个号再登录要更新 cc01：%d %v", status, r)
	}
	if _, err := e.st.Credential(ctx, "cc02", "oauth"); err == nil {
		t.Fatal("同一个号不该新建 cc02")
	}

	state, _ = e.startLogin(f, `{"platform":"anthropic","account":"cc03"}`, "c-other")
	if status, r := e.finish(e.admin, cb("c-other", state)); status != http.StatusCreated || r["email"] != "other@example.com" {
		t.Fatalf("别的号要新建：%d %v", status, r)
	}

	state, _ = e.startLogin(f, `{"account":"cc01"}`, "c-3")
	if status, r := e.finish(e.admin, cb("c-3", state)); status != http.StatusOK || r["account"] != "cc01" {
		t.Fatalf("重新登录：%d %v", status, r)
	}
	third, err := e.st.Credential(ctx, "cc01", "oauth")
	must(t, err)
	if third.AccessToken == second.AccessToken || third.State != store.StateOK {
		t.Fatalf("重新登录要换令牌：%+v", third)
	}

	state, _ = e.startLogin(f, `{"account":"cc01"}`, "c-other-2")
	if status, r := e.finish(e.admin, cb("c-other-2", state)); status != http.StatusConflict {
		t.Fatalf("登进去的是别的号要 409：%d %v", status, r)
	}
	if c, _ := e.st.Credential(ctx, "cc01", "oauth"); c.AccessToken != third.AccessToken {
		t.Fatal("409 时令牌不该动")
	}
}

// 回调 URL 的边界：fragment、Claude 的 code#state（含裸的和整段地址）、带 error 没 state、重复参数、超长、code#state 和 state 不一致。
func TestOAuthCallbackEdges(t *testing.T) {
	e, f := newOAuthEnv(t)
	state, _ := e.startLogin(f, `{"platform":"openai","account":"cx05"}`, "c-frag")
	if status, r := e.finish(e.admin, cb("c-frag", state)+"#frag"); status != http.StatusCreated {
		t.Fatalf("带 fragment 的回调：%d %v", status, r)
	}
	state, _ = e.startLogin(f, `{"platform":"openai","account":"cx06"}`, "c-err")
	if status, r := e.finish(e.admin, "http://localhost:1455/auth/callback?error=access_denied"); status != http.StatusBadRequest ||
		!strings.Contains(r["error"], "access_denied") {
		t.Fatalf("只有 error 没有 state：%d %v", status, r)
	}
	state, _ = e.startLogin(f, `{"platform":"openai","account":"cx06"}`, "c-dup-other")
	if status, r := e.finish(e.admin, "http://localhost:1455/auth/callback?code=c-dup-other&code=x&state="+state); status != http.StatusBadRequest {
		t.Fatalf("重复参数要 400：%d %v", status, r)
	}
	if status, r := e.finish(e.admin, "http://localhost:1455/auth/callback?code="+strings.Repeat("a", 4096)+"&state="+state); status != http.StatusBadRequest {
		t.Fatalf("超长的回调要 400：%d %v", status, r)
	}
	if status, r := e.finish(e.admin, "http://localhost:1455/auth/callback?code=c-dup-other%23OTHER&state="+state); status != http.StatusBadRequest {
		t.Fatalf("code#state 和 state 不一致要 400：%d %v", status, r)
	}
	if status, r := e.finish(e.admin, cb("c-dup-other", state)); status != http.StatusCreated { // 上面 400 都不该把 state 吃掉
		t.Fatalf("state 还应能用：%d %v", status, r)
	}
	state, _ = e.startLogin(f, `{"platform":"anthropic","account":"cc01"}`, "c-hash-url")
	if status, r := e.finish(e.admin, "http://localhost:54545/callback?code=c-hash-url#"+state); status != http.StatusCreated {
		t.Fatalf("Claude 整段地址 ?code=…#state：%d %v", status, r)
	}
	state, _ = e.startLogin(f, `{"platform":"google","account":"ag02"}`, "c-noemail")
	if status, r := e.finish(e.admin, cb("c-noemail", state)); status == http.StatusCreated {
		t.Fatalf("Google 取不到邮箱时登录应失败：%d %v", status, r)
	}
	if _, err := e.st.Credential(context.Background(), "ag02", "oauth"); err == nil {
		t.Fatal("取不到邮箱不该加号")
	}
}

// state 过期、不对、用过，code 错，回调带 error，别的管理员来完成，start 的各种错。
func TestOAuthErrors(t *testing.T) {
	e, f := newOAuthEnv(t)

	state, _ := e.startLogin(f, `{"platform":"openai","account":"cx05"}`, "c-late")
	e.clock.add(11 * time.Minute)
	if status, r := e.finish(e.admin, cb("c-late", state)); status != http.StatusGone {
		t.Fatalf("过期要 410：%d %v", status, r)
	}

	state, _ = e.startLogin(f, `{"platform":"openai","account":"cx05"}`, "c-ok")
	if status, r := e.finish(e.admin, cb("c-ok", "not-"+state)); status != http.StatusGone {
		t.Fatalf("state 不对要 410：%d %v", status, r)
	}
	must(t, store.CreateUser(context.Background(), e.st, "boss2", true, "", adminPassword))
	if status, r := e.finish(e.login("boss2", adminPassword), cb("c-ok", state)); status != http.StatusForbidden {
		t.Fatalf("别的管理员要 403：%d %v", status, r)
	}
	if status, r := e.finish(e.admin, "code=c-ok&state="+state); status != http.StatusCreated { // 只有查询串也认
		t.Fatalf("发起的管理员还能完成：%d %v", status, r)
	}
	if status, r := e.finish(e.admin, cb("c-ok", state)); status != http.StatusGone {
		t.Fatalf("用过的 state 要 410：%d %v", status, r)
	}

	state, _ = e.startLogin(f, `{"platform":"google","account":"ag01"}`, "c-bad")
	if status, r := e.finish(e.admin, cb("c-bad", state)); status != http.StatusBadRequest || !strings.Contains(r["error"], "invalid_grant") {
		t.Fatalf("code 错要 400：%d %v", status, r)
	}
	if _, err := e.st.Credential(context.Background(), "ag01", "oauth"); err == nil {
		t.Fatal("code 错不该加号")
	}

	state, _ = e.startLogin(f, `{"platform":"anthropic","account":"cc01"}`, "c-x")
	if status, r := e.finish(e.admin, "http://localhost:54545/callback?error=access_denied&error_description=User+denied&state="+state); status != http.StatusBadRequest ||
		!strings.Contains(r["error"], "User denied") {
		t.Fatalf("回调带 error 要 400：%d %v", status, r)
	}
	state, _ = e.startLogin(f, `{"platform":"anthropic","account":"cc01"}`, "c-hash")
	if status, r := e.finish(e.admin, "c-hash#"+state); status != http.StatusCreated { // Claude 回调页给的 code#state
		t.Fatalf("code#state：%d %v", status, r)
	}

	for _, c := range []struct {
		body   string
		status int
	}{
		{`{"platform":"nope","account":"x01"}`, http.StatusBadRequest},
		{`{"platform":"deepseek","account":"x01"}`, http.StatusBadRequest}, // deepseek 不收 oauth 号
		{`{"platform":"openai","account":"cx01"}`, http.StatusConflict},
		{`{"platform":"openai","account":"x01","options":"models: [\"x\""}`, http.StatusBadRequest},
		{`{"platform":"openai","account":"bad name"}`, http.StatusBadRequest},
		{`{"account":"nobody"}`, http.StatusNotFound},
		{`{"platform":"openai"}`, http.StatusBadRequest},
	} {
		if status, b := e.do(http.MethodPost, "/api/oauth/start", e.admin, c.body); status != c.status {
			t.Errorf("start %s：要 %d，得 %d %s", c.body, c.status, status, b)
		}
	}
	if status, _ := e.do(http.MethodPost, "/api/oauth/start", "", `{"platform":"openai","account":"x"}`); status != http.StatusUnauthorized {
		t.Errorf("没登录要 401：%d", status)
	}
}
