package oauth_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"rosetta/account"

	"rosetta/sdk/cred"

	"rosetta/auth"
	convanthropic "rosetta/conv/anthropic"
	"rosetta/conv/antigravity"
	"rosetta/conv/codex"
	"rosetta/core"
	"rosetta/executor/anthropic"
	"rosetta/executor/google"
	"rosetta/executor/oauth"
	"rosetta/executor/openai"
	"rosetta/store"
	"rosetta/store/sqlite"
)

// 刷新令牌失败的分类（用户 11-25 定，cpa-compare 报告“要你定的事”第 2 件）。三家真的执行器，刷新请求发到本机假服务；
// 每类失败断言号的状态（数据库里的 state、节点摘除到哪）和下次刷新的时刻。令牌全是假值，不发真实请求。
//
//	| 失败                               | Google      | Codex、Anthropic |
//	| 没发出去（连接被拒、TLS 握手失败、 | 稍后再刷    | 稍后再刷         |
//	| 代理拒绝 CONNECT、DNS 查不到）     |             |                  |
//	| 结果未知（5xx、超时、读回复中断）  | 稍后再刷    | needs_human      |
//	| 明确的拒绝（invalid_grant、401）   | relogin     | relogin          |

var c0 = time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)

// family 是一家上游：怎么建它的执行器，结果未知时 refresh token 还能不能再用。
type family struct {
	name     string
	reusable bool // 结果未知时稍后再刷（Google 的 refresh token 不轮换）
	mk       func(tokenURL string, st store.Store, now func() time.Time) cred.Executor
}

var families = []family{
	{"google", true, func(u string, st store.Store, now func() time.Time) cred.Executor {
		o := antigravity.Defaults()
		o.TokenURL, o.TLS = u, nil // 不按档案建连接：刷新请求走 client（测试数它发了几次）
		return google.New(google.Options{Settings: func(cred.Account) *antigravity.Options { return &o }, Creds: st,
			NewTokens: oauth.Maker(st, now), Fetch: core.NewFetcher(), Now: now})
	}},
	{"codex", false, func(u string, st store.Store, now func() time.Time) cred.Executor {
		o := codex.Defaults()
		o.TokenURL = u
		return openai.New(openai.Options{Settings: func(cred.Account) *codex.Options { return &o }, NewTokens: oauth.Maker(st, now), Now: now})
	}},
	{"anthropic", false, func(u string, st store.Store, now func() time.Time) cred.Executor {
		o := convanthropic.SubDefaults()
		o.TokenURL = u
		// 地址也指向本机假服务：刷新后照官方取一次 profile（认套餐），不能发到真的 api.anthropic.com
		return anthropic.New(anthropic.Options{BaseURL: origin(u), Settings: func(cred.Account) *convanthropic.SubOptions { return &o }, Creds: st,
			NewTokens: oauth.Maker(st, now), Now: now})
	}},
}

// counter 数刷新请求（每个 POST 的 RoundTrip 算一次，没发出去的也算；刷新后 anthropic 取 profile 的 GET 不算）。
type counter struct {
	n  atomic.Int32
	rt http.RoundTripper
}

func (c *counter) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method == http.MethodPost {
		c.n.Add(1)
	}
	return c.rt.RoundTrip(r)
}

// origin 是地址 u 的 scheme 加主机（去掉路径）；u 写错时原样返回。
func origin(u string) string {
	p, err := url.Parse(u)
	if err != nil || p.Host == "" {
		return u
	}
	return p.Scheme + "://" + p.Host
}

// rig 是一个号、一个数据库、一家的执行器，和数它刷新次数的客户端。时钟由 now 定。
type rig struct {
	t     *testing.T
	st    store.Store
	ex    cred.Executor
	creds *auth.Credentials
	cnt   *counter
	cl    *http.Client // 这个号自己的客户端（经 cnt 发）
	now   time.Time
	acct  account.Account
}

