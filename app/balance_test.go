package app_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"rosetta/account"
	"rosetta/admin"
	"rosetta/store"
)

// API key 号的账户余额（v4-billing）：“查询额度”发 GET 插件选项 balance 写的余额接口（DeepSeek 的默认值照官方文档，
// v5-deepseek 起是插件 deepseek 的选项，不在平台上），读出余额、币种，记进数据库；插件没有余额查询的号（Anthropic API key）
// 照旧不支持。全用假上游（合成的回复）。

// balanceUpstream 是假的平台：记下收到的请求，回 status、body。
type balanceUpstream struct {
	mu   sync.Mutex
	reqs []*http.Request
	srv  *httptest.Server
}

func newBalanceUpstream(t *testing.T, status int, body string) *balanceUpstream {
	u := &balanceUpstream{}
	u.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.mu.Lock()
		u.reqs = append(u.reqs, r.Clone(context.Background()))
		u.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(u.srv.Close)
	return u
}

func (u *balanceUpstream) requests() []*http.Request {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]*http.Request(nil), u.reqs...)
}

// storedAccount 是数据库里的号 id（插件编号是生成的）。
func storedAccount(t *testing.T, e *apiEnv, id string) account.Account {
	t.Helper()
	as, err := e.gw.Store.Accounts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range as {
		if a.ID == id {
			return a.Business()
		}
	}
	t.Fatalf("没有号 %s", id)
	return account.Account{}
}

