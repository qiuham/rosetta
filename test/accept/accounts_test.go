package accept_test

import (
	"encoding/json"
	"strings"
	"testing"

	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/testsupport/fakecodex"
)

// 审查第 2 步代码第 1 条：两个号交替时，思考块不带到别的号上。
// 请求不带会话标识（删掉 metadata），挑号不粘，两个号平滑加权轮转：cx01、cx02、cx01。

// reasoningEnc 返回上游请求 input 里全部推理项的 encrypted_content。
func reasoningEnc(t *testing.T, up map[string]any) []string {
	t.Helper()
	var out []string
	for _, x := range up["input"].([]any) {
		m := x.(map[string]any)
		if m["type"] == "reasoning" {
			out = append(out, m["encrypted_content"].(string))
		}
	}
	return out
}

func bearerOf(r fakecodex.Recorded) string {
	return strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
}

func TestAlternatingAccounts(t *testing.T) {
	e := newEnv(t, envOpt{accounts: []string{"cx01", "cx02"}})
	var body map[string]any
	if err := json.Unmarshal(synthBody(t, "claude-sonnet-4-5"), &body); err != nil {
		t.Fatal(err)
	}
	delete(body, "metadata")
	e.fc.Push(
		fakecodex.Stream("resp_1", fakecodex.ReasoningItem("rs_1", "想第 1 轮", "enc-1"), fakecodex.CallItem("fc_1", "call_1", "Read", `{"file_path":"main.go"}`)),
		fakecodex.Stream("resp_2", fakecodex.ReasoningItem("rs_2", "想第 2 轮", "enc-2"), fakecodex.MessageItem("msg_2", "读完了")),
		fakecodex.Text("resp_3", "好的"),
	)
	// 第 1 轮：cx01。
	m1 := stream(t, e.post(mustJSON(t, body)))
	body["messages"] = append(body["messages"].([]any),
		map[string]any{"role": "assistant", "content": m1.Content},
		map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "call_1", "content": "package main"}}})
	// 第 2 轮：轮到 cx02。第 1 轮 cx01 的思考块不发。
	m2 := stream(t, e.post(mustJSON(t, body)))
	body["messages"] = append(body["messages"].([]any),
		map[string]any{"role": "assistant", "content": m2.Content},
		map[string]any{"role": "user", "content": "再看看"})
	// 第 3 轮：又轮到 cx01。第 1 轮的思考块发（同一个号），第 2 轮 cx02 的不发。
	stream(t, e.post(mustJSON(t, body)))

	reqs := e.responses()
	if len(reqs) != 3 {
		t.Fatalf("上游应收到 3 个请求，收到 %d 个", len(reqs))
	}
	for i, want := range []string{"test-access-cx01", "test-access-cx02", "test-access-cx01"} {
		if got := bearerOf(reqs[i]); got != want {
			t.Fatalf("第 %d 轮用的令牌不对", i+1)
		}
	}
	if got := reasoningEnc(t, upBody(t, reqs[1])); len(got) != 0 {
		t.Fatalf("第 2 轮（cx02）不该带 cx01 的推理项：%v", got)
	}
	if got := reasoningEnc(t, upBody(t, reqs[2])); len(got) != 1 || got[0] != "enc-1" {
		t.Fatalf("第 3 轮（cx01）应只带第 1 轮的推理项：%v", got)
	}
	in2, _ := json.Marshal(upBody(t, reqs[1])["input"])
	if !strings.Contains(string(in2), `"function_call"`) || !strings.Contains(string(in2), `"function_call_output"`) {
		t.Fatalf("第 2 轮的工具调用和结果应照常发：%s", in2)
	}
}

// 签名里没有账号标记（例如旧版 rosetta 写的）而上游回 400 invalid_encrypted_content：
// Codex 错误表的默认值（400 invalid_encrypted_content → strip_thinking）删掉思考块，同一个号再试 1 次。
func TestEncryptedContentStripRetry(t *testing.T) {
	e := newEnv(t, envOpt{accounts: []string{"cx01"}})
	sig, err := ir.PackSig(llm.FormatResponses, ir.SigPack{Model: "gpt-6.1-sol",
		Ext: map[string]json.RawMessage{"encrypted_content": json.RawMessage(`"enc-old"`)}})
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(synthBody(t, "claude-sonnet-4-5"), &body); err != nil {
		t.Fatal(err)
	}
	body["messages"] = append(body["messages"].([]any),
		map[string]any{"role": "assistant", "content": []any{
			map[string]any{"type": "thinking", "thinking": "", "signature": sig},
			map[string]any{"type": "text", "text": "看过了"}}},
		map[string]any{"role": "user", "content": "接着说"})
	e.fc.Push(fakecodex.InvalidEncryptedContent(), fakecodex.Text("resp_1", "好"))
	m := stream(t, e.post(mustJSON(t, body)))
	if len(m.Content) != 1 || m.Content[0].Text != "好" {
		t.Fatalf("回复：%+v", m)
	}
	reqs := e.responses()
	if len(reqs) != 2 || bearerOf(reqs[1]) != "test-access-cx01" {
		t.Fatalf("应在同一个号上重试 1 次：%d 个请求", len(reqs))
	}
	if got := reasoningEnc(t, upBody(t, reqs[0])); len(got) != 1 {
		t.Fatalf("第 1 次应带推理项：%v", got)
	}
	if got := reasoningEnc(t, upBody(t, reqs[1])); len(got) != 0 {
		t.Fatalf("重试时应删掉推理项：%v", got)
	}
	if len(e.gw.Pool.Active()) != 0 {
		t.Fatal("不该冷却")
	}
}

// 临时限流：不冷却，按 Retry-After 等，同一个号再试 1 次。
func TestTransient429RetriesSame(t *testing.T) {
	e := newEnv(t, envOpt{accounts: []string{"cx01", "cx02"}})
	e.fc.Push(fakecodex.RateLimited("0"), fakecodex.Text("resp_1", "好"))
	stream(t, e.post(synthBody(t, "claude-sonnet-4-5")))
	reqs := e.responses()
	if len(reqs) != 2 || bearerOf(reqs[0]) != bearerOf(reqs[1]) {
		t.Fatalf("应在同一个号上重试：%d 个请求", len(reqs))
	}
	if len(e.gw.Pool.Active()) != 0 {
		t.Fatal("临时限流不该冷却")
	}
}
