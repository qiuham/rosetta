package anthropic_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	conv "rosetta/conv/anthropic"
	"rosetta/sdk/cred"

	"rosetta/core"
	"rosetta/executor/anthropic"
	"rosetta/executor/oauth"
	"rosetta/store"
	"rosetta/store/sqlite"
	"rosetta/testsupport/fakeapi"
)

// 测试里的 key 和令牌全是假值。

var t0 = time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)

// env 是一个假 Anthropic 服务、一个临时数据库和连着它们的执行器。
type env struct {
	fa *fakeapi.Server
	st store.Store
	ex *anthropic.Executor
}

func newEnv(t *testing.T, version func() string) *env {
	t.Helper()
	fa := fakeapi.New(t, "test-key-1")
	st, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "r.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ex := anthropic.New(anthropic.Options{BaseURL: fa.URL, Settings: settings(fa.URL+"/v1/oauth/token", version),
		Creds: st, NewTokens: oauth.Maker(st, func() time.Time { return t0 }), Now: func() time.Time { return t0 }})
	return &env{fa: fa, st: st, ex: ex}
}

// settings 是执行器读的平台选项：默认值（official.yaml），令牌地址换成 tokenURL，版本号取 version（nil 时用默认的）。
func settings(tokenURL string, version func() string) func(cred.Account) *conv.SubOptions {
	o := conv.SubDefaults()
	o.TokenURL = tokenURL
	return func(cred.Account) *conv.SubOptions {
		x := o // 每次一份：并发取凭据时不共写
		if version != nil {
			x.ClientVersion = version()
		}
		return &x
	}
}

// add 加一个号：apikey 号的 key 是 test-key-1；oauth 号的令牌是 test-oauth-access-0、test-oauth-refresh-0，exp 时过期。
func (e *env) add(t *testing.T, id string, auth cred.Auth, exp time.Time) cred.Account {
	t.Helper()
	c := store.Credential{AccessToken: "test-key-1", State: store.StateOK}
	if auth == cred.AuthOAuth {
		c = store.Credential{AccessToken: "test-oauth-access-0", RefreshToken: "test-oauth-refresh-0", ExpiresAt: exp, State: store.StateOK}
		e.fa.AddOAuth(c.AccessToken, c.RefreshToken)
	}
	if err := e.st.AddAccount(context.Background(), store.Account{ID: id, Platform: "anth", Auth: auth, Enabled: true}, c); err != nil {
		t.Fatal(err)
	}
	slot := "oauth"
	if auth == cred.AuthAPIKey {
		slot = "api_key"
	}
	return cred.Account{ID: id, Auth: auth, Slot: slot}
}

