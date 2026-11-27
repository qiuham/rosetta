package app_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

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
