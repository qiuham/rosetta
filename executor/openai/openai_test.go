package openai

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"rosetta/conv/codex"
	"rosetta/executor/oauth"
	"rosetta/sdk/cred"

	"rosetta/store"
)

// 测试里的令牌全是假值。

var t0 = time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)

// fake 是测试里自己起的假上游：/oauth/token。
type fake struct {
	srv   *httptest.Server
	creds *memCreds // 执行器读写的凭据

	mu       sync.Mutex
	forms    []map[string][]string // 收到的刷新表单
	tokHdrs  []http.Header
	refreshN atomic.Int32

	// 可改的行为
	tokenDelay  time.Duration
	tokenStatus int
	tokenBody   string
}

func newFake(t *testing.T) *fake {
	f := &fake{creds: newCreds(), tokenStatus: 200}
	mux := http.NewServeMux()
	mux.HandleFunc("/oauth/token", f.token)
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) token(w http.ResponseWriter, r *http.Request) {
	n := f.refreshN.Add(1)
	_ = r.ParseForm()
	f.mu.Lock()
	f.forms = append(f.forms, r.PostForm)
	f.tokHdrs = append(f.tokHdrs, r.Header.Clone())
	delay, status, body := f.tokenDelay, f.tokenStatus, f.tokenBody
	f.mu.Unlock()
	time.Sleep(delay)
	if body == "" {
		body = `{"access_token":"test-access-new` + itoa(int(n)) + `","refresh_token":"test-refresh-new` + itoa(int(n)) +
			`","id_token":"` + jwt(map[string]any{"https://api.openai.com/auth": map[string]any{"chatgpt_account_id": "acct-new",
			"chatgpt_subscription_active_until": "2026-12-15T08:00:00+00:00"}}) +
			`","expires_in":3600}`
	}
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

// jwt 合成一个不带签名校验的 JWT。
func jwt(claims map[string]any) string {
	b, _ := json.Marshal(claims)
	return "eyJhbGciOiJub25lIn0." + base64.RawURLEncoding.EncodeToString(b) + ".sig"
}

// memCreds 是内存里的 oauth.Store。saveErr 不为空时 SaveTokens 一律失败（模拟磁盘满）。
type memCreds struct {
	mu      sync.Mutex
	m       map[string]store.Credential
	saveErr error
	plans   []store.Plan // 刷新后认出的订阅套餐（SavePlans）
}

func newCreds() *memCreds { return &memCreds{m: map[string]store.Credential{}} }

func (m *memCreds) Credential(_ context.Context, id, slot string) (store.Credential, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.m[id]
	if !ok {
		return c, store.ErrNotFound
	}
	return c, nil
}

func (m *memCreds) SaveTokens(_ context.Context, id, slot string, c store.Credential) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.saveErr != nil {
		return m.saveErr
	}
	old, ok := m.m[id]
	if !ok {
		return store.ErrNotFound
	}
	if old.Version != c.Version {
		return store.ErrConflict
	}
	c.Version++
	m.m[id] = c
	return nil
}

// 只有一个进程：租约总能抢到。
func (m *memCreds) AcquireRefreshLease(context.Context, string, string, string, time.Time, time.Time) (bool, error) {
	return true, nil
}
func (m *memCreds) ReleaseRefreshLease(context.Context, string, string, string) error { return nil }

func (m *memCreds) SaveRefreshResult(context.Context, string, string, store.RefreshResult) error {
	return nil
}

func (m *memCreds) SavePlans(_ context.Context, ps []store.Plan) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.plans = append(m.plans, ps...)
	return nil
}

func (m *memCreds) put(id string, c store.Credential) {
	m.mu.Lock()
	m.m[id] = c
	m.mu.Unlock()
}

// writeCred 把凭据写给 cx01，返回账号。
func (f *fake) writeCred(c store.Credential) cred.Account {
	f.creds.put("cx01", c)
	return cred.Account{ID: "cx01", Slot: "oauth"}
}