// cred 取凭据，取不到就失败。
func (e *env) cred(t *testing.T, a cred.Account) core.Credential {
	t.Helper()
	c, err := e.ex.Credential(context.Background(), a, http.DefaultClient)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// lastModels 是假服务收到的最后一次拉模型清单的请求。
func (e *env) lastModels(t *testing.T) fakeapi.Recorded {
	t.Helper()
	var last fakeapi.Recorded
	for _, q := range e.fa.Requests() {
		if strings.HasPrefix(q.Path, "/v1/models") {
			last = q
		}
	}
	return last
}

// apikey 号：凭据槽是 X-Api-Key；拉模型清单默认只有 anthropic-version；不刷新。
func TestAPIKeyCredential(t *testing.T) {
	e := newEnv(t, nil)
	a := e.add(t, "ak01", cred.AuthAPIKey, time.Time{})
	c := e.cred(t, a)
	if c.Header.Get("X-Api-Key") != "test-key-1" || len(c.Header) != 1 || c.Version != cred.VersionOf("test-key-1") {
		t.Error("凭据槽不对")
	}
	if _, err := e.ex.Models(context.Background(), a, http.DefaultClient); err != nil {
		t.Fatal(err)
	}
	h := e.lastModels(t).Header
	if h.Get("X-Api-Key") != "test-key-1" || h.Get("Authorization") != "" || h.Get("Anthropic-Version") != anthropic.APIVersion ||
		h.Get("Anthropic-Beta") != "" || strings.HasPrefix(h.Get("User-Agent"), "claude-cli") {
		t.Errorf("拉模型清单的请求头不对：%v", h.Get("Anthropic-Beta"))
	}
	err := e.ex.RefreshVersion(context.Background(), a, c.Version, http.DefaultClient)
	if ae, ok := cred.IsAuth(err); !ok || ae.Reason != cred.AuthRelogin {
		t.Fatalf("api key 的 RefreshVersion 应回 relogin：%v", err)
	}
	if err := e.ex.Check(a); err != nil {
		t.Fatal(err)
	}
}

// oauth 号：凭据槽是 Authorization: Bearer。拉模型清单用 Claude Code 的默认身份（版本号随 Version 走），
// anthropic-beta 一定有 oauth-2025-04-20。
func TestOAuthCredentialAndModelsHeaders(t *testing.T) {
	e := newEnv(t, func() string { return "2.1.400" })
	a := e.add(t, "cc01", cred.AuthOAuth, t0.Add(time.Hour))
	c := e.cred(t, a)
	if c.Header.Get("Authorization") != "Bearer test-oauth-access-0" || len(c.Header) != 1 || c.Version != cred.VersionOf("test-oauth-access-0") {
		t.Error("凭据槽不对")
	}
	models := func(headers map[string]string) http.Header {
		t.Helper()
		a := a
		a.Headers = headers
		if _, err := e.ex.Models(context.Background(), a, http.DefaultClient); err != nil {
			t.Fatal(err)
		}
		return e.lastModels(t).Header
	}
	h := models(nil)
	if h.Get("Authorization") != "Bearer test-oauth-access-0" || h.Get("X-Api-Key") != "" {
		t.Error("鉴权头不对")
	}
	for k, want := range map[string]string{
		"User-Agent":     "claude-cli/2.1.400 (external, cli)",
		"X-App":          "cli",
		"Anthropic-Beta": "claude-code-20250219,oauth-2025-04-20,interleaved-thinking-2025-05-14,fine-grained-tool-streaming-2025-05-14",
	} {
		if got := h.Get(k); got != want {
			t.Errorf("%s = %q，要 %q", k, got, want)
		}
	}
	// 号写的 anthropic-beta 没有 oauth 值时插在 claude-code-20250219 后面；没有 claude-code 值时放第一个；已有的不动；空串只剩 oauth 值。
	for in, want := range map[string]string{
		"claude-code-20250219,context-1m-2025-08-07": "claude-code-20250219,oauth-2025-04-20,context-1m-2025-08-07",
		"context-1m-2025-08-07":                      "oauth-2025-04-20,context-1m-2025-08-07",
		"oauth-2025-04-20,x":                         "oauth-2025-04-20,x",
		"":                                           "oauth-2025-04-20",
	} {
		if got := models(map[string]string{"anthropic-beta": in}).Get("Anthropic-Beta"); got != want {
			t.Errorf("%q → %s，要 %s", in, got, want)
		}
	}
}

// 快过期时先刷新：刷新请求照 Claude Code 的样子；新的一对令牌写进数据库；旧的 refresh token 不再用。
func TestOAuthRefreshWhenExpiring(t *testing.T) {
	e := newEnv(t, nil)
	a := e.add(t, "cc01", cred.AuthOAuth, t0.Add(time.Minute))
	if c := e.cred(t, a); c.Header.Get("Authorization") != "Bearer test-oauth-access-1" || e.fa.Issued() != 1 {
		t.Fatalf("应先刷新再给凭据：换了 %d 次", e.fa.Issued())
	}
	checkRefreshRequest(t, e.fa)
	c, err := e.st.Credential(context.Background(), a.ID, a.Slot)
	if err != nil {
		t.Fatal(err)
	}
	if c.AccessToken != "test-oauth-access-1" || c.RefreshToken != "test-oauth-refresh-1" || !c.ExpiresAt.Equal(t0.Add(8*time.Hour)) || c.State != store.StateOK {
		t.Errorf("存下的凭据不对：过期 %v state %s", c.ExpiresAt, c.State)
	}
}

// checkRefreshRequest 查假服务收到的刷新请求：照 Claude Code 的样子，JSON 请求体。
func checkRefreshRequest(t *testing.T, fa *fakeapi.Server) {
	t.Helper()
	var tok fakeapi.Recorded
	for _, q := range fa.Requests() {
		if strings.HasSuffix(q.Path, "/v1/oauth/token") {
			tok = q
		}
	}
	var body map[string]string
	if err := json.Unmarshal(tok.Body, &body); err != nil {
		t.Fatal(err)
	}
	if body["grant_type"] != "refresh_token" || body["client_id"] != conv.SubDefaults().ClientID || body["refresh_token"] != "test-oauth-refresh-0" ||
		!strings.Contains(body["scope"], "user:inference") {
		t.Errorf("刷新请求体不对：grant_type=%s client_id=%s scope=%s", body["grant_type"], body["client_id"], body["scope"])
	}
	if tok.Header.Get("Content-Type") != "application/json" || !strings.HasPrefix(tok.Header.Get("User-Agent"), "axios/") {
		t.Errorf("刷新请求头不对：%v", tok.Header)
	}
}

// 上游回 401（令牌过期）：核心报这一版失效，强制刷新一次；同一版再报不再刷新。
func TestOAuthRefreshOn401(t *testing.T) {
	e := newEnv(t, nil)
	a := e.add(t, "cc01", cred.AuthOAuth, time.Time{})                  // 不知道过期时刻：不主动刷新
	a.Identity = map[string]string{"account_uuid": fakeapi.AccountUUID} // 已有账号编号：不取 profile（取 profile 遇 401 也会刷新，见 identity_test）
	e.fa.Expire("test-oauth-access-0")
	v := e.cred(t, a).Version
	for range 2 {
		if err := e.ex.RefreshVersion(context.Background(), a, v, http.DefaultClient); err != nil {
			t.Fatal(err)
		}
	}
	if n := e.fa.Issued(); n != 1 {
		t.Fatalf("应只刷新 1 次，刷了 %d 次", n)
	}
	if c := e.cred(t, a); c.Header.Get("Authorization") != "Bearer test-oauth-access-1" || c.Version == v {
		t.Fatal("刷新后应换成新令牌")
	}
}

// refresh token 作废（invalid_grant）：state 写 relogin，以后不再刷新，Check 也报 relogin。
func TestOAuthRefreshInvalidGrant(t *testing.T) {
	e := newEnv(t, nil)
	a := e.add(t, "cc01", cred.AuthOAuth, t0.Add(time.Minute))
	if err := e.st.SaveTokens(context.Background(), a.ID, a.Slot, store.Credential{AccessToken: "test-oauth-access-0",
		RefreshToken: "test-oauth-refresh-bad", ExpiresAt: t0.Add(time.Minute), State: store.StateOK}); err != nil {
		t.Fatal(err)
	}
	_, err := e.ex.Credential(context.Background(), a, http.DefaultClient)
	if ae, ok := cred.IsAuth(err); !ok || ae.Reason != cred.AuthRelogin || !strings.Contains(err.Error(), "invalid_grant") {
		t.Fatalf("应回 relogin：%v", err)
	}
	if c, _ := e.st.Credential(context.Background(), a.ID, a.Slot); c.State != store.StateRelogin {
		t.Fatalf("state 应是 relogin：%s", c.State)
	}
	n := len(e.fa.Requests())
	if err := e.ex.Check(a); err == nil {
		t.Fatal("Check 应报错")
	}
	if _, err := e.ex.Credential(context.Background(), a, http.DefaultClient); err == nil || len(e.fa.Requests()) != n {
		t.Fatal("作废以后不该再发刷新")
	}
}

// 刷新回复没给新的 refresh_token：沿用旧的（两家都这样）；没给 access_token：结果未知，needs_human。
func TestOAuthRefreshReplyFields(t *testing.T) {
	for _, c := range []struct {
		reply, wantRT string
		wantErr       cred.AuthReason
	}{
		{`{"access_token":"test-oauth-access-9","expires_in":3600}`, "test-oauth-refresh-0", ""},
		{`{"refresh_token":"test-oauth-refresh-9"}`, "", cred.AuthNeedsHuman},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, c.reply) }))
		e := newEnv(t, nil)
		e.ex = anthropic.New(anthropic.Options{BaseURL: e.fa.URL, Settings: settings(srv.URL, nil), Creds: e.st,
			NewTokens: oauth.Maker(e.st, func() time.Time { return t0 }), Now: func() time.Time { return t0 }})
		a := e.add(t, "cc01", cred.AuthOAuth, t0)
		err := e.ex.RefreshVersion(context.Background(), a, cred.VersionOf("test-oauth-access-0"), http.DefaultClient)
		srv.Close()
		if c.wantErr != "" {
			if ae, ok := cred.IsAuth(err); !ok || ae.Reason != c.wantErr {
				t.Errorf("%s：应回 %s：%v", c.reply, c.wantErr, err)
			}
			continue
		}
		got, _ := e.st.Credential(context.Background(), a.ID, a.Slot)
		if err != nil || got.AccessToken != "test-oauth-access-9" || got.RefreshToken != c.wantRT {
			t.Errorf("%s：%v", c.reply, err)
		}
	}
}