// newRig 建执行器。tr 为 nil 时用标准的 Transport；回复头等 300 毫秒就算超时（“发出后超时”那一类）。
func newRig(t *testing.T, f family, tokenURL string, tr *http.Transport, exp time.Time) *rig {
	t.Helper()
	if tr == nil {
		tr = &http.Transport{}
	}
	tr.ResponseHeaderTimeout = 300 * time.Millisecond
	t.Cleanup(tr.CloseIdleConnections)
	st, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "r.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	r := &rig{t: t, st: st, cnt: &counter{rt: tr}, now: c0,
		acct: account.Account{ID: "acct01", Platform: f.name, InferenceSlot: "oauth", Auth: cred.AuthOAuth, Gen: 1}}
	// 账号编号、设备编号、项目编号都先写好：取凭据时只发刷新请求，不去取身份、不开通。
	c := store.Credential{AccessToken: "test-access-0", RefreshToken: "test-refresh-0", ExpiresAt: exp, State: store.StateOK,
		AccountID: "test-account-uuid", DeviceID: strings.Repeat("ab", 32), ProjectID: "test-project"}
	if err := st.AddAccount(context.Background(), store.Account{ID: r.acct.ID, Platform: f.name, Auth: cred.AuthOAuth, Enabled: true}, c); err != nil {
		t.Fatal(err)
	}
	r.ex, r.cl = f.mk(tokenURL, st, func() time.Time { return r.now }), &http.Client{Transport: r.cnt}
	r.creds = auth.New(func(string) (account.Account, auth.Provider, *http.Client, bool) { return r.acct, r.ex, r.cl, true },
		func() time.Time { return r.now })
	return r
}

func (r *rig) state() string {
	r.t.Helper()
	c, err := r.st.Credential(context.Background(), r.acct.ID, r.acct.InferenceSlot)
	if err != nil {
		r.t.Fatal(err)
	}
	return c.State
}

func (r *rig) tries() int { return int(r.cnt.n.Load()) }

// get 走业务包的 auth.Credentials（核心看到的就是它）：返回凭据或 *core.CredError。
func (r *rig) get() (core.Credential, *core.CredError) {
	cr, err := r.creds.Get(context.Background(), r.acct.ID, r.acct.Gen)
	if err == nil {
		return cr, nil
	}
	var ce *core.CredError
	if !errors.As(err, &ce) {
		r.t.Fatalf("Get 应回 *core.CredError：%v", err)
	}
	if strings.Contains(err.Error(), "test-refresh") || strings.Contains(err.Error(), "test-access") {
		r.t.Fatal("错误文字里有令牌")
	}
	return cr, ce
}

// expectLater：旧令牌已过期，刷新失败后稍后再刷。state 不变；节点摘除到 c0+RetryLater；
// 这个时刻以前不再发刷新请求，到了就再发一次。
func (r *rig) expectLater() {
	r.t.Helper()
	_, ce := r.get()
	next := c0.Add(oauth.RetryLater)
	if ce == nil || ce.Kind != core.Later || !ce.Until.Equal(next) {
		r.t.Fatalf("要 Later、摘除到 %s：%+v", next.Format(time.TimeOnly), ce)
	}
	if _, isAuth := cred.IsAuth(ce.Err); isAuth {
		r.t.Fatalf("稍后再刷不是令牌不可用：%v", ce.Err)
	}
	if s := r.state(); s != store.StateOK {
		r.t.Fatalf("state 应不变（ok）：%q", s)
	}
	if r.tries() != 1 {
		r.t.Fatalf("刷新请求应 1 次：%d", r.tries())
	}
	r.now = next.Add(-time.Second)
	_, _ = r.get()
	if err := r.ex.RefreshVersion(context.Background(), r.acct.View(), cred.VersionOf("test-access-0"), r.cl); err == nil {
		r.t.Fatal("等的时间内强制刷新应失败")
	}
	if r.tries() != 1 {
		r.t.Fatalf("%s 以前不该再刷：刷了 %d 次", next.Format(time.TimeOnly), r.tries())
	}
	r.now = next
	_, _ = r.get()
	if r.tries() != 2 {
		r.t.Fatalf("到 %s 应再刷一次：刷了 %d 次", next.Format(time.TimeOnly), r.tries())
	}
}

