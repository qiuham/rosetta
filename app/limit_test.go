package app_test

import (
	"bufio"
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"rosetta/store"
	"rosetta/testsupport/fakecodex"
)

// halfReply 是写了第一段文字就停住、等客户端断开的回复：请求一直占着这个号。
func halfReply() fakecodex.Reply {
	full := fakecodex.Text("resp_h", "占着")
	var part []fakecodex.Event
	for _, ev := range full.Events {
		part = append(part, ev)
		if ev.Name == "response.output_text.delta" {
			break
		}
	}
	return fakecodex.Reply{Status: http.StatusOK, Events: part, Hang: true}
}

// waitFirstLine 等回复的第一行到（说明请求已经在上游发出、写给了客户端）。
func waitFirstLine(t *testing.T, res *http.Response) {
	t.Helper()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("状态 %d", res.StatusCode)
	}
	if _, err := bufio.NewReader(res.Body).ReadString('\n'); err != nil {
		t.Fatal(err)
	}
}

// 每个号的并发上限（limits.max_concurrency）：
//  1. 同一个会话粘在 cx01 上；cx01 满了（上限 1），第二个请求换到 cx02，不等、不冷却 cx01；
//  2. 两个号都满了：第三个请求在挑到的号上等，等到上限回 429（不发上游）；
//  3. 等的时候有号放出名额：等到的请求照常发出。
//
// 不限并发时（以前），第二个请求照粘性还发到 cx01。
func TestAccountConcurrency(t *testing.T) {
	e := newEnv(t, []string{"cx01", "cx02"}, conf{limits: "limits: {first_byte_timeout: 5s, idle_timeout: 5s, max_retry_wait: 1s, " +
		"max_concurrency: 1, max_concurrency_wait: 1s}\n"})
	e.fc.Push(halfReply(), halfReply(), fakecodex.Text("resp_3", "等到了"))
	ctxA, cancelA := context.WithCancel(context.Background())
	defer cancelA()
	waitFirstLine(t, e.post(ctxA, round1Body()))
	first := e.responses()[0]
	ctxB, cancelB := context.WithCancel(context.Background())
	defer cancelB()
	waitFirstLine(t, e.post(ctxB, round1Body()))
	rs := e.responses()
	if len(rs) != 2 || rs[0].Header.Get("Authorization") == rs[1].Header.Get("Authorization") {
		t.Fatalf("第二个请求要换到另一个号：上游收到 %d 个，令牌相同=%v", len(rs), len(rs) == 2)
	}
	if cds := e.gw.Pool.Active(); len(cds) != 0 {
		t.Fatalf("号满了不冷却：%v", cds)
	}

	start := time.Now()
	res := e.post(context.Background(), round1Body())
	b := string(readAll(t, res.Body))
	if res.StatusCode != http.StatusTooManyRequests || !strings.Contains(b, "并发满了") || time.Since(start) < 900*time.Millisecond {
		t.Fatalf("两个号都满：等到上限（1 秒）后回 429：%d %s，用了 %s", res.StatusCode, b, time.Since(start))
	}
	if n := len(e.responses()); n != 2 {
		t.Fatalf("号都满时不发上游：收到 %d 个", n)
	}

	done := make(chan *http.Response, 1)
	go func() { done <- e.post(context.Background(), round1Body()) }()
	time.Sleep(100 * time.Millisecond)
	cancelA() // cx01 放出名额
	select {
	case res := <-done:
		content, _ := assemble(t, sseEvents(t, res.Body))
		if res.StatusCode != http.StatusOK || len(content) != 1 || content[0]["text"] != "等到了" {
			t.Fatalf("等到名额后要照常回：%d %v", res.StatusCode, content)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("放出名额以后还在等")
	}
	rs = e.responses()
	if len(rs) != 3 || rs[2].Header.Get("Authorization") != first.Header.Get("Authorization") {
		t.Fatalf("等到的是 cx01 的名额：上游收到 %d 个", len(rs))
	}
}

// 号自己的并发上限（rosetta account set --max-concurrency，数据库）盖过配置的：配置不限，两个号各设 1，
// 第二个请求照样换号。改了马上生效（修订号加一，下一个请求重拼快照）。
func TestAccountConcurrencyOverride(t *testing.T) {
	e := newEnv(t, []string{"cx01", "cx02"}, conf{})
	for _, id := range []string{"cx01", "cx02"} {
		if err := e.gw.Store.SetAccountMaxConcurrency(context.Background(), id, 1); err != nil {
			t.Fatal(err)
		}
	}
	e.fc.Push(halfReply(), halfReply())
	ctxA, cancelA := context.WithCancel(context.Background())
	defer cancelA()
	waitFirstLine(t, e.post(ctxA, round1Body()))
	ctxB, cancelB := context.WithCancel(context.Background())
	defer cancelB()
	waitFirstLine(t, e.post(ctxB, round1Body()))
	if rs := e.responses(); len(rs) != 2 || rs[0].Header.Get("Authorization") == rs[1].Header.Get("Authorization") {
		t.Fatalf("号自己的上限要生效：上游收到 %d 个", len(rs))
	}
}

// 所有号都满了：并发换号不消耗 max_attempts；整次请求只等一个 max_concurrency_wait，不按号数重复等。
func TestAccountConcurrencyAllBusyWaitsOnce(t *testing.T) {
	ids := []string{"cx01", "cx02", "cx03", "cx04", "cx05", "cx06"}
	e := newEnv(t, ids, conf{limits: "limits: {first_byte_timeout: 5s, idle_timeout: 5s, max_retry_wait: 1s, " +
		"max_attempts: 6, max_concurrency: 1, max_concurrency_wait: 300ms}\n"})
	replies := make([]fakecodex.Reply, 0, len(ids))
	for range ids {
		replies = append(replies, halfReply())
	}
	e.fc.Push(replies...)
	cancels := make([]context.CancelFunc, 0, len(ids))
	defer func() {
		for _, c := range cancels {
			c()
		}
	}()
	for range ids {
		ctx, cancel := context.WithCancel(context.Background())
		cancels = append(cancels, cancel)
		waitFirstLine(t, e.post(ctx, round1Body()))
	}
	start := time.Now()
	res := e.post(context.Background(), round1Body())
	b := string(readAll(t, res.Body))
	elapsed := time.Since(start)
	if res.StatusCode != http.StatusTooManyRequests || !strings.Contains(b, "并发满了") {
		t.Fatalf("全满应回 429：%d %s", res.StatusCode, b)
	}
	// 6 个号如果每个各等一次要 1.8 秒；只等一次约 300 毫秒。
	if elapsed > 900*time.Millisecond {
		t.Fatalf("全满只等一次 300ms：用了 %s", elapsed)
	}
	if n := len(e.responses()); n != len(ids) {
		t.Fatalf("号都满时不发上游：收到 %d 个", n)
	}
}

// 路由规则只允许 cx01：cx01 并发满时，链外空闲的 cx02 不能误判成“还有空号”跳过排队；应等 max_concurrency_wait 后 429。
func TestConcurrencyRestrictedRouteWaits(t *testing.T) {
	e := newEnv(t, []string{"cx01", "cx02"}, conf{limits: "limits: {first_byte_timeout: 5s, idle_timeout: 5s, max_retry_wait: 1s, " +
		"max_concurrency: 1, max_concurrency_wait: 400ms}\n"})
	rule := &store.RoutingRule{Pattern: "*", Enabled: true, Strategy: "round_robin",
		Stages: []store.RoutingStage{{Targets: []store.RoutingTarget{{Type: store.RoutingAccount, TargetID: "cx01"}}}}}
	if err := e.gw.Store.SaveRoutingRule(context.Background(), rule); err != nil {
		t.Fatal(err)
	}
	if err := e.gw.Refresh(); err != nil {
		t.Fatal(err)
	}
	e.fc.Push(halfReply())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	waitFirstLine(t, e.post(ctx, round1Body()))
	start := time.Now()
	res := e.post(context.Background(), round1Body())
	b := string(readAll(t, res.Body))
	elapsed := time.Since(start)
	if res.StatusCode != http.StatusTooManyRequests || !strings.Contains(b, "并发满了") {
		t.Fatalf("受路由限制的号满了应 429：%d %s", res.StatusCode, b)
	}
	if elapsed < 300*time.Millisecond {
		t.Fatalf("应等 max_concurrency_wait，不该被链外空闲号骗成立即换号：用了 %s", elapsed)
	}
	if n := len(e.responses()); n != 1 {
		t.Fatalf("链外 cx02 不该收到请求：上游收到 %d 个", n)
	}
}

func TestNeverWaitsForBoundAccount(t *testing.T) {
	e := newEnv(t, []string{"cx01", "cx02"}, conf{limits: "rebind_on: never\nlimits: {max_concurrency: 1, max_concurrency_wait: 350ms}\n"})
	e.fc.Push(fakecodex.Text("resp_1", "ok"), halfReply(), fakecodex.Text("resp_3", "wrong account"))
	r := e.post(context.Background(), round1Body())
	readAll(t, r.Body)
	if r.StatusCode != 200 {
		t.Fatal(r.StatusCode)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	waitFirstLine(t, e.post(ctx, round1Body()))
	start := time.Now()
	r = e.post(context.Background(), round1Body())
	readAll(t, r.Body)
	if r.StatusCode != 429 || time.Since(start) < 300*time.Millisecond || len(e.responses()) != 2 {
		t.Fatalf("应等已绑号，不能借空闲号：%d，%v，发出 %d 次", r.StatusCode, time.Since(start), len(e.responses()))
	}
}

// A 失败且没有冷却，B 满。B 不能以为还能回到 A；等待 B 放出名额后应该成功。
func TestExcludedAccountIsNotFree(t *testing.T) {
	e := newEnv(t, []string{"cx01", "cx02"}, conf{limits: "limits: {disable_cooling: true, max_concurrency: 1, max_concurrency_wait: 2s}\n"})
	ctx := context.Background()
	stage := func(id string) store.RoutingStage {
		return store.RoutingStage{Targets: []store.RoutingTarget{{Type: "account", TargetID: id}}}
	}
	rule := &store.RoutingRule{Pattern: "*", Enabled: true, Stages: []store.RoutingStage{stage("cx02")}}
	must(t, e.gw.Store.SaveRoutingRule(ctx, rule))
	e.fc.Push(halfReply(), fakecodex.UsageLimit(429, time.Now().Add(time.Hour), 0), fakecodex.Text("resp_after_wait", "ok"))
	hold, cancel := context.WithCancel(ctx)
	defer cancel()
	waitFirstLine(t, e.postSession(hold, "hold", round1Body()))
	rule.Stages = []store.RoutingStage{stage("cx01"), stage("cx02")}
	must(t, e.gw.Store.SaveRoutingRule(ctx, rule))
	done := make(chan *http.Response, 1)
	go func() { done <- e.postSession(ctx, "retry", round1Body()) }()
	e.eventually("A 已失败", func() bool { return len(e.responses()) >= 2 })
	select {
	case r := <-done:
		t.Fatalf("B 未放出名额就返回 %d", r.StatusCode)
	case <-time.After(100 * time.Millisecond):
	}
	cancel()
	select {
	case r := <-done:
		readAll(t, r.Body)
		if r.StatusCode != 200 || len(e.responses()) != 3 {
			t.Fatalf("等待 B 后：%d %d", r.StatusCode, len(e.responses()))
		}
	case <-time.After(4 * time.Second):
		t.Fatal("B 放出名额后仍未完成")
	}
}