func (f *fake) readCred(t *testing.T, a cred.Account) store.Credential {
	t.Helper()
	c, err := f.creds.Credential(context.Background(), a.ID, a.Slot)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func (f *fake) exec(now func() time.Time) *Executor {
	return New(Options{
		BaseURL:   f.srv.URL + "/backend-api/codex/",
		Settings:  tokenAt(f.srv.URL+"/oauth/token", nil),
		NewTokens: oauth.Maker(f.creds, now),
		Now:       now,
	})
}

// tokenAt 是执行器读的平台选项：默认值（official.yaml），令牌地址换成 u，版本号取 version（nil 或返回空串时用默认的）。
func tokenAt(u string, version func() string) func(cred.Account) *codex.Options {
	o := codex.Defaults()
	o.TokenURL = u
	return func(cred.Account) *codex.Options {
		x := o // 每次一份：并发取凭据时不共写
		if version != nil && version() != "" {
			x.ClientVersion = version()
		}
		return &x
	}
}

func fixedNow() time.Time { return t0 }

func freshCred() store.Credential {
	return store.Credential{AccessToken: "test-access-1", RefreshToken: "test-refresh-1",
		IDToken:   jwt(map[string]any{"https://api.openai.com/auth": map[string]any{"chatgpt_account_id": "acct-1"}}),
		ExpiresAt: t0.Add(time.Hour)}
}

// v1 是 freshCred 那一版令牌的版本号。
var v1 = cred.VersionOf("test-access-1")

// eqSecret 比较令牌，失败信息不打印令牌。
func eqSecret(t *testing.T, what, got, want string) {
	t.Helper()
	if got != want {
		t.Fatalf("%s 不对（值是 ***）", what)
	}
}

// 凭据槽：Authorization，和从 id_token 读的 Chatgpt-Account-Id；凭据里写了 account_id 就用它。不快过期不刷新。
// 别的请求头（User-Agent、Originator、Session_id 等）归 conv/codex，逐字节对照见 test/compare*。
func TestCredentialHeader(t *testing.T) {
	f := newFake(t)
	e := f.exec(fixedNow)
	a := f.writeCred(freshCred())
	r, err := e.Credential(context.Background(), a, f.srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Header) != 2 || r.Header[0].Name != "Authorization" || r.Header.Get("Chatgpt-Account-Id") != "acct-1" || r.Version != v1 {
		t.Fatal("凭据槽不对")
	}
	eqSecret(t, "Authorization", r.Header.Get("Authorization"), "Bearer test-access-1")
	if f.refreshN.Load() != 0 {
		t.Fatal("令牌还有 1 小时，不该刷新")
	}

	c := freshCred()
	c.AccountID = "acct-file"
	r, err = e.Credential(context.Background(), f.writeCred(c), f.srv.Client())
	if err != nil || r.Header.Get("Chatgpt-Account-Id") != "acct-file" {
		t.Errorf("账号编号应用凭据里写的：%q %v", r.Header.Get("Chatgpt-Account-Id"), err)
	}

	// 不知道账号编号就不写这一项。
	c = freshCred()
	c.IDToken = ""
	r, err = e.Credential(context.Background(), f.writeCred(c), f.srv.Client())
	if err != nil || len(r.Header) != 1 {
		t.Errorf("不知道账号编号时凭据槽只有 Authorization：%d 项 %v", len(r.Header), err)
	}
}

func TestCredentialRefreshesWhenExpiring(t *testing.T) {
	f := newFake(t)
	e := f.exec(fixedNow)
	c := freshCred()
	c.ExpiresAt = t0.Add(2 * time.Minute) // 不到 3 分钟
	a := f.writeCred(c)
	r, err := e.Credential(context.Background(), a, f.srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	if f.refreshN.Load() != 1 {
		t.Fatalf("应刷新 1 次，刷了 %d 次", f.refreshN.Load())
	}
	eqSecret(t, "Authorization", r.Header.Get("Authorization"), "Bearer test-access-new1")
	if r.Header.Get("Chatgpt-Account-Id") != "acct-new" {
		t.Errorf("账号编号应换成新 id_token 里的：%q", r.Header.Get("Chatgpt-Account-Id"))
	}
	form := f.forms[0]
	if form["grant_type"][0] != "refresh_token" || form["client_id"][0] != codex.Defaults().ClientID || form["scope"][0] != "openid profile email" {
		t.Errorf("刷新表单不对：grant_type=%v client_id=%v scope=%v", form["grant_type"], form["client_id"], form["scope"])
	}
	eqSecret(t, "表单 refresh_token", form["refresh_token"][0], "test-refresh-1")
	h := f.tokHdrs[0]
	if h.Get("Originator") != "codex_cli_rs" || h.Get("User-Agent") != "codex_cli_rs/"+codex.Defaults().ClientVersion+" (Ubuntu 22.4.0; x86_64) xterm-256color" || h.Get("Version") != "" {
		t.Errorf("刷新请求的身份头不对：%v", h)
	}
	got := f.readCred(t, a)
	eqSecret(t, "存下的 access_token", got.AccessToken, "test-access-new1")
	eqSecret(t, "存下的 refresh_token", got.RefreshToken, "test-refresh-new1")
	if !got.ExpiresAt.Equal(t0.Add(time.Hour)) || got.State != store.StateOK {
		t.Errorf("过期时刻或状态不对：%v %q", got.ExpiresAt, got.State)
	}
	if !got.SubscriptionUntil.Equal(time.Date(2026, 12, 15, 8, 0, 0, 0, time.UTC)) {
		t.Errorf("订阅到期应换成新 id_token 里的：%v", got.SubscriptionUntil)
	}
}

// 订阅到期从 id_token 的 chatgpt_subscription_active_until 读（RFC 3339 或 Unix 秒）；id_token 里没有时留着导入带来的。
func TestFillCredentialSubscription(t *testing.T) {
	until := time.Date(2026, 12, 15, 8, 0, 0, 0, time.UTC)
	idt := func(v any) string {
		return jwt(map[string]any{"https://api.openai.com/auth": map[string]any{"chatgpt_subscription_active_until": v}})
	}
	for _, v := range []any{"2026-12-15T08:00:00+00:00", until.Unix(), "1797321600"} {
		if got := FillCredential(store.Credential{IDToken: idt(v)}).SubscriptionUntil; !got.Equal(until) {
			t.Errorf("%v 读成了 %v", v, got)
		}
	}
	imported := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	if got := FillCredential(store.Credential{IDToken: idt(nil), SubscriptionUntil: imported}).SubscriptionUntil; !got.Equal(imported) {
		t.Errorf("id_token 里没有时应留着导入的：%v", got)
	}
	if got := FillCredential(store.Credential{IDToken: idt("2026-12-15T08:00:00Z"), SubscriptionUntil: imported}).SubscriptionUntil; !got.Equal(until) {
		t.Errorf("id_token 里有时以它为准：%v", got)
	}
	if got := FillCredential(store.Credential{IDToken: "不是 JWT"}).SubscriptionUntil; !got.IsZero() {
		t.Errorf("读不出应是零值：%v", got)
	}
}

func TestExpiryFromAccessTokenExp(t *testing.T) {
	f := newFake(t)
	e := f.exec(fixedNow)
	c := freshCred()
	c.ExpiresAt = time.Time{}
	c.AccessToken = jwt(map[string]any{"exp": t0.Add(time.Minute).Unix()})
	a := f.writeCred(c)
	if _, err := e.Credential(context.Background(), a, f.srv.Client()); err != nil {
		t.Fatal(err)
	}
	if f.refreshN.Load() != 1 {
		t.Fatal("access_token 的 exp 只剩 1 分钟，应刷新")
	}
}

func TestConcurrentCredentialRefreshesOnce(t *testing.T) {
	f := newFake(t)
	f.tokenDelay = 100 * time.Millisecond
	e := f.exec(fixedNow)
	c := freshCred()
	c.ExpiresAt = t0.Add(time.Minute)
	a := f.writeCred(c)
	var wg sync.WaitGroup
	errs := make(chan error, 20)
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := e.Credential(context.Background(), a, f.srv.Client())
			if err == nil && r.Header.Get("Authorization") != "Bearer test-access-new1" {
				err = errors.New("没拿到新令牌（值是 ***）")
			}
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if n := f.refreshN.Load(); n != 1 {
		t.Fatalf("20 个并发请求应只刷新 1 次，刷了 %d 次", n)
	}
}

func TestRefreshSurvivesClientCancel(t *testing.T) {
	f := newFake(t)
	f.tokenDelay = 150 * time.Millisecond
	e := f.exec(fixedNow)
	c := freshCred()
	c.ExpiresAt = t0.Add(time.Minute)
	a := f.writeCred(c)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := e.Credential(ctx, a, f.srv.Client()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("客户端断开应返回 ctx 错误：%v", err)
	}
	// 刷新照常做完，新令牌存下。
	deadline := time.Now().Add(2 * time.Second)
	for f.readCred(t, a).RefreshToken != "test-refresh-new1" {
		if time.Now().After(deadline) {
			t.Fatal("客户端断开后刷新没做完")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestRefreshFailures(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		reason cred.AuthReason
	}{
		{"refresh_token_reused", 400, `{"error":{"code":"refresh_token_reused","message":"already used"}}`, cred.AuthRelogin},
		{"invalid_grant 字符串", 400, `{"error":"invalid_grant","error_description":"bad"}`, cred.AuthRelogin},
		{"401", 401, `{}`, cred.AuthRelogin},
		{"500 结果未知", 500, `oops`, cred.AuthNeedsHuman},
		{"429 结果未知", 429, `{"error":"slow_down"}`, cred.AuthNeedsHuman},
		{"200 缺新 refresh token", 200, `{"access_token":"test-access-x","expires_in":3600}`, cred.AuthNeedsHuman},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(t)
			f.tokenStatus, f.tokenBody = tc.status, tc.body
			e := f.exec(fixedNow)
			c := freshCred()
			c.ExpiresAt = t0.Add(time.Minute)
			a := f.writeCred(c)
			_, err := e.Credential(context.Background(), a, f.srv.Client())
			ae, ok := cred.IsAuth(err)
			if !ok || ae.Reason != tc.reason || ae.Account != "cx01" {
				t.Fatalf("应返回 AuthError(%s)：%v", tc.reason, err)
			}
			if strings.Contains(err.Error(), "test-refresh") || strings.Contains(err.Error(), "test-access") {
				t.Fatal("错误文字里有令牌")
			}
			got := f.readCred(t, a)
			if got.State != string(tc.reason) {
				t.Fatalf("存下的 state 应是 %s：%q", tc.reason, got.State)
			}
			eqSecret(t, "存下的 refresh_token", got.RefreshToken, "test-refresh-1")
			// 之后不再发刷新请求：Credential、强制 RefreshVersion 都直接回 AuthError。
			for range 3 {
				if _, err := e.Credential(context.Background(), a, f.srv.Client()); err == nil {
					t.Fatal("state 不是 ok 时 Credential 应失败")
				}
			}
			if err := e.RefreshVersion(context.Background(), a, v1, f.srv.Client()); err == nil {
				t.Fatal("state 不是 ok 时 RefreshVersion 应失败")
			}
			if n := f.refreshN.Load(); n != 1 {
				t.Fatalf("失败后不该再刷新，共刷了 %d 次", n)
			}
		})
	}
}

// 刷新请求没发出去（连接被拒）：不写 state，不拦；旧令牌还没过期就先用旧令牌，过期了回普通的网络错。
func TestRefreshNotSent(t *testing.T) {
	f := newFake(t)
	e := f.exec(fixedNow)
	dead := httptest.NewServer(http.NotFoundHandler())
	dead.Close()
	e.opt.Settings = tokenAt(dead.URL+"/oauth/token", nil)
	c := freshCred()
	c.ExpiresAt = t0.Add(time.Minute)
	a := f.writeCred(c)
	r, err := e.Credential(context.Background(), a, f.srv.Client())
	if err != nil {
		t.Fatalf("旧令牌还没过期，应先用它：%v", err)
	}
	eqSecret(t, "Authorization", r.Header.Get("Authorization"), "Bearer test-access-1")
	c.ExpiresAt = t0.Add(-time.Minute)
	a = f.writeCred(c)
	_, err = e.Credential(context.Background(), a, f.srv.Client())
	if _, auth := cred.IsAuth(err); err == nil || auth {
		t.Fatalf("令牌已过期又刷不了，应回普通网络错：%v", err)
	}
	if got := f.readCred(t, a).State; got != "" {
		t.Fatalf("请求没发出去不该写 state：%q", got)
	}
	if err := e.Check(a); err != nil {
		t.Fatalf("没拦住，Check 应通过：%v", err)
	}
}

// 刷新请求发出去了但没拿到回复（服务器读完请求就断开）：结果未知，写 needs_human。
func TestRefreshSentNoReply(t *testing.T) {
	f := newFake(t)
	e := f.exec(fixedNow)
	hang := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			_ = conn.Close()
		}
	}))
	defer hang.Close()
	e.opt.Settings = tokenAt(hang.URL+"/oauth/token", nil)
	c := freshCred()
	c.ExpiresAt = t0.Add(-time.Minute)
	a := f.writeCred(c)
	_, err := e.Credential(context.Background(), a, f.srv.Client())
	if ae, ok := cred.IsAuth(err); !ok || ae.Reason != cred.AuthNeedsHuman {
		t.Fatalf("发出后断开应是 needs_human：%v", err)
	}
	if f.readCred(t, a).State != store.StateNeedsHuman {
		t.Fatal("存下的 state 应是 needs_human")
	}
}

