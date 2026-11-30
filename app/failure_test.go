package app_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"rosetta/store"
	"rosetta/testsupport/fakecodex"

	"rosetta/testsupport/pluginids"
)

// 200 以后流里来了 server_is_overloaded：还没写内容，换号重试，客户端只看到第二个账号的回复。
func TestStreamFailedSwitches(t *testing.T) {
	e := newEnv(t, []string{"cx01", "cx02"}, conf{})
	e.fc.Push(fakecodex.Overloaded(true), fakecodex.Text("resp_2", "第二个账号答的。"))
	res := e.post(context.Background(), round1Body())
	content, _ := assemble(t, sseEvents(t, res.Body))
	if res.StatusCode != http.StatusOK || len(content) != 1 || content[0]["text"] != "第二个账号答的。" {
		t.Fatalf("回复：%d %v", res.StatusCode, content)
	}
	if n := len(e.responses()); n != 2 {
		t.Fatalf("上游应该收到 2 个请求，收到 %d 个", n)
	}
}

// 流没结束就断了（没有 response.completed）：错误表不管它。WebSocket 上一个字没回就断的，同一个号改用 HTTP 再试一次
// （codex.MarkWSFallback，照 sub2api）；HTTP 也一样断了，回 502。上游一共收到 2 个请求。
func TestIncompleteStream(t *testing.T) {
	e := newEnv(t, []string{"cx01"}, conf{})
	full := fakecodex.Text("resp_1", "说一半")
	e.fc.Push(fakecodex.Reply{Status: http.StatusOK, Events: full.Events[:2]}, fakecodex.Reply{Status: http.StatusOK, Events: full.Events[:2]})
	res := e.post(context.Background(), round1Body())
	b := string(readAll(t, res.Body))
	if res.StatusCode != http.StatusBadGateway || !strings.Contains(b, "没结束就断了") {
		t.Fatalf("回复：%d %s", res.StatusCode, b)
	}
	if n := len(e.responses()); n != 2 {
		t.Fatalf("上游应该收到 2 个请求（第二个改用 HTTP），收到 %d 个", n)
	}
}

// 写过内容以后流断了：不重试，在流里写 error 事件。
func TestErrorAfterContent(t *testing.T) {
	e := newEnv(t, []string{"cx01", "cx02"}, conf{})
	full := fakecodex.Text("resp_1", "说一半就断")
	var part []fakecodex.Event
	for _, ev := range full.Events {
		part = append(part, ev)
		if ev.Name == "response.output_text.delta" {
			break
		}
	}
	e.fc.Push(fakecodex.Reply{Status: http.StatusOK, Events: part})
	res := e.post(context.Background(), round1Body())
	evs := sseEvents(t, res.Body)
	if res.StatusCode != http.StatusOK || evs[len(evs)-1].Name != "error" || len(e.responses()) != 1 {
		t.Fatalf("回复：%d，最后一个事件 %s，上游请求 %d 个", res.StatusCode, evs[len(evs)-1].Name, len(e.responses()))
	}
	// 请求记录：状态码 200，但记下流开始后上游出错，结局算 upstream_error。
	var rs []store.RequestRecord
	e.eventually("请求记录写进数据库", func() bool {
		rs, _ = e.gw.Store.Requests(context.Background(), store.RequestQuery{Limit: 10})
		return len(rs) == 1
	})
	// 流中途断了，没有用量：token 数记空，不记 0。
	if r := rs[0]; r.Status != http.StatusOK || !r.StreamFailed || r.Outcome != store.OutcomeUpstreamError || r.Tokens != nil {
		t.Fatalf("请求记录：%+v", r)
	}
}

