package app_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"rosetta/app"
	"rosetta/store"
	"rosetta/testsupport/fakecodex"
	"rosetta/testsupport/pluginids"
)

// 上游回复头里的 x-codex-* 用量写进数据库（假服务的 UsageHeaders：primary 是每周窗口、用了 12%）；
// 每个请求写一行请求记录，不含内容；/status 带最新用量。
func TestUsageAndRequestsStored(t *testing.T) {
	e := newEnv(t, []string{"cx01"}, conf{})
	e.fc.Push(fakecodex.Text("resp_1", "好的。"))
	_ = readAll(t, e.post(context.Background(), round1Body()).Body)
	ctx := context.Background()
	var us []store.Usage
	e.eventually("用量写进数据库", func() bool {
		us, _ = e.gw.Store.Usage(ctx)
		return len(us) == 1
	})
	u := us[0]
	if u.Account != "cx01" || u.Minutes != 10080 || u.UsedPercent != 12 || u.ResetAt.Unix() != 1763600000 || u.SeenAt.IsZero() {
		t.Fatalf("用量：%+v", u)
	}
	var rs []store.RequestRecord
	e.eventually("请求记录写进数据库", func() bool {
		rs, _ = e.gw.Store.Requests(ctx, store.RequestQuery{Limit: 10})
		return len(rs) == 1
	})
	r := rs[0]
	got := fmt.Sprint(r.Key, r.User, r.Model, r.Plugin, r.Platform, r.Account, r.Attempts, r.Status, r.StreamFailed, r.Outcome, r.RequestID != "", r.At.IsZero())
	if want := fmt.Sprint("tester", "tester", "gpt-6.1-sol", pluginids.OpenAI, "openai", "cx01", 1, 200, false, store.OutcomeOK, true, false); got != want {
		t.Fatalf("请求记录：%+v", r)
	}
	// token 数从 response.completed 的 usage 来（假服务：输入 120 其中缓存 20，输出 30）。
	if r.Tokens == nil || *r.Tokens != (store.Tokens{Input: 100, CacheRead: 20, Output: 30}) {
		t.Fatalf("token 数：%+v", r.Tokens)
	}
	// 流式成功请求要记首字耗时（收到请求到首个语义内容块）。
	if r.FirstTokenMS == nil || *r.FirstTokenMS < 0 || *r.FirstTokenMS > r.Millis {
		t.Fatalf("首字耗时：%v（总耗时 %d）", r.FirstTokenMS, r.Millis)
	}
	_, s := e.call(http.MethodGet, "/status")
	for _, want := range []string{`"account":"cx01","scope":"","window_minutes":10080,"used_percent":12`} {
		if !strings.Contains(s, want) {
			t.Fatalf("/status 应含 %s：%s", want, s)
		}
	}
}

// 服务在跑时加号（相当于命令行 rosetta account add）：下一个请求就挑得到它（每个请求开头查账号的版本号，变了先重拼快照）。
// 同一个会话粘在同一个号上，所以加号以后换着会话发，直到挑到 cx02（最多 16 个会话）。
func TestAccountAddedWhileRunning(t *testing.T) {
	e := newEnv(t, []string{"cx01"}, conf{})
	ctx := context.Background()
	e.fc.Push(fakecodex.Text("resp_0", "零"))
	_ = readAll(t, e.post(ctx, round1Body()).Body)
	if err := e.gw.Store.AddAccount(ctx, store.Account{ID: "cx02", Plugin: pluginids.OpenAI, Platform: "openai", Enabled: true}, fakeCred("cx02")); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 16; i++ {
		e.fc.Push(fakecodex.Text("resp_1", "一"))
		_ = readAll(t, e.postSession(ctx, fmt.Sprintf("sess-add-%d", i), round1Body()).Body)
		reqs := e.responses()
		if reqs[len(reqs)-1].Header.Get("Authorization") == "Bearer test-access-cx02" {
			return
		}
	}
	t.Fatal("加号以后 16 个会话都没挑到 cx02")
}

// 冷却写进数据库；重启（同一个配置目录再建一个网关）后读回来，照样不挑这个号。
func TestCooldownSurvivesRestart(t *testing.T) {
	e := newEnv(t, []string{"cx01", "cx02"}, conf{})
	ctx := context.Background()
	e.fc.Push(fakecodex.UsageLimit(http.StatusTooManyRequests, time.Now().Add(5*time.Hour), 18000), fakecodex.Text("resp_2", "好的。"))
	_ = readAll(t, e.post(ctx, round1Body()).Body)
	cs, err := e.gw.Store.Cooldowns(ctx, time.Now())
	if err != nil || len(cs) != 1 || cs[0].Account != "cx01" || cs[0].Reason != "window_exhausted" {
		t.Fatalf("数据库里的冷却：%+v %v", cs, err)
	}
	if err := e.gw.Close(); err != nil {
		t.Fatal(err)
	}
	pluginids.Seed(t, e.dir)
	gw, err := app.New(e.dir, app.Options{Poll: -1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = gw.Close() })
	act := gw.Pool.Active()
	if len(act) != 1 || act[0].Account != "cx01" || act[0].Rule != "codex.429-usage-limit" {
		t.Fatalf("重启后的冷却：%+v", act)
	}
}

// 摘除 1 秒内跨进程可见（设计稿 5.6）：两个网关用同一个数据库（相当于两个工作进程）。
// 第一个的 cx01 回 usage_limit 被摘除；第二个 1 秒内重拼快照（Run 每秒一次，这里手动 Refresh），同一个会话也不再挑 cx01。
func TestEjectVisibleAcrossGateways(t *testing.T) {
	e := newEnv(t, []string{"cx01", "cx02"}, conf{})
	g2, err := app.New(e.dir, app.Options{Poll: -1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = g2.Close() })
	srv2 := httptest.NewServer(g2.Handler)
	t.Cleanup(srv2.Close)

	e.fc.Push(fakecodex.UsageLimit(http.StatusTooManyRequests, time.Now().Add(time.Hour), 0), fakecodex.Text("resp_1", "好"))
	_ = readAll(t, e.post(context.Background(), round1Body()).Body)
	ejected := time.Now()
	if rs := e.responses(); len(rs) != 2 || rs[0].Header.Get("Authorization") != "Bearer test-access-cx01" {
		t.Fatalf("第一个网关应该先挑 cx01、再换号：%d 个上游请求", len(rs))
	}
	for !hasCooldown(g2, "cx01") {
		if time.Since(ejected) > 1500*time.Millisecond {
			t.Fatal("第二个网关 1.5 秒内没看到 cx01 的摘除")
		}
		time.Sleep(50 * time.Millisecond)
		if err := g2.Refresh(); err != nil {
			t.Fatal(err)
		}
	}
	e.fc.Push(fakecodex.Text("resp_2", "好"))
	two := &env{t: t, fc: e.fc, gw: g2, srv: srv2, dir: e.dir}
	res := two.post(context.Background(), round1Body())
	_ = readAll(t, res.Body)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("第二个网关：状态码 %d", res.StatusCode)
	}
	rs := e.responses()
	bearer(t, rs[len(rs)-1], "test-access-cx02")
}

// hasCooldown：网关的冷却记录里有没有这个号。
func hasCooldown(g *app.Gateway, acct string) bool {
	for _, c := range g.Pool.Active() {
		if c.Account == acct {
			return true
		}
	}
	return false
}