// expectStuck：刷新失败写了 state，摘除 8 天，以后不再发刷新请求。
func (r *rig) expectStuck(state string) {
	r.t.Helper()
	_, ce := r.get()
	if ce == nil || ce.Kind != core.Relogin || !ce.Until.Equal(c0.Add(auth.BrokenFor)) {
		r.t.Fatalf("要 Relogin、摘除 8 天：%+v", ce)
	}
	if a, ok := cred.IsAuth(ce.Err); !ok || string(a.Reason) != state {
		r.t.Fatalf("原因要 %s：%v", state, ce.Err)
	}
	if s := r.state(); s != state {
		r.t.Fatalf("state 应是 %s：%q", state, s)
	}
	r.now = c0.Add(time.Hour)
	_, _ = r.get()
	_ = r.ex.RefreshVersion(context.Background(), r.acct.View(), cred.VersionOf("test-access-0"), r.cl)
	if r.tries() != 1 {
		r.t.Fatalf("写了 state 以后不该再刷：刷了 %d 次", r.tries())
	}
}

// notSent 是 4 种“请求肯定没发出去”：返回刷新地址和客户端的 Transport。
var notSent = []struct {
	name string
	mk   func(t *testing.T) (string, *http.Transport)
}{
	{"连接被拒", func(*testing.T) (string, *http.Transport) {
		// 拨号直接回“连接被拒”。不用“开一个服务再关掉”：全量测试并行时，关掉的端口可能被别的测试马上占用，请求就真发出去了。
		return "http://127.0.0.1:1/token", &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
			return nil, &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
		}}
	}},
	{"TLS 握手失败", func(t *testing.T) (string, *http.Transport) {
		plain := httptest.NewServer(http.NotFoundHandler()) // 不说 TLS：客户端的 ClientHello 换回一个 HTTP 400
		t.Cleanup(plain.Close)
		return "https://" + plain.Listener.Addr().String() + "/token", nil
	}},
	{"代理拒绝 CONNECT", func(t *testing.T) (string, *http.Transport) {
		proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusForbidden)
		}))
		t.Cleanup(proxy.Close)
		pu, _ := url.Parse(proxy.URL)
		return "https://oauth.invalid/token", &http.Transport{Proxy: http.ProxyURL(pu)} // 主机名交给代理，本机不查 DNS
	}},
	{"DNS 查不到", func(*testing.T) (string, *http.Transport) {
		return "http://oauth.invalid/token", &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
			return nil, &net.DNSError{Err: "no such host", Name: "oauth.invalid", IsNotFound: true}
		}}
	}},
}

// server 起一个假的刷新接口，每次都用 h 回。
func server(t *testing.T, h http.HandlerFunc) string {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return s.URL + "/token"
}