// 第一个内容块迟迟不来：到 first_byte_timeout 取消上游请求，回 504。
func TestFirstByteTimeout(t *testing.T) {
	e := newEnv(t, []string{"cx01"}, conf{limits: "limits: {first_byte_timeout: 200ms, idle_timeout: 5s}\n"})
	full := fakecodex.Text("resp_1", "来不及")
	e.fc.Push(fakecodex.Reply{Status: http.StatusOK, Events: full.Events[:2], Hang: true})
	start := time.Now()
	res := e.post(context.Background(), round1Body())
	b := string(readAll(t, res.Body))
	if res.StatusCode != http.StatusGatewayTimeout || time.Since(start) > 3*time.Second {
		t.Fatalf("回复：%d %s，用了 %s", res.StatusCode, b, time.Since(start))
	}
	waitCanceled(t, e)
}

func waitCanceled(t *testing.T, e *env) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for e.fc.Canceled() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("3 秒后上游请求还没取消")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// 选项 headers 加的请求头发到上游（以前 outbound 阶段的规则；response_raw、client_out 两个阶段已退役，没有替代）。
func TestStageRules(t *testing.T) {
	e := newEnv(t, []string{"cx01"}, conf{options: "      headers: [{name: X-Test-Out, value: \"1\"}]\n"})
	e.fc.Push(fakecodex.Text("resp_1", "甲甲甲甲"))
	res := e.post(context.Background(), round1Body())
	content, _ := assemble(t, sseEvents(t, res.Body))
	if len(content) != 1 || content[0]["text"] != "甲甲甲甲" {
		t.Fatalf("回复：%v", content)
	}
	if e.responses()[0].Header.Get("X-Test-Out") != "1" {
		t.Fatal("headers 选项加的头没发出去")
	}
}

// 凭据标成 relogin：客户端看到“令牌不可用”和请求编号，看不到账号名和本机路径；账号冷却 8 天。
// 重新登录、删号再加号（rosetta account del、account add）以后不用重启，下一个请求就能用这个号。
func TestReloginRecoversWithoutRestart(t *testing.T) {
	e := newEnv(t, []string{"cx01"}, conf{})
	ctx := context.Background()
	bad := fakeCred("cx01")
	bad.State = store.StateRelogin
	if err := e.gw.Store.SaveTokens(ctx, "cx01", bad); err != nil {
		t.Fatal(err)
	}
	checkReloginReply(t, e)
	if err := e.gw.Store.DeleteAccount(ctx, "cx01"); err != nil {
		t.Fatal(err)
	}
	fresh := fakeCred("cx01")
	fresh.RefreshToken = "test-refresh-relogin"
	if err := e.gw.Store.AddAccount(ctx, store.Account{ID: "cx01", Plugin: pluginids.OpenAI, Platform: "openai", Enabled: true}, fresh); err != nil {
		t.Fatal(err)
	}
	e.fc.Push(fakecodex.Text("resp_1", "好了"))
	res := e.post(ctx, round1Body())
	content, _ := assemble(t, sseEvents(t, res.Body))
	if res.StatusCode != http.StatusOK || len(content) != 1 || content[0]["text"] != "好了" {
		t.Fatalf("重新加号后：%d %v", res.StatusCode, content)
	}
	if len(e.gw.Pool.Active()) != 0 {
		t.Fatal("冷却应已撤掉")
	}
}

// checkReloginReply：回 503“令牌不可用”，带请求编号，不带账号名和本机路径；冷却 8 天；CheckCredentials 查得出来。
func checkReloginReply(t *testing.T, e *env) {
	t.Helper()
	res := e.post(context.Background(), round1Body())
	b := string(readAll(t, res.Body))
	if res.StatusCode != http.StatusServiceUnavailable || !strings.Contains(b, "令牌不可用") || !strings.Contains(b, "请求编号") ||
		strings.Contains(b, "cx01") || strings.Contains(b, e.dir) {
		t.Fatalf("回复：%d %s", res.StatusCode, b)
	}
	if c := e.gw.Pool.Active(); len(c) != 1 || c[0].Reason != "auth" || c[0].Rule != "credential" {
		t.Fatalf("冷却：%+v", c)
	}
	if errs := e.gw.CheckCredentials(); len(errs) != 1 || !strings.Contains(errs[0].Error(), "重新登录") {
		t.Fatalf("CheckCredentials：%v", errs)
	}
}
