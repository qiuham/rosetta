package app_test

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"rosetta/sdk/sse"
	"rosetta/testsupport/fakecodex"
)

// 端到端：网关（新核心 + Codex 转换器）→ 假 Codex 服务。
// 选项只写 model_map；换号、冷却靠 Codex 转换器默认的错误表。

const readTool = `{"name":"Read","description":"读文件","input_schema":{"type":"object","properties":{"file_path":{"type":"string"}},"required":["file_path"]}}`

func round1Body() string {
	return `{"model":"claude-sonnet-4-5","max_tokens":2000,"stream":true,
		"system":[{"type":"text","text":"你是写代码的助手。"}],
		"tools":[` + readTool + `],
		"messages":[{"role":"user","content":"读一下 main.go"}]}`
}

// uuidRe 是会话号的形状（照官方，UUID）。
var uuidRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// 两轮工具调用：第 1 轮回思考 + 工具调用；第 2 轮带回 rs1 签名和工具结果，上游收到原样的推理项。
func TestToolCallRoundTrip(t *testing.T) {
	e := newEnv(t, []string{"cx01"}, conf{})
	first := fakecodex.Stream("resp_1",
		fakecodex.ReasoningItem("rs_1", "先读文件", "gAAA-enc-1"),
		fakecodex.CallItem("fc_1", "call_1", "Read", `{"file_path":"main.go"}`))
	e.fc.Push(first)

	res := e.post(context.Background(), round1Body())
	if res.StatusCode != http.StatusOK || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("第 1 轮：%d %s", res.StatusCode, res.Header.Get("Content-Type"))
	}
	content, stop := assemble(t, sseEvents(t, res.Body))
	checkRound1(t, content, stop)
	req1 := e.responses()[0]
	checkUpstream1(t, req1)

	e.fc.Push(fakecodex.Text("resp_2", "main.go 是程序入口。"))
	body2 := `{"model":"claude-sonnet-4-5","max_tokens":2000,"stream":true,
		"system":[{"type":"text","text":"你是写代码的助手。"}],"tools":[` + readTool + `],
		"messages":[{"role":"user","content":"读一下 main.go"},
		{"role":"assistant","content":` + mustJSON(t, content) + `},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_1","content":"package main"}]}]}`
	res2 := e.post(context.Background(), body2)
	content2, stop2 := assemble(t, sseEvents(t, res2.Body))
	if len(content2) != 1 || content2[0]["text"] != "main.go 是程序入口。" || stop2 != "end_turn" {
		t.Fatalf("第 2 轮回复：%v %s", content2, stop2)
	}
	req2 := e.responses()[1]
	checkUpstream2(t, first, req1, req2)
}

func checkRound1(t *testing.T, content []block, stop string) {
	t.Helper()
	if len(content) != 2 || stop != "tool_use" {
		t.Fatalf("第 1 轮应该是思考 + 工具调用：%v %s", content, stop)
	}
	th, tu := content[0], content[1]
	sig, _ := th["signature"].(string)
	if th["type"] != "thinking" || th["thinking"] != "先读文件" || !strings.HasPrefix(sig, "rs1.responses.") {
		t.Fatalf("思考块：%v", th)
	}
	if tu["type"] != "tool_use" || tu["id"] != "call_1" || tu["name"] != "Read" ||
		string(tu["input"].(json.RawMessage)) != `{"file_path":"main.go"}` {
		t.Fatalf("工具调用块：%v", tu)
	}
}

func checkUpstream1(t *testing.T, r fakecodex.Recorded) {
	t.Helper()
	bearer(t, r, "test-access-cx01")
	m := upstreamBody(t, r)
	if m["model"] != "gpt-6.1-sol" || m["stream"] != true || m["store"] != false || officialSystem(m) != "你是写代码的助手。" {
		t.Fatalf("上游请求体：model=%v stream=%v store=%v 系统提示=%v", m["model"], m["stream"], m["store"], officialSystem(m))
	}
	key, _ := m["prompt_cache_key"].(string)
	if !uuidRe.MatchString(key) || r.Header.Get("Session-Id") != key || r.Header.Get("Thread-Id") != key {
		t.Fatalf("会话：prompt_cache_key=%q session-id=%q", key, r.Header.Get("Session-Id"))
	}
	if r.Header.Get("Chatgpt-Account-Id") != "acct-cx01" {
		t.Fatalf("Chatgpt-Account-Id：%q", r.Header.Get("Chatgpt-Account-Id"))
	}
}