func reply(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

// unknown 是 3 种“发出去了但结果不知道”。
var unknown = []struct {
	name string
	h    http.HandlerFunc
}{
	{"503", reply(503, `{"error":"backend_error"}`)},
	{"超时", func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		select { // 比客户端等回复头的 300 毫秒长
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
		}
	}},
	{"读回复中断", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"access_token":`)
		w.(http.Flusher).Flush()
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			_ = conn.Close()
		}
	}},
}

// 没发出去：三家都稍后再刷。
func TestRefreshNotSentLater(t *testing.T) {
	for _, f := range families {
		for _, ns := range notSent {
			t.Run(f.name+"/"+ns.name, func(t *testing.T) {
				u, tr := ns.mk(t)
				newRig(t, f, u, tr, c0.Add(-time.Minute)).expectLater()
			})
		}
	}
}

// 没发出去、旧令牌还没过期（离过期 1 分钟，不到 3 分钟就刷新）：先用旧令牌，下次刷新提前到过期时刻。
func TestRefreshLaterBeforeExpiry(t *testing.T) {
	for _, f := range families {
		t.Run(f.name, func(t *testing.T) {
			u, tr := notSent[0].mk(t)
			exp := c0.Add(time.Minute)
			r := newRig(t, f, u, tr, exp)
			cr, ce := r.get()
			if ce != nil || cr.Header.Get("Authorization") != "Bearer test-access-0" {
				t.Fatalf("应先用旧令牌：%+v", ce)
			}
			r.now = exp.Add(-time.Second)
			_, _ = r.get()
			if r.tries() != 1 {
				t.Fatalf("过期以前不该再刷：%d", r.tries())
			}
			r.now = exp
			_, _ = r.get()
			if r.tries() != 2 || r.state() != store.StateOK {
				t.Fatalf("到过期时刻应再刷一次、state 不变：%d %q", r.tries(), r.state())
			}
		})
	}
}

// 结果未知：Google 稍后再刷；Codex、Anthropic 写 needs_human。
func TestRefreshUnknown(t *testing.T) {
	for _, f := range families {
		for _, u := range unknown {
			t.Run(f.name+"/"+u.name, func(t *testing.T) {
				r := newRig(t, f, server(t, u.h), nil, c0.Add(-time.Minute))
				if f.reusable {
					r.expectLater()
				} else {
					r.expectStuck(store.StateNeedsHuman)
				}
			})
		}
	}
}

// Google 的 429 也稍后再刷（refresh token 不轮换）；Google 别的 4xx 不认识，照旧 needs_human。
func TestGoogleRefreshOther(t *testing.T) {
	g := families[0]
	t.Run("429", func(t *testing.T) {
		newRig(t, g, server(t, reply(429, `{"error":"rate_limit_exceeded"}`)), nil, c0.Add(-time.Minute)).expectLater()
	})
	t.Run("403", func(t *testing.T) {
		newRig(t, g, server(t, reply(403, `{"error":"forbidden"}`)), nil, c0.Add(-time.Minute)).expectStuck(store.StateNeedsHuman)
	})
	t.Run("503 带 invalid_grant", func(t *testing.T) {
		newRig(t, g, server(t, reply(503, `{"error":"invalid_grant"}`)), nil, c0.Add(-time.Minute)).expectStuck(store.StateRelogin)
	})
}

// 明确的拒绝：三家都写 relogin，不再刷。
func TestRefreshRejected(t *testing.T) {
	cases := []struct {
		name string
		h    http.HandlerFunc
	}{
		{"invalid_grant", reply(400, `{"error":"invalid_grant","error_description":"Bad Request"}`)},
		{"401", reply(401, `{}`)},
	}
	for _, f := range families {
		for _, c := range cases {
			t.Run(f.name+"/"+c.name, func(t *testing.T) {
				newRig(t, f, server(t, c.h), nil, c0.Add(-time.Minute)).expectStuck(store.StateRelogin)
			})
		}
	}
}

// Google 回 503 以后稍后再刷，到时刻刷新成功：拿同一个 refresh token 换到新令牌，state 还是 ok。
func TestGoogleLaterThenOK(t *testing.T) {
	var fail atomic.Bool
	fail.Store(true)
	u := server(t, func(w http.ResponseWriter, r *http.Request) {
		if fail.Load() {
			reply(503, `{}`)(w, r)
			return
		}
		reply(200, `{"access_token":"test-access-1","expires_in":3600}`)(w, r)
	})
	r := newRig(t, families[0], u, nil, c0.Add(-time.Minute))
	if _, ce := r.get(); ce == nil || ce.Kind != core.Later {
		t.Fatalf("第一次要 Later：%+v", ce)
	}
	fail.Store(false)
	r.now = c0.Add(oauth.RetryLater)
	cr, ce := r.get()
	if ce != nil || cr.Header.Get("Authorization") != "Bearer test-access-1" || r.state() != store.StateOK {
		t.Fatalf("到点应刷新成功：%+v state=%q", ce, r.state())
	}
}
