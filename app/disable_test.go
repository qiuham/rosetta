package app_test

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"rosetta/app"
	"rosetta/store"
	"rosetta/testsupport/fakecodex"
)

// 上游说号被停用（封号，错误表的预设 disable）：
//  1. 这次请求换号，客户端拿到另一个号的回复；
//  2. 数据库里号被停用、写原因，冷却记 8 天；之后的请求、后台（只走启用的号）都不再用它；
//  3. 人工启用（store.EnableAccount，同 rosetta account set --enabled true）以后停用原因、冷却都清掉，号又能被挑中。
//
// 错误体是合成的（OpenAI 停用账号的错误码 account_deactivated）。
func TestAccountDisabledByUpstream(t *testing.T) {
	e := newEnv(t, []string{"cx01", "cx02"}, conf{})
	e.fc.Push(fakecodex.Reply{Status: http.StatusUnauthorized,
		Body: `{"error":{"message":"Your OpenAI account has been deactivated.","type":"invalid_request_error","code":"account_deactivated"}}`},
		fakecodex.Text("resp_2", "另一个号答的。"))
	res := e.post(context.Background(), round1Body())
	content, _ := assemble(t, sseEvents(t, res.Body))
	if res.StatusCode != http.StatusOK || len(content) != 1 || content[0]["text"] != "另一个号答的。" {
		t.Fatalf("要换号：%d %v", res.StatusCode, content)
	}
	bad := "cx01"
	if e.responses()[0].Header.Get("Authorization") == "Bearer test-access-cx02" {
		bad = "cx02"
	}
	checkDisabled(t, e, bad)
	checkEnable(t, e, bad)
}

// checkDisabled：号被停用、写原因、冷却 8 天、不在账号表里、之后的请求都不发到它。
func checkDisabled(t *testing.T, e *env, bad string) {
	ctx := context.Background()
	e.eventually("号被停用", func() bool {
		a, ok := accountOf(e, bad)
		return ok && !a.Enabled && a.DisabledReason == "disable: account_deactivated"
	})
	cds, _ := e.gw.Store.Cooldowns(ctx, time.Now())
	if len(cds) != 1 || cds[0].Account != bad || time.Until(cds[0].Until) < 7*24*time.Hour || cds[0].Reason != "disabled" {
		t.Fatalf("冷却 8 天：%+v", cds)
	}
	if ids := e.gw.Rosters.Current(ctx).Accounts(); len(ids) != 1 || ids[0].ID == bad {
		t.Fatalf("停用的号不在账号表里（后台同步、探测、挑号都只走它）：%+v", ids)
	}
	for i := range 3 {
		e.fc.Push(fakecodex.Text("resp_x", "好"))
		res := e.post(context.Background(), round1Body())
		readAll(t, res.Body)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("第 %d 个请求：%d", i, res.StatusCode)
		}
	}
	for _, r := range e.responses()[2:] {
		if r.Header.Get("Authorization") == "Bearer test-access-"+bad {
			t.Fatal("停用的号还被挑中")
		}
	}
}

// checkEnable：人工启用以后原因、冷却清掉，号又能被挑中。
func checkEnable(t *testing.T, e *env, bad string) {
	ctx := context.Background()
	if err := store.EnableAccount(ctx, e.gw.Store, bad, time.Now()); err != nil {
		t.Fatal(err)
	}
	if a, _ := accountOf(e, bad); !a.Enabled || a.DisabledReason != "" {
		t.Fatalf("启用以后：%+v", a)
	}
	if cds, _ := e.gw.Store.Cooldowns(ctx, time.Now().Add(time.Second)); len(cds) != 0 {
		t.Fatalf("启用以后冷却要撤掉：%+v", cds)
	}
	// 冷却撤掉以后 1 秒内生效：冷却每秒最多从库里重读一次，serve 每秒重拼快照（Gateway.Run；测试里手动调 Refresh）
	time.Sleep(1100 * time.Millisecond)
	if err := e.gw.Refresh(); err != nil {
		t.Fatal(err)
	}
	for i := range 12 {
		e.fc.Push(fakecodex.Text("resp_y", "好"))
		res := e.postSession(context.Background(), "s-"+strings.Repeat("x", i), round1Body())
		readAll(t, res.Body)
		rs := e.responses()
		if rs[len(rs)-1].Header.Get("Authorization") == "Bearer test-access-"+bad {
			return
		}
	}
	t.Fatal("启用以后号又能被挑中")
}