// checkUpstream2：第 2 轮的 input 里，推理项和第 1 轮上游回的相同（照官方 Codex：带 rs_ 编号、content 写 null），
// 后面跟原样的工具调用和工具结果（照官方带 status、编号、元数据；这里不看编号和元数据）。
func checkUpstream2(t *testing.T, first fakecodex.Reply, req1, req2 fakecodex.Recorded) {
	t.Helper()
	m := upstreamBody(t, req2)
	items := officialItems(m)
	if len(items) != 4 {
		t.Fatalf("第 2 轮对话应该有 4 项：%s", mustJSON(t, items))
	}
	want := reasoningOut(t, first)
	got := m["input"].([]any)[3].(map[string]any)
	if got["type"] != "reasoning" || got["id"] != want["id"] || got["encrypted_content"] != want["encrypted_content"] ||
		!reflect.DeepEqual(got["summary"], want["summary"]) || got["content"] != nil {
		t.Fatalf("推理项：\n%s\n想要：\n%s", mustJSON(t, got), mustJSON(t, want))
	}
	call := map[string]any{"type": "function_call", "status": "completed", "call_id": "call_1", "name": "Read", "arguments": `{"file_path":"main.go"}`}
	out := map[string]any{"type": "function_call_output", "call_id": "call_1", "output": "package main"}
	if !reflect.DeepEqual(items[2], call) || !reflect.DeepEqual(items[3], out) {
		t.Fatalf("工具调用和结果：%s", mustJSON(t, items[2:]))
	}
	if m["prompt_cache_key"] != upstreamBody(t, req1)["prompt_cache_key"] {
		t.Fatal("同一个会话、同一个账号，两轮的 prompt_cache_key 应该相同")
	}
}

// reasoningOut 取第 1 轮上游回的推理项（output_item.done 里的 item）。
func reasoningOut(t *testing.T, rep fakecodex.Reply) map[string]any {
	t.Helper()
	for _, ev := range rep.Events {
		if ev.Name != "response.output_item.done" {
			continue
		}
		var d struct{ Item map[string]any }
		if err := json.Unmarshal([]byte(ev.Data), &d); err != nil {
			t.Fatal(err)
		}
		if d.Item["type"] == "reasoning" {
			return d.Item
		}
	}
	t.Fatal("第 1 轮没有推理项")
	return nil
}

// 非流式：上游仍是流，回客户端一条 JSON。选项 system_prompt.replace 换掉整个系统提示，上游收到换过的系统提示。
func TestNonStreamAndIRStage(t *testing.T) {
	e := newEnv(t, []string{"cx01"}, conf{options: "      system_prompt: {replace: 改过的系统提示}\n"})
	e.fc.Push(fakecodex.Reasoning("resp_1", "", "gAAA-enc-2", "你好。"))
	res := e.post(context.Background(), `{"model":"claude-haiku-4-5","max_tokens":100,"system":"原系统提示","messages":[{"role":"user","content":"打个招呼"}]}`)
	if res.StatusCode != http.StatusOK || res.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("回复：%d %s", res.StatusCode, res.Header.Get("Content-Type"))
	}
	var msg struct {
		Content    []map[string]any
		StopReason string `json:"stop_reason"`
	}
	if err := json.Unmarshal(readAll(t, res.Body), &msg); err != nil {
		t.Fatal(err)
	}
	if len(msg.Content) != 2 || msg.Content[0]["type"] != "thinking" || msg.Content[1]["text"] != "你好。" || msg.StopReason != "end_turn" {
		t.Fatalf("回复：%+v", msg)
	}
	if got := officialSystem(upstreamBody(t, e.responses()[0])); got != "改过的系统提示" {
		t.Fatalf("系统提示：%v", got)
	}
}

