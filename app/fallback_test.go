package app_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"rosetta/testsupport/fakecodex"
)

type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func newTestClock() *testClock { return &testClock{t: time.Now()} }
func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}
func (c *testClock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// TestWSFallbackE2E：WS 正式请求无输出断连 → 同号 HTTP 重试成功；冷却 5 分钟内这个会话后续请求直接 HTTP，
// 别的会话仍走 WS；推进 5 分钟到 deadline 后恢复 WS。
func TestWSFallbackE2E(t *testing.T) {
	clk := newTestClock()
	e := newEnv(t, []string{"cx01"}, conf{now: clk.Now})
	close1009 := fakecodex.Reply{Status: http.StatusOK, Events: []fakecodex.Event{}, CloseCode: 1009}
	e.fc.Push(close1009, fakecodex.Text("resp_1", "好"), fakecodex.Text("resp_2", "再来"), fakecodex.Text("resp_o", "别会话"), fakecodex.Text("resp_3", "恢复"))

	res := e.post(context.Background(), round1Body())
	content, _ := assemble(t, sseEvents(t, res.Body))
	if res.StatusCode != http.StatusOK || len(content) != 1 || content[0]["text"] != "好" {
		t.Fatalf("回退后回复：%d %v", res.StatusCode, content)
	}
	rs := e.responses()
	if len(rs) != 2 || rs[0].Conn == 0 || rs[1].Conn != 0 {
		t.Fatalf("上游应先 WS 再 HTTP：%d 条，Conn %d/%d", len(rs), connOf(rs, 0), connOf(rs, 1))
	}

	// 冷却内同会话直接 HTTP，没有 WS 握手。
	clk.Add(time.Minute)
	res2 := e.post(context.Background(), round1Body())
	content2, _ := assemble(t, sseEvents(t, res2.Body))
	if res2.StatusCode != http.StatusOK || len(content2) != 1 || content2[0]["text"] != "再来" {
		t.Fatalf("冷却内回复：%d %v", res2.StatusCode, content2)
	}
	rs = e.responses()
	if len(rs) != 3 || rs[2].Conn != 0 {
		t.Fatalf("冷却内同会话要直接 HTTP：%d 条，Conn %d", len(rs), connOf(rs, 2))
	}

	// 别的会话不受影响，仍走 WS。
	resOther := e.postSession(context.Background(), "sess-e2e-other", round1Body())
	contentOther, _ := assemble(t, sseEvents(t, resOther.Body))
	if resOther.StatusCode != http.StatusOK || len(contentOther) != 1 || contentOther[0]["text"] != "别会话" {
		t.Fatalf("别的会话回复：%d %v", resOther.StatusCode, contentOther)
	}
	rs = e.responses()
	if len(rs) != 4 || rs[3].Conn == 0 {
		t.Fatalf("别的会话要 WS：%d 条，Conn %d", len(rs), connOf(rs, 3))
	}

	// 到 5 分钟 deadline：同会话恢复 WS。
	clk.Add(4 * time.Minute)
	res3 := e.post(context.Background(), round1Body())
	content3, _ := assemble(t, sseEvents(t, res3.Body))
	if res3.StatusCode != http.StatusOK || len(content3) != 1 || content3[0]["text"] != "恢复" {
		t.Fatalf("恢复回复：%d %v", res3.StatusCode, content3)
	}
	rs = e.responses()
	if len(rs) != 5 || rs[4].Conn == 0 || rs[4].Conn == rs[0].Conn {
		t.Fatalf("deadline 后要新开 WS：%d 条，Conn %d", len(rs), connOf(rs, 4))
	}
}

// TestWSHandshake426E2E：握手 426 → 同号 HTTP 重试成功；超过 5 分钟同会话仍直接 HTTP；别的会话仍走 WS。
func TestWSHandshake426E2E(t *testing.T) {
	clk := newTestClock()
	e := newEnv(t, []string{"cx01"}, conf{now: clk.Now})
	e.fc.Push(fakecodex.Reply{Status: http.StatusUpgradeRequired, Body: `{"error":{"message":"upgrade required"}}`},
		fakecodex.Text("resp_1", "好"), fakecodex.Text("resp_2", "还是 HTTP"), fakecodex.Text("resp_o", "别会话"))

	res := e.post(context.Background(), round1Body())
	content, _ := assemble(t, sseEvents(t, res.Body))
	if res.StatusCode != http.StatusOK || len(content) != 1 || content[0]["text"] != "好" {
		t.Fatalf("426 回退后回复：%d %v", res.StatusCode, content)
	}
	rs := e.responses()
	if len(rs) != 2 || len(rs[0].Body) != 0 || !strings.EqualFold(rs[0].Header.Get("Upgrade"), "websocket") || rs[1].Conn != 0 {
		t.Fatalf("上游应先握手 426 再 HTTP：%d 条", len(rs))
	}

	clk.Add(10 * time.Minute) // 超过 5 分钟：ws_disabled 仍有效
	res2 := e.post(context.Background(), round1Body())
	content2, _ := assemble(t, sseEvents(t, res2.Body))
	if res2.StatusCode != http.StatusOK || len(content2) != 1 || content2[0]["text"] != "还是 HTTP" {
		t.Fatalf("禁用后回复：%d %v", res2.StatusCode, content2)
	}
	rs = e.responses()
	if len(rs) != 3 || rs[2].Conn != 0 || rs[2].Header.Get("Upgrade") != "" {
		t.Fatalf("超过 5 分钟同会话也要 HTTP：%d 条", len(rs))
	}

	resOther := e.postSession(context.Background(), "sess-e2e-other", round1Body())
	contentOther, _ := assemble(t, sseEvents(t, resOther.Body))
	if resOther.StatusCode != http.StatusOK || len(contentOther) != 1 || contentOther[0]["text"] != "别会话" {
		t.Fatalf("别的会话：%d %v", resOther.StatusCode, contentOther)
	}
	rs = e.responses()
	if len(rs) != 4 || rs[3].Conn == 0 {
		t.Fatalf("别的会话应仍走 WS：%d 条，Conn %d", len(rs), connOf(rs, 3))
	}
}

// TestTUIWSFallbackE2E：交互式 TUI 第 1 轮成功建立 wsState + held 连接；第 2 轮复用连接时 WS Close 1009 →
// 同号 HTTP 回退成功（清旧 wsState、关 held）；冷却内下一轮 HTTP；到 deadline 后新开 WS、重新预热、发完整历史。
func TestTUIWSFallbackE2E(t *testing.T) {
	clk := newTestClock()
	e := newEnv(t, []string{"cx01"}, conf{now: clk.Now})
	e.fc.Push(fakecodex.Text("resp_1", "好。"),
		fakecodex.Reply{Status: http.StatusOK, Events: []fakecodex.Event{}, CloseCode: 1009},
		fakecodex.Text("resp_h", "391"),
		fakecodex.Text("resp_c", "冷却中"),
		fakecodex.Text("resp_3", "恢复"))

	r1 := e.post(context.Background(), tuiBody("cli", userMsg(t, "记住 391")))
	c1, _ := assemble(t, sseEvents(t, r1.Body))
	if r1.StatusCode != http.StatusOK || len(c1) != 1 || c1[0]["text"] != "好。" {
		t.Fatalf("TUI 第 1 轮：%d %v", r1.StatusCode, c1)
	}
	rs := e.responses()
	if len(rs) != 1 || rs[0].Conn == 0 {
		t.Fatalf("TUI 第 1 轮 WS：%d 条，Conn %d", len(rs), connOf(rs, 0))
	}

	body2 := tuiBody("cli", userMsg(t, "记住 391"), `{"role":"assistant","content":`+mustJSON(t, c1)+`}`, userMsg(t, "数字是几？"))
	r2 := e.post(context.Background(), body2)
	c2, _ := assemble(t, sseEvents(t, r2.Body))
	if r2.StatusCode != http.StatusOK || len(c2) != 1 || c2[0]["text"] != "391" {
		t.Fatalf("TUI 第 2 轮回退：%d %v", r2.StatusCode, c2)
	}
	rs = e.responses()
	if len(rs) != 3 || rs[1].Conn != rs[0].Conn || rs[2].Conn != 0 {
		t.Fatalf("TUI 第 2 轮应复用 WS 后 HTTP 回退：%d 条，Conn %d/%d/%d", len(rs), connOf(rs, 0), connOf(rs, 1), connOf(rs, 2))
	}
	var f2 struct {
		Prev  string            `json:"previous_response_id"`
		Input []json.RawMessage `json:"input"`
	}
	if err := json.Unmarshal(rs[2].Body, &f2); err != nil {
		t.Fatal(err)
	}
	if len(f2.Input) != 4 { // 完整历史
		t.Fatalf("TUI HTTP 回退要完整历史：%d 项", len(f2.Input))
	}

	clk.Add(time.Minute)
	body3 := tuiBody("cli", userMsg(t, "记住 391"), `{"role":"assistant","content":`+mustJSON(t, c2)+`}`, userMsg(t, "再来"))
	r3 := e.post(context.Background(), body3)
	c3, _ := assemble(t, sseEvents(t, r3.Body))
	if r3.StatusCode != http.StatusOK || len(c3) != 1 || c3[0]["text"] != "冷却中" {
		t.Fatalf("TUI 冷却内：%d %v", r3.StatusCode, c3)
	}
	rs = e.responses()
	if len(rs) != 4 || rs[3].Conn != 0 {
		t.Fatalf("TUI 冷却内要 HTTP：%d 条，Conn %d", len(rs), connOf(rs, 3))
	}

	clk.Add(4 * time.Minute)
	body4 := tuiBody("cli", userMsg(t, "记住 391"), `{"role":"assistant","content":`+mustJSON(t, c2)+`}`, userMsg(t, "再说一遍"))
	r4 := e.post(context.Background(), body4)
	c4, _ := assemble(t, sseEvents(t, r4.Body))
	if r4.StatusCode != http.StatusOK || len(c4) != 1 || c4[0]["text"] != "恢复" {
		t.Fatalf("TUI 恢复：%d %v", r4.StatusCode, c4)
	}
	rs = e.responses()
	if len(rs) != 5 || rs[4].Conn == 0 || rs[4].Conn == rs[0].Conn {
		t.Fatalf("TUI deadline 后要新开 WS：%d 条，Conn %d", len(rs), connOf(rs, 4))
	}
	if err := json.Unmarshal(rs[4].Body, &f2); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(f2.Prev, "resp_prewarm_") || len(f2.Input) != 4 {
		t.Fatalf("TUI 恢复要预热后发完整历史：prev=%q，%d 项", f2.Prev, len(f2.Input))
	}
}

// TestWSHandshake426MaxAttemptsOne：MaxAttempts=1 时握手 426 不留零 Failure（按真实 426 回错），禁用状态仍记下，
// 并且下一次同会话直接走 HTTP。
func TestWSHandshake426MaxAttemptsOne(t *testing.T) {
	clk := newTestClock()
	e := newEnv(t, []string{"cx01"}, conf{now: clk.Now,
		limits: "limits: {first_byte_timeout: 5s, idle_timeout: 5s, max_retry_wait: 1s, max_attempts: 1}\n"})
	e.fc.Push(fakecodex.Reply{Status: http.StatusUpgradeRequired, Body: `{"error":{"message":"upgrade required"}}`},
		fakecodex.Text("resp_2", "第二次 HTTP"))
	r1 := e.post(context.Background(), round1Body())
	b1 := string(readAll(t, r1.Body))
	if len(b1) == 0 || r1.StatusCode == http.StatusInternalServerError {
		t.Fatalf("MaxAttempts=1 握手 426 回错：%d %q", r1.StatusCode, b1)
	}
	if r1.StatusCode != http.StatusUpgradeRequired {
		t.Fatalf("握手 426 状态码：%d %q", r1.StatusCode, b1)
	}
	if rs := e.responses(); len(rs) != 1 || len(rs[0].Body) != 0 {
		t.Fatalf("MaxAttempts=1 只发一次握手：%d", len(e.responses()))
	}
	r2 := e.post(context.Background(), round1Body())
	c2, _ := assemble(t, sseEvents(t, r2.Body))
	if r2.StatusCode != http.StatusOK || len(c2) != 1 || c2[0]["text"] != "第二次 HTTP" {
		t.Fatalf("记下禁用后下一请求：%d %v", r2.StatusCode, c2)
	}
	rs := e.responses()
	if len(rs) != 2 || rs[1].Conn != 0 || rs[1].Header.Get("Upgrade") != "" {
		t.Fatalf("下一请求要直接 HTTP：%d 条", len(rs))
	}
}

// TestWS426SessionTTLRefreshE2E：426 禁用后 HTTP 回退成功会刷新会话 TTL（At）；空闲超过最初 1 小时但距最近成功不足 1 小时，ws_disabled 仍有效。
func TestWS426SessionTTLRefreshE2E(t *testing.T) {
	clk := newTestClock()
	e := newEnv(t, []string{"cx01"}, conf{now: clk.Now})
	// 把令牌过期时间放远，测试时钟推进超过 1 小时不会触发刷新令牌。
	cred := e.cred("cx01")
	cred.ExpiresAt = clk.Now().Add(4 * time.Hour)
	if err := e.gw.Store.SaveTokens(context.Background(), "cx01", "oauth", cred); err != nil {
		t.Fatal(err)
	}
	e.fc.Push(fakecodex.Reply{Status: http.StatusUpgradeRequired, Body: `{"error":{"message":"upgrade required"}}`},
		fakecodex.Text("resp_1", "第一次"), fakecodex.Text("resp_2", "50 分钟后"), fakecodex.Text("resp_3", "70 分钟后"))
	r1 := e.post(context.Background(), round1Body())
	c1, _ := assemble(t, sseEvents(t, r1.Body))
	if r1.StatusCode != http.StatusOK || len(c1) != 1 || c1[0]["text"] != "第一次" {
		t.Fatalf("第 1 次：%d %v", r1.StatusCode, c1)
	}
	clk.Add(50 * time.Minute)
	r2 := e.post(context.Background(), round1Body())
	c2, _ := assemble(t, sseEvents(t, r2.Body))
	if r2.StatusCode != http.StatusOK || len(c2) != 1 || c2[0]["text"] != "50 分钟后" {
		t.Fatalf("第 2 次：%d %v", r2.StatusCode, c2)
	}
	rs := e.responses()
	if len(rs) != 3 || rs[2].Conn != 0 {
		t.Fatalf("第 2 次应直接 HTTP：%d 条，Conn %d", len(rs), connOf(rs, 2))
	}
	clk.Add(20 * time.Minute) // 距第 1 次 70 分钟 > 1 小时，距第 2 次 20 分钟
	r3 := e.post(context.Background(), round1Body())
	c3, _ := assemble(t, sseEvents(t, r3.Body))
	if r3.StatusCode != http.StatusOK || len(c3) != 1 || c3[0]["text"] != "70 分钟后" {
		t.Fatalf("第 3 次：%d %v", r3.StatusCode, c3)
	}
	rs = e.responses()
	if len(rs) != 4 || rs[3].Conn != 0 || rs[3].Header.Get("Upgrade") != "" {
		t.Fatalf("TTL 刷新后仍应直接 HTTP（不应恢复 WS）：%d 条，Conn %d", len(rs), connOf(rs, 3))
	}
}

func connOf(rs []fakecodex.Recorded, i int) int {
	if i >= len(rs) {
		return -1
	}
	return rs[i].Conn
}

// TestWSHandshake426HTTPFailureKeepsDisabled：握手 426 后 HTTP 回退也失败（非 2xx），仍保留 ws_disabled；
// 同会话下一次请求直接 HTTP，不再握手。
func TestWSHandshake426HTTPFailureKeepsDisabled(t *testing.T) {
	clk := newTestClock()
	e := newEnv(t, []string{"cx01"}, conf{now: clk.Now})
	e.fc.Push(fakecodex.Reply{Status: http.StatusUpgradeRequired, Body: `{"error":{"message":"upgrade required"}}`},
		fakecodex.Reply{Status: http.StatusInternalServerError, Body: `{"error":{"message":"upstream broke"}}`},
		fakecodex.Text("resp_2", "直接 HTTP"))
	r1 := e.post(context.Background(), round1Body())
	_ = readAll(t, r1.Body)
	if r1.StatusCode == http.StatusOK {
		t.Fatalf("两次失败不该成功：%d", r1.StatusCode)
	}
	rs := e.responses()
	if len(rs) != 2 || len(rs[0].Body) != 0 || rs[1].Conn != 0 {
		t.Fatalf("应先握手 426 再 HTTP 失败：%d 条", len(rs))
	}
	r2 := e.post(context.Background(), round1Body())
	c2, _ := assemble(t, sseEvents(t, r2.Body))
	if r2.StatusCode != http.StatusOK || len(c2) != 1 || c2[0]["text"] != "直接 HTTP" {
		t.Fatalf("保留禁用后下一请求：%d %v", r2.StatusCode, c2)
	}
	rs = e.responses()
	if len(rs) != 3 || rs[2].Conn != 0 || rs[2].Header.Get("Upgrade") != "" {
		t.Fatalf("下一请求要直接 HTTP：%d 条", len(rs))
	}
}