func accountOf(e *env, id string) (store.Account, bool) {
	as, _ := e.gw.Store.Accounts(context.Background())
	for _, a := range as {
		if a.ID == id {
			return a, true
		}
	}
	return store.Account{}, false
}

// 请求还在上游时号删了又加（同名、世代变了），旧请求这时才收到失败：停用、冷却都不能落到新号上，新号照常接请求。
func TestStaleFailureSparesRebuiltAccount(t *testing.T) {
	for _, c := range []struct {
		name  string
		reply fakecodex.Reply
		log   string // 旧世代被忽略时写的日志：写库在后台，等到它才查结果
	}{
		{"封号", fakecodex.Reply{Status: http.StatusUnauthorized,
			Body: `{"error":{"message":"Your OpenAI account has been deactivated.","type":"invalid_request_error","code":"account_deactivated"}}`},
			"上游说号被停用，但这个号已删或已重建"},
		{"额度用完", fakecodex.UsageLimit(http.StatusTooManyRequests, time.Now().Add(time.Hour), 0), "旧号的冷却不算"},
	} {
		t.Run(c.name, func(t *testing.T) { staleFailure(t, c.reply, c.log) })
	}
}

func staleFailure(t *testing.T, reply fakecodex.Reply, wantLog string) {
	ctx := context.Background()
	e := newEnv(t, []string{"cx01"}, conf{})
	logs := &logBuf{}
	e.start(app.Options{Poll: -1, Log: slog.New(slog.NewTextHandler(logs, nil))})

	// 旧号走 gate：请求到了先卡住，放行后才给假上游
	entered, release := make(chan struct{}, 8), make(chan struct{})
	gate := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		entered <- struct{}{}
		<-release
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(reply.Status)
		_, _ = w.Write([]byte(reply.Body))
	}))
	t.Cleanup(gate.Close)
	base := gate.URL + "/backend-api/codex"
	if err := e.gw.Store.UpdateAccount(ctx, "cx01", store.AccountChange{BaseURL: &base}); err != nil {
		t.Fatal(err)
	}
	old, _ := accountOf(e, "cx01")

	done := make(chan struct{})
	go func() {
		defer close(done)
		req, _ := http.NewRequest(http.MethodPost, e.srv.URL+"/v1/messages", strings.NewReader(round1Body()))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Api-Key", testKey)
		if res, err := http.DefaultClient.Do(req); err == nil {
			_ = res.Body.Close()
		}
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("旧请求没到上游")
	}
	err := e.gw.Store.DeleteAccount(ctx, "cx01")
	if err == nil {
		err = e.gw.Store.AddAccount(ctx, store.Account{ID: "cx01", Platform: "openai", Enabled: true}, fakeCred("cx01"))
	}
	close(release)
	if err != nil {
		t.Fatal(err)
	}
	<-done
	e.eventually("旧世代的失败被忽略", func() bool { return strings.Contains(logs.String(), wantLog) })

	a, ok := accountOf(e, "cx01")
	if !ok || a.Gen == old.Gen || !a.Enabled || a.DisabledReason != "" {
		t.Fatalf("新号不能被停用（旧世代 %d）：%+v", old.Gen, a)
	}
	if cds, _ := e.gw.Store.Cooldowns(ctx, time.Now()); len(cds) != 0 {
		t.Fatalf("库里不能有冷却：%+v", cds)
	}
	if act := e.gw.Pool.Active(); len(act) != 0 {
		t.Fatalf("内存里不能有冷却：%+v", act)
	}
	e.fc.Push(fakecodex.Text("resp_new", "新号答的。"))
	res := e.post(ctx, round1Body())
	content, _ := assemble(t, sseEvents(t, res.Body))
	if res.StatusCode != http.StatusOK || len(content) != 1 || content[0]["text"] != "新号答的。" {
		t.Fatalf("新号照常接请求：%d %v", res.StatusCode, content)
	}
}