// storedBalance 是数据库里号 id 的余额。
func storedBalance(t *testing.T, e *apiEnv, id string) store.Credits {
	t.Helper()
	cs, err := e.gw.Store.Credits(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cs {
		if c.Account == id {
			return c
		}
	}
	return store.Credits{}
}

// DeepSeek 的三种格式：请求的路径、方法、头对得上官方文档；从合成回复读出余额、币种（币种读回复里的）。
// 号的地址带路径（例 claude 格式的 /anthropic）时，余额接口接在主机后面。
func TestBalancePlatforms(t *testing.T) {
	// api-docs.deepseek.com/api/get-user-balance 的例子，币种改成 USD 看是不是读回复里的
	body := `{"is_available":true,"balance_infos":[{"currency":"USD","total_balance":"110.00","granted_balance":"10.00","topped_up_balance":"100.00"}]}`
	for _, c := range []struct{ format, basePath string }{{"claude", "/anthropic"}, {"chat", ""}, {"responses", ""}} {
		t.Run(c.format, func(t *testing.T) {
			up := newBalanceUpstream(t, 200, body)
			e := newAPIEnv(t, `deepseek: {base_url: "`+up.srv.URL+c.basePath+`", models: ["x-*"]}`, "",
				apiAccount{id: "b01", auth: account.AuthAPIKey, format: c.format, platform: "deepseek"})
			q, ok := e.gw.BalanceQuery(storedAccount(t, e, "b01"))
			if !ok || q.LowBelow != 0.5 || q.WarnBelow != 10 {
				t.Fatalf("余额查询：%+v %v", q, ok)
			}
			res, err := e.gw.Probe(context.Background(), "b01")
			if err != nil || res.Error != "" || res.Balance == nil || *res.Balance != 110 || res.Currency != "USD" {
				t.Fatalf("查询：%+v %v", res, err)
			}
			checkBalanceRequest(t, up, "/user/balance")
			got := storedBalance(t, e, "b01")
			if !got.HasBalance || got.Balance != 110 || got.Currency != "USD" || got.BalanceAt.IsZero() {
				t.Fatalf("存下的：%+v", got)
			}
		})
	}
}

// checkBalanceRequest 查假平台只收到一个请求：GET path，头照官方文档（Bearer、Accept: application/json），不带 x-api-key。
func checkBalanceRequest(t *testing.T, up *balanceUpstream, path string) {
	t.Helper()
	rs := up.requests()
	if len(rs) != 1 {
		t.Fatalf("发了 %d 个请求", len(rs))
	}
	r := rs[0]
	if r.Method != http.MethodGet || r.URL.RequestURI() != path || r.Header.Get("Authorization") != "Bearer test-api-key" ||
		r.Header.Get("Accept") != "application/json" || r.Header.Get("X-Api-Key") != "" {
		t.Fatalf("请求：%s %s %v", r.Method, r.URL.RequestURI(), r.Header)
	}
}

// 插件没有余额查询（Anthropic 的 API key 号）：“查询额度”照旧不支持，不发请求；DeepSeek 的号把选项 balance.path 改成空串也没有。
func TestBalanceNone(t *testing.T) {
	up := newBalanceUpstream(t, 200, `{}`)
	e := newAPIEnv(t, `anthropic: {base_url: "`+up.srv.URL+`"}`, "",
		apiAccount{id: "a01", auth: account.AuthAPIKey})
	if _, ok := e.gw.BalanceQuery(storedAccount(t, e, "a01")); ok {
		t.Fatal("Anthropic API key 号不该有余额查询")
	}
	if _, err := e.gw.Probe(context.Background(), "a01"); !errors.Is(err, admin.ErrProbeUnsupported) {
		t.Fatalf("要不支持：%v", err)
	}
	if n := len(up.requests()); n != 0 {
		t.Fatalf("发了 %d 个请求", n)
	}
	d := newAPIEnv(t, `deepseek: {base_url: "`+up.srv.URL+`", models: ["x-*"]}`, `{balance: {path: ""}}`,
		apiAccount{id: "d01", auth: account.AuthAPIKey, format: "chat", platform: "deepseek"})
	if _, ok := d.gw.BalanceQuery(storedAccount(t, d, "d01")); ok {
		t.Fatal("balance.path 改成空串还有余额查询")
	}
}

// 插件设置的选项 balance 盖默认值：写了别的接口、相减的字段、币种、界线就照它查。
func TestBalanceOption(t *testing.T) {
	up := newBalanceUpstream(t, 200, `{"data":{"total_credits":100.5,"total_usage":25.75}}`)
	e := newAPIEnv(t, `deepseek: {base_url: "`+up.srv.URL+`/v1", models: ["x-*"]}`,
		`{balance: {path: /api/v1/credits, field: "data.total_credits - data.total_usage", currency: usd, warn_below: 50, low_below: 5}}`,
		apiAccount{id: "o01", auth: account.AuthAPIKey, format: "chat", platform: "deepseek"})
	q, ok := e.gw.BalanceQuery(storedAccount(t, e, "o01"))
	if !ok || q.WarnBelow != 50 || q.LowBelow != 5 {
		t.Fatalf("余额查询：%+v %v", q, ok)
	}
	res, err := e.gw.Probe(context.Background(), "o01")
	if err != nil || res.Balance == nil || *res.Balance != 74.75 || res.Currency != "USD" {
		t.Fatalf("查询：%+v %v", res, err)
	}
	if r := up.requests()[0]; r.URL.Path != "/api/v1/credits" {
		t.Fatalf("路径：%s", r.URL.Path)
	}
}

// 上游回错（401）：错误回给管理员，不算接口失败，不改存的余额。
func TestBalanceError(t *testing.T) {
	up := newBalanceUpstream(t, 401, `{"error":{"message":"Authentication Fails"}}`)
	e := newAPIEnv(t, `deepseek: {base_url: "`+up.srv.URL+`", models: ["x-*"]}`, "",
		apiAccount{id: "d01", auth: account.AuthAPIKey, format: "chat", platform: "deepseek"})
	res, err := e.gw.Probe(context.Background(), "d01")
	if err != nil || res.Error == "" || res.Balance != nil {
		t.Fatalf("查询：%+v %v", res, err)
	}
	if got := storedBalance(t, e, "d01"); got.HasBalance {
		t.Fatalf("不该存：%+v", got)
	}
}

// 后台定时查余额（用户 11-29 定，照 sub2api 默认 10 分钟）：新号没存过余额，这一轮就查；存的余额比 balance.every 新时不查，
// 旧了再查；查失败时这个进程隔开 every 再试；every 为 0 不自动查。
func TestBalancesDue(t *testing.T) {
	body := `{"balance_infos":[{"currency":"CNY","total_balance":"86.45"}]}`
	t.Run("默认 600 秒", func(t *testing.T) {
		up := newBalanceUpstream(t, 200, body)
		e := newAPIEnv(t, `deepseek: {base_url: "`+up.srv.URL+`", models: ["x-*"]}`, "",
			apiAccount{id: "d01", auth: account.AuthAPIKey, format: "chat", platform: "deepseek"})
		e.gw.BalancesDue(context.Background(), map[string]time.Time{})
		checkBalanceRequest(t, up, "/user/balance")
		if got := storedBalance(t, e, "d01"); !got.HasBalance || got.Balance != 86.45 {
			t.Fatalf("存下的：%+v", got)
		}
		e.gw.BalancesDue(context.Background(), map[string]time.Time{}) // 换了进程（tried 是空的），存的余额还新
		if n := len(up.requests()); n != 1 {
			t.Fatalf("余额还新，不该再查：发了 %d 个请求", n)
		}
	})
	t.Run("到时候了再查", func(t *testing.T) {
		up := newBalanceUpstream(t, 200, body)
		e := newAPIEnv(t, `deepseek: {base_url: "`+up.srv.URL+`", models: ["x-*"]}`, `{balance: {every: 1}}`,
			apiAccount{id: "d01", auth: account.AuthAPIKey, format: "chat", platform: "deepseek"})
		tried := map[string]time.Time{}
		e.gw.BalancesDue(context.Background(), tried)
		time.Sleep(1100 * time.Millisecond)
		e.gw.BalancesDue(context.Background(), tried)
		if n := len(up.requests()); n != 2 {
			t.Fatalf("过了 1 秒要再查：发了 %d 个请求", n)
		}
	})
	t.Run("查失败隔开再试", func(t *testing.T) {
		up := newBalanceUpstream(t, 401, `{"error":{"message":"Authentication Fails"}}`)
		e := newAPIEnv(t, `deepseek: {base_url: "`+up.srv.URL+`", models: ["x-*"]}`, "",
			apiAccount{id: "d01", auth: account.AuthAPIKey, format: "chat", platform: "deepseek"})
		tried := map[string]time.Time{}
		e.gw.BalancesDue(context.Background(), tried)
		e.gw.BalancesDue(context.Background(), tried)
		if n := len(up.requests()); n != 1 {
			t.Fatalf("查失败后 600 秒内不该再试：发了 %d 个请求", n)
		}
	})
	t.Run("every 为 0 不自动查", func(t *testing.T) {
		up := newBalanceUpstream(t, 200, body)
		e := newAPIEnv(t, `deepseek: {base_url: "`+up.srv.URL+`", models: ["x-*"]}`, `{balance: {every: 0}}`,
			apiAccount{id: "d01", auth: account.AuthAPIKey, format: "chat", platform: "deepseek"})
		e.gw.BalancesDue(context.Background(), map[string]time.Time{})
		if n := len(up.requests()); n != 0 {
			t.Fatalf("发了 %d 个请求", n)
		}
	})
}