// 429 usage_limit_reached：冷却到 resets_at，换号，第二个账号成功。
func TestUsageLimitSwitchesAccount(t *testing.T) {
	e := newEnv(t, []string{"cx01", "cx02"}, conf{})
	resetsAt := time.Now().Add(5 * time.Hour).Truncate(time.Second)
	e.fc.Push(fakecodex.UsageLimit(http.StatusTooManyRequests, resetsAt, 18000), fakecodex.Text("resp_1", "好的。"))
	res := e.post(context.Background(), round1Body())
	content, _ := assemble(t, sseEvents(t, res.Body))
	if res.StatusCode != http.StatusOK || len(content) != 1 || content[0]["text"] != "好的。" {
		t.Fatalf("回复：%d %v", res.StatusCode, content)
	}
	reqs := e.responses()
	if len(reqs) != 2 {
		t.Fatalf("上游应该收到 2 个请求，收到 %d 个", len(reqs))
	}
	bearer(t, reqs[0], "test-access-cx01")
	bearer(t, reqs[1], "test-access-cx02")
	cools := e.gw.Pool.Active()
	if len(cools) != 1 || cools[0].Account != "cx01" || !cools[0].Until.Equal(resetsAt) ||
		cools[0].Reason != "window_exhausted" || cools[0].Rule != "codex.429-usage-limit" {
		t.Fatalf("冷却：%+v，想要 cx01 到 %s", cools, resetsAt)
	}
	h := e.status()
	if !strings.Contains(h, `"account":"cx01"`) || !strings.Contains(h, resetsAt.In(time.FixedZone("", 8*3600)).Format(time.DateTime)) {
		t.Fatalf("/status：%s", h)
	}
}

func (e *env) status() string {
	req, _ := http.NewRequest(http.MethodGet, e.srv.URL+"/status", nil)
	req.Header.Set("X-Api-Key", testKey)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	return string(readAll(e.t, res.Body))
}

// 只有一个账号：429 以后没有别的账号，回真实的 429（状态码和上游的错误文字）。
func TestSingleAccountReturnsRealError(t *testing.T) {
	e := newEnv(t, []string{"cx01"}, conf{})
	e.fc.Push(fakecodex.UsageLimit(http.StatusTooManyRequests, time.Now().Add(time.Hour), 0))
	res := e.post(context.Background(), round1Body())
	var body struct {
		Type  string
		Error struct{ Type, Message string }
	}
	if err := json.Unmarshal(readAll(t, res.Body), &body); err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusTooManyRequests || body.Type != "error" || body.Error.Type != "rate_limit_error" ||
		body.Error.Message != "The usage limit has been reached" {
		t.Fatalf("回复：%d %+v", res.StatusCode, body)
	}
	if n := len(e.responses()); n != 1 {
		t.Fatalf("上游应该只收到 1 个请求，收到 %d 个", n)
	}
}

// 401：强制刷新令牌，用新令牌重试同一个账号；新令牌写进数据库。
func TestUnauthorizedRefreshesAndRetries(t *testing.T) {
	e := newEnv(t, []string{"cx01"}, conf{})
	e.fc.Push(fakecodex.Unauthorized(), fakecodex.Text("resp_1", "好的。"))
	e.fc.PushToken(fakecodex.Token("test-access-new", "test-refresh-new", "acct-cx01", time.Hour))
	res := e.post(context.Background(), round1Body())
	content, _ := assemble(t, sseEvents(t, res.Body))
	if res.StatusCode != http.StatusOK || len(content) != 1 {
		t.Fatalf("回复：%d %v", res.StatusCode, content)
	}
	reqs := e.responses()
	if len(reqs) != 2 || e.tokenRequests() != 1 {
		t.Fatalf("上游请求 %d 个、刷新 %d 次；想要 2 个、1 次", len(reqs), e.tokenRequests())
	}
	bearer(t, reqs[0], "test-access-cx01")
	bearer(t, reqs[1], "test-access-new")
	if c := e.cred("cx01"); c.AccessToken != "test-access-new" || c.RefreshToken != "test-refresh-new" {
		t.Fatal("数据库里的凭据没换成新令牌")
	}
}

// 刷新回 refresh_token_reused：凭据标成 relogin，回真实的 401；以后不再刷新。
func TestRefreshReusedStopsRefreshing(t *testing.T) {
	e := newEnv(t, []string{"cx01"}, conf{})
	e.fc.Push(fakecodex.Unauthorized())
	e.fc.PushToken(fakecodex.TokenReused())
	res := e.post(context.Background(), round1Body())
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("应该回真实的 401，回了 %d：%s", res.StatusCode, readAll(t, res.Body))
	}
	if c := e.cred("cx01"); c.State != "relogin" {
		t.Fatalf("凭据 state：%v", c.State)
	}
	cools := e.gw.Pool.Active()
	if len(cools) != 1 || cools[0].Reason != "auth" {
		t.Fatalf("冷却：%+v", cools)
	}
	res2 := e.post(context.Background(), round1Body())
	if res2.StatusCode != http.StatusTooManyRequests || e.tokenRequests() != 1 || len(e.responses()) != 1 {
		t.Fatalf("第 2 个请求：%d；刷新 %d 次、上游请求 %d 个，想要 429、1 次、1 个",
			res2.StatusCode, e.tokenRequests(), len(e.responses()))
	}
}