// Models：两种号都拉 /v1/models，按 has_more 翻页。
func TestModels(t *testing.T) {
	e := newEnv(t, nil)
	e.fa.SetModels(2, "m1", "m2", "m3")
	for _, a := range []cred.Account{e.add(t, "ak01", cred.AuthAPIKey, time.Time{}), e.add(t, "cc01", cred.AuthOAuth, t0.Add(time.Hour))} {
		ms, err := e.ex.Models(context.Background(), a, http.DefaultClient)
		if err != nil || len(ms) != 3 || ms[2].Slug != "m3" || ms[2].Priority != 2 {
			t.Errorf("%s：%v %v", a.ID, ms, err)
		}
	}
}

// 刷新接口回 429：照 CPA 按 Retry-After 等（夹在 5 秒到 5 分钟），refresh token 没用掉：不写 state，
// 旧令牌没过期就先用旧的；等的时间没到不再发刷新请求；到了再刷新就成功。
func TestOAuthRefresh429Waits(t *testing.T) {
	now := t0
	e := newEnv(t, nil)
	e.ex = anthropic.New(anthropic.Options{BaseURL: e.fa.URL, Settings: settings(e.fa.URL+"/v1/oauth/token", nil),
		Creds: e.st, NewTokens: oauth.Maker(e.st, func() time.Time { return now }), Now: func() time.Time { return now }})
	a := e.add(t, "cc01", cred.AuthOAuth, t0.Add(time.Minute))
	e.fa.PushToken(fakeapi.Reply{Status: 429, Header: http.Header{"Retry-After": {"30"}}, Body: `{"error":"rate_limited"}`})
	tokens := func() int {
		n := 0
		for _, q := range e.fa.Requests() {
			if strings.HasSuffix(q.Path, "/v1/oauth/token") {
				n++
			}
		}
		return n
	}
	for range 2 {
		if c := e.cred(t, a); c.Header.Get("Authorization") != "Bearer test-oauth-access-0" {
			t.Fatal("应先用旧令牌")
		}
	}
	if n := tokens(); n != 1 {
		t.Fatalf("等的时间没到不该再刷新，刷了 %d 次", n)
	}
	if c, _ := e.st.Credential(context.Background(), a.ID, a.Slot); c.State != store.StateOK {
		t.Fatalf("429 不该写 state：%s", c.State)
	}
	err := e.ex.RefreshVersion(context.Background(), a, cred.VersionOf("test-oauth-access-0"), http.DefaultClient)
	if _, auth := cred.IsAuth(err); auth || err == nil || !strings.Contains(err.Error(), "429") {
		t.Fatalf("等的时间内强制刷新应回网络类错误：%v", err)
	}
	now = t0.Add(31 * time.Second)
	if c := e.cred(t, a); c.Header.Get("Authorization") != "Bearer test-oauth-access-1" || tokens() != 2 {
		t.Fatal("等完应刷新成功")
	}
}
