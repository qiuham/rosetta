package antigravity_test

import (
	"encoding/json"
	"strings"
	"testing"

	"rosetta/core/coretest"
	"rosetta/sdk/convert"
	"rosetta/sdk/format/claude"
	"rosetta/sdk/format/responses"
	"rosetta/sdk/llm/ir"
	"rosetta/testsupport/fakeag"
)

// 签名往返（以前 codec/antigravity 的 TestSignatureRoundTrip、TestResponsesSignatureRoundTrip，改成经真核心跑）：
// antigravity 流 → 客户端回复（rs1.antigravity.…）→ 客户端带回 → 生成 antigravity 请求，思考、工具调用上的签名原样回到上游；
// 回答文字上的签名在回复里就丢掉了。换了节点（账号）时：思考块丢掉，工具调用换 DummySignature。

var sigReply = fakeag.Stream(
	fakeag.Chunk(`{"text":"要读文件","thought":true,"thoughtSignature":"TH1"}`, "", ""),
	fakeag.Chunk(`{"text":"我读一下","thoughtSignature":"TX1"}`, "", ""),
	fakeag.Chunk(`{"functionCall":{"id":"call_1","name":"Read","args":{"file_path":"/a"}},"thoughtSignature":"FC1"}`, "STOP", ""),
)

const readTool = `"tools":[{"name":"Read","input_schema":{"type":"object","properties":{"file_path":{"type":"string"}}}}]`

// once 跑一个样例，返回结果。
func once(t *testing.T, entry string, c coretest.AttemptCase, opts func(string) any) *coretest.AttemptResult {
	t.Helper()
	var got *coretest.AttemptResult
	inner := c.Check
	c.Check = func(t *testing.T, r *coretest.AttemptResult) {
		got = r
		if inner != nil {
			inner(t, r)
		}
	}
	c.EntryPath = entry
	entries := map[string]convert.Client[ir.Request, ir.Event]{"POST /v1/messages": claude.Client{}, "POST /v1/responses": responses.Client{}}
	coretest.Attempt(t, entries, convert.Upstream[ir.Request, ir.Event](withProject{}), opts, []coretest.AttemptCase{c})
	if got == nil {
		t.FailNow()
	}
	return got
}

func TestClaudeSignatureRoundTrip(t *testing.T) {
	first := `{"model":"gemini-x","max_tokens":1000,` + readTool + `,"messages":[{"role":"user","content":"读 a"}]}`
	r1 := once(t, "POST /v1/messages", coretest.AttemptCase{Name: "第一轮", Body: []byte(first), Replies: []coretest.Reply{sse(sigReply)}}, nil)
	var msg struct{ Content json.RawMessage }
	if err := json.Unmarshal(r1.Body, &msg); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(msg.Content), `"signature":"rs1.antigravity.`); n != 2 {
		t.Fatalf("回给客户端的内容要有 2 个 rs1 签名（思考、工具调用后；回答文字上的签名丢掉），有 %d 个", n)
	}
	second := `{"model":"gemini-x","max_tokens":1000,` + readTool + `,"messages":[{"role":"user","content":"读 a"},
		{"role":"assistant","content":` + string(msg.Content) + `},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_1","content":"内容"}]}]}`
	same := []string{
		`{"role":"model","parts":[{"text":"要读文件","thought":true,"thoughtSignature":"TH1"},{"text":"我读一下"},` +
			`{"functionCall":{"id":"call_1","name":"Read","args":{"file_path":"/a"}},"thoughtSignature":"FC1"}]}`,
		`{"role":"model","parts":[{"functionResponse":{"id":"call_1","name":"Read","response":{"output":"内容"}}}]}`,
	}
	r2 := once(t, "POST /v1/messages", coretest.AttemptCase{Name: "第二轮同一个节点", Body: []byte(second), Replies: []coretest.Reply{sse(fakeag.Text("好"))}}, nil)
	for _, w := range same {
		if !strings.Contains(compact(r2.Upstream[0].Body), w) {
			t.Errorf("同一个节点：请求里没有\n%s", w)
		}
	}
	// 换节点：第一个节点回 429（选项里 RATE_LIMIT_EXCEEDED 换节点），第二个节点的账号标记不同。
	o := agOpts(t, `errors: [{status: 429, code: RATE_LIMIT_EXCEEDED, signal: retry_other}]`)
	r3 := once(t, "POST /v1/messages", coretest.AttemptCase{Name: "第二轮换节点", Body: []byte(second), Nodes: 2,
		Replies: []coretest.Reply{sse(fakeag.GoogleError(429, "RESOURCE_EXHAUSTED", "x", `[{"reason":"RATE_LIMIT_EXCEEDED"}]`)), sse(fakeag.Text("好"))}},
		func(string) any { return o })
	if len(r3.Upstream) != 2 {
		t.Fatalf("要换节点：%d 个请求", len(r3.Upstream))
	}
	want := `{"role":"model","parts":[{"text":"我读一下"},` +
		`{"functionCall":{"id":"call_1","name":"Read","args":{"file_path":"/a"}},"thoughtSignature":"skip_thought_signature_validator"}]}`
	// 第一轮在 n1 上跑：发给 n1 的签名照带；发给 n2 的签名对不上，思考块丢掉、工具调用换 DummySignature。
	for i, u := range r3.Upstream {
		w := want
		if u.Node == "n1" {
			w = same[0]
		}
		if !strings.Contains(compact(u.Body), w) {
			t.Errorf("第 %d 次尝试（节点 %s）：请求里没有\n%s", i+1, u.Node, w)
		}
	}
}

func TestResponsesSignatureRoundTrip(t *testing.T) {
	first := `{"model":"gemini-x","input":"读 a","tools":[{"type":"function","name":"Read","parameters":{"type":"object","properties":{"file_path":{"type":"string"}}}}]}`
	r1 := once(t, "POST /v1/responses", coretest.AttemptCase{Name: "第一轮", Body: []byte(first), Replies: []coretest.Reply{sse(sigReply)}}, nil)
	var resp struct{ Output []json.RawMessage }
	if err := json.Unmarshal(r1.Body, &resp); err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(r1.Body), `"encrypted_content":"rs1.antigravity.`) != 2 || len(resp.Output) != 4 {
		t.Fatalf("回复要有 4 项、2 个 rs1 签名（思考、工具调用后）：%d 项", len(resp.Output))
	}
	items := make([]string, len(resp.Output))
	for i, o := range resp.Output {
		items[i] = string(o)
	}
	second := `{"model":"gemini-x","tools":[{"type":"function","name":"Read","parameters":{"type":"object"}}],"input":[{"role":"user","content":"读 a"},` +
		strings.Join(items, ",") + `,{"type":"function_call_output","call_id":"call_1","output":"内容"}]}`
	r2 := once(t, "POST /v1/responses", coretest.AttemptCase{Name: "第二轮", Body: []byte(second), Replies: []coretest.Reply{sse(fakeag.Text("好"))}}, nil)
	want := `{"role":"model","parts":[{"text":"要读文件","thought":true,"thoughtSignature":"TH1"},{"text":"我读一下"},` +
		`{"functionCall":{"id":"call_1","name":"Read","args":{"file_path":"/a"}},"thoughtSignature":"FC1"}]}`
	if !strings.Contains(compact(r2.Upstream[0].Body), want) {
		t.Fatalf("请求里没有\n%s", want)
	}
}