// 回 401 的请求用的是旧令牌，凭据里已经换成新的：强制刷新不再发请求。
func TestRefreshSkipsWhenTokenAlreadyNew(t *testing.T) {
	f := newFake(t)
	e := f.exec(fixedNow)
	a := f.writeCred(freshCred())
	old, err := e.Credential(context.Background(), a, f.srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	if err := e.RefreshVersion(context.Background(), a, old.Version, f.srv.Client()); err != nil {
		t.Fatal(err)
	}
	if err := e.RefreshVersion(context.Background(), a, old.Version, f.srv.Client()); err != nil { // 刷新做完以后才到的 401
		t.Fatal(err)
	}
	if n := f.refreshN.Load(); n != 1 {
		t.Fatalf("同一个旧令牌应只刷新 1 次，刷了 %d 次", n)
	}
	eqSecret(t, "存下的 refresh_token", f.readCred(t, a).RefreshToken, "test-refresh-new1")
}

func TestSaveFailureBlocksInMemory(t *testing.T) {
	f := newFake(t)
	e := f.exec(fixedNow)
	c := freshCred()
	c.ExpiresAt = t0.Add(time.Minute)
	a := f.writeCred(c)
	f.creds.saveErr = errors.New("磁盘满")
	_, err := e.Credential(context.Background(), a, f.srv.Client())
	if ae, ok := cred.IsAuth(err); !ok || ae.Reason != cred.AuthNeedsHuman {
		t.Fatalf("写数据库失败应是 needs_human：%v", err)
	}
	// 数据库没改（state 也没写进去），但内存拦住，不再拿旧 refresh token 刷新。
	if _, err := e.Credential(context.Background(), a, f.srv.Client()); err == nil {
		t.Fatal("应被内存拦住")
	}
	if n := f.refreshN.Load(); n != 1 {
		t.Fatalf("不该再刷新，共刷了 %d 次", n)
	}
	// 人工重新登录：重新加号换了新的 refresh token，就放开。
	c2 := freshCred()
	c2.RefreshToken = "test-refresh-relogin"
	f.writeCred(c2)
	if _, err := e.Credential(context.Background(), a, f.srv.Client()); err != nil {
		t.Fatalf("换了 refresh token 应能用：%v", err)
	}
}

func TestCredentialProblems(t *testing.T) {
	f := newFake(t)
	e := f.exec(fixedNow)
	_, err := e.Credential(context.Background(), cred.Account{ID: "cx09", Slot: "oauth"}, f.srv.Client())
	if ae, ok := cred.IsAuth(err); !ok || ae.Reason != cred.AuthMissing {
		t.Fatalf("数据库里没有凭据应是 missing：%v", err)
	}
	c := freshCred()
	c.State = "strange"
	if _, err := e.Credential(context.Background(), f.writeCred(c), f.srv.Client()); err == nil {
		t.Fatal("不认识的 state 应拦住")
	} else if ae, _ := cred.IsAuth(err); ae.Reason != cred.AuthNeedsHuman {
		t.Fatalf("不认识的 state 应是 needs_human：%v", err)
	}
}

func TestForcedRefresh(t *testing.T) {
	f := newFake(t)
	e := f.exec(fixedNow)
	a := f.writeCred(freshCred()) // 还有 1 小时
	if err := e.RefreshVersion(context.Background(), a, v1, f.srv.Client()); err != nil {
		t.Fatal(err)
	}
	if f.refreshN.Load() != 1 {
		t.Fatal("强制刷新应发请求")
	}
	eqSecret(t, "存下的 refresh_token", f.readCred(t, a).RefreshToken, "test-refresh-new1")
}

// 上游回 401 时强制刷新；这时正好有一个因快过期发起的刷新在进行。
// 强制刷新先等它结束；它已经换了令牌，回 401 的那一版不再刷新。新的一版再回 401 才刷第 2 次，
// 用的是第 1 次换来的 refresh token（只能用一次）。
func TestForcedRefreshDuringExpiringRefresh(t *testing.T) {
	f := newFake(t)
	f.tokenDelay = 100 * time.Millisecond
	e := f.exec(fixedNow)
	c := freshCred()
	c.ExpiresAt = t0.Add(time.Minute)
	a := f.writeCred(c)
	done := make(chan error, 1)
	go func() {
		_, err := e.Credential(context.Background(), a, f.srv.Client())
		done <- err
	}()
	for f.refreshN.Load() == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	if err := e.RefreshVersion(context.Background(), a, v1, f.srv.Client()); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if n := f.refreshN.Load(); n != 1 {
		t.Fatalf("回 401 的那一版已经换掉，应只刷新 1 次，刷了 %d 次", n)
	}
	if err := e.RefreshVersion(context.Background(), a, cred.VersionOf("test-access-new1"), f.srv.Client()); err != nil {
		t.Fatal(err)
	}
	if n := f.refreshN.Load(); n != 2 {
		t.Fatalf("新的一版回 401 应再刷新，共刷了 %d 次", n)
	}
	eqSecret(t, "存下的 refresh_token", f.readCred(t, a).RefreshToken, "test-refresh-new2")
	f.mu.Lock()
	second := f.forms[1]["refresh_token"]
	f.mu.Unlock()
	if len(second) != 1 {
		t.Fatal("第 2 次刷新没带 refresh_token")
	}
	eqSecret(t, "第 2 次刷新的 refresh_token", second[0], "test-refresh-new1")
}