// 客户端断开：上游请求跟着取消。
func TestClientDisconnectCancelsUpstream(t *testing.T) {
	e := newEnv(t, []string{"cx01"}, conf{})
	full := fakecodex.Text("resp_1", "这段话很长，客户端读到一半就走了。")
	var part []fakecodex.Event
	for _, ev := range full.Events {
		part = append(part, ev)
		if ev.Name == "response.output_text.delta" {
			break
		}
	}
	e.fc.Push(fakecodex.Reply{Status: http.StatusOK, Events: part, Hang: true})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	res := e.post(ctx, round1Body())
	rd := sse.NewReader(res.Body)
	for {
		ev, err := rd.Next()
		if err != nil {
			t.Fatalf("没读到文字增量就断了：%v", err)
		}
		if ev.Name == "content_block_delta" {
			break
		}
	}
	cancel()
	deadline := time.Now().Add(3 * time.Second)
	for e.fc.Canceled() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("客户端断开 3 秒后，上游请求还没取消")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// 带网页搜索工具：回清楚的 400，不发上游。
func TestWebSearchRejected(t *testing.T) {
	e := newEnv(t, []string{"cx01"}, conf{})
	res := e.post(context.Background(), `{"model":"claude-sonnet-4-5","max_tokens":100,
		"tools":[{"type":"web_search_20250305","name":"web_search","max_uses":5}],
		"messages":[{"role":"user","content":"搜一下"}]}`)
	b := string(readAll(t, res.Body))
	if res.StatusCode != http.StatusBadRequest || !strings.Contains(b, "web_search") || len(e.responses()) != 0 {
		t.Fatalf("回复：%d %s", res.StatusCode, b)
	}
}

// 中间解说 + 最终回答（真上游给两者都标 phase）：只在中间解说后面补一个只有签名的思考块，
// 最终回答是最后一块（claude -p 把最后一块当结果）。第 2 轮带回：中间解说单独一条、带 phase；最终回答不带 phase。
func TestCommentaryAndFinalAnswer(t *testing.T) {
	e := newEnv(t, []string{"cx01"}, conf{})
	e.fc.Push(fakecodex.Stream("resp_1", fakecodex.CommentaryItem("msg_c", "我先看看"), fakecodex.MessageItem("msg_f", "看完了")))
	res := e.post(context.Background(), round1Body())
	content, _ := assemble(t, sseEvents(t, res.Body))
	if len(content) != 3 || content[0]["text"] != "我先看看" || content[1]["type"] != "thinking" || content[1]["thinking"] != "" ||
		content[2]["type"] != "text" || content[2]["text"] != "看完了" {
		t.Fatalf("回复应该是 中间解说、签名块、最终回答：%v", content)
	}

	e.fc.Push(fakecodex.Text("resp_2", "好的。"))
	body2 := `{"model":"claude-sonnet-4-5","max_tokens":2000,"stream":true,
		"messages":[{"role":"user","content":"读一下 main.go"},
		{"role":"assistant","content":` + mustJSON(t, content) + `},
		{"role":"user","content":"继续"}]}`
	res2 := e.post(context.Background(), body2)
	_ = readAll(t, res2.Body)
	input := officialItems(upstreamBody(t, e.responses()[1]))
	want := []any{
		map[string]any{"type": "message", "status": "completed", "role": "assistant", "phase": "commentary",
			"content": []any{map[string]any{"type": "output_text", "text": "我先看看", "annotations": []any{}, "logprobs": []any{}}}},
		// 最终回答：客户端带回时没有 phase，照官方写 final_answer（0.172.0 样本 two-turn/run-2）。
		map[string]any{"type": "message", "status": "completed", "role": "assistant", "phase": "final_answer",
			"content": []any{map[string]any{"type": "output_text", "text": "看完了", "annotations": []any{}, "logprobs": []any{}}}},
	}
	if len(input) != 4 || !reflect.DeepEqual(input[1:3], want) {
		t.Fatalf("第 2 轮 input：%s", mustJSON(t, input))
	}
}
