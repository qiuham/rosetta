package compare1a

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"rosetta/conv/codex"
	"rosetta/core"
	"rosetta/core/coretest"
	"rosetta/sdk/format/claude"
	"rosetta/sdk/format/responses"
	"rosetta/sdk/llm/ir"
	"rosetta/testsupport/fakecodex"
)

// 一次尝试的合同（设计稿 5.2、8.4 coretest.Attempt）对 Codex 转换器全跑一遍。
// 签名分片是 Antigravity 的事（签名按块切开再拼），Codex 的签名一整个带回，这里测签名带回和 strip_thinking。

func sseOf(r fakecodex.Reply) coretest.Reply {
	if r.Status != http.StatusOK {
		return coretest.Reply{Status: r.Status, Header: r.Header, Body: []byte(r.Body)}
	}
	var b bytes.Buffer
	for _, e := range r.Events {
		b.WriteString("event: " + e.Name + "\ndata: " + e.Data + "\n\n")
	}
	h := http.Header{"Content-Type": {"text/event-stream"}}
	for k, v := range r.Header {
		h[k] = v
	}
	return coretest.Reply{Status: 200, Header: h, Body: b.Bytes()}
}

var (
	long1 = "mcp__" + strings.Repeat("server", 8) + "__" + strings.Repeat("tool", 12) + "_one"
	long2 = "mcp__" + strings.Repeat("server", 8) + "__" + strings.Repeat("tool", 12) + "_two"
)

// toolsBody 是带两个长工具名（缩短后前缀相同、要靠后缀分开）的 Claude 请求。
func toolsBody(stream bool) []byte {
	tool := func(n string) string {
		return `{"name":"` + n + `","description":"d","input_schema":{"type":"object","properties":{"a":{"type":"string"}}}}`
	}
	s := "false"
	if stream {
		s = "true"
	}
	return []byte(`{"model":"gpt-6.1-sol","max_tokens":100,"stream":` + s + `,"tools":[` + tool(long1) + `,` + tool(long2) +
		`],"messages":[{"role":"user","content":"用第二个工具"}]}`)
}

// toolNames 是 Codex 请求里的工具名：照官方组装，工具在 input 第一项 additional_tools 的 functions 命名空间里。
func toolNames(body []byte) []string {
	var b struct {
		Input []struct {
			Type  string `json:"type"`
			Tools []struct {
				Tools []struct {
					Name string `json:"name"`
				} `json:"tools"`
			} `json:"tools"`
		} `json:"input"`
	}
	_ = json.Unmarshal(body, &b)
	var out []string
	if len(b.Input) > 0 && b.Input[0].Type == "additional_tools" {
		for _, ns := range b.Input[0].Tools {
			for _, t := range ns.Tools {
				out = append(out, t.Name)
			}
		}
	}
	return out
}

// callSecondTool 按上游收到的请求里第二个工具的短名回一个工具调用。
func callSecondTool(r coretest.Recorded) coretest.Reply {
	name := ""
	if n := toolNames(r.Body); len(n) == 2 {
		name = n[1]
	}
	return sseOf(fakecodex.ToolCall("resp_t", "call_1", name, `{"a":"x"}`))
}

func claudeBody(stream bool) []byte {
	s := "false"
	if stream {
		s = "true"
	}
	return []byte(`{"model":"gpt-6.1-sol","max_tokens":100,"stream":` + s + `,"messages":[{"role":"user","content":"你好"}]}`)
}

func respBody(stream bool) []byte {
	s := "false"
	if stream {
		s = "true"
	}
	return []byte(`{"model":"gpt-6.1-sol","stream":` + s + `,"input":"你好"}`)
}

func want200(ctype string) func(t *testing.T, r *coretest.AttemptResult) {
	return func(t *testing.T, r *coretest.AttemptResult) {
		if r.Status != 200 || !strings.HasPrefix(r.Header.Get("Content-Type"), ctype) {
			t.Fatalf("回 %d %s，要 200 %s：%s", r.Status, r.Header.Get("Content-Type"), ctype, r.Body)
		}
		for _, u := range r.Upstream {
			if !bytes.Contains(u.Body, []byte(`"stream":true`)) {
				t.Errorf("发给 Codex 的请求要 stream=true（上游只收流式）")
			}
		}
	}
}

func TestAttemptContract(t *testing.T) {
	entries := map[string]core.Client[ir.Request, ir.Event]{"POST /v1/messages": claude.Client{}, "POST /v1/responses": responses.Client{}}
	opts := func(string) any { o := options(); return &o }
	ok := sseOf(fakecodex.Text("resp_1", "你好呀"))
	cases := []coretest.AttemptCase{
		{Name: "四种流式组合/客户端流式-上游流式", EntryPath: "POST /v1/messages", Body: claudeBody(true), Replies: []coretest.Reply{ok}, Check: want200("text/event-stream")},
		{Name: "四种流式组合/客户端非流式-上游流式", EntryPath: "POST /v1/messages", Body: claudeBody(false), Replies: []coretest.Reply{ok}, Check: want200("application/json")},
		{Name: "四种流式组合/Responses 直通流式", EntryPath: "POST /v1/responses", Body: respBody(true), Replies: []coretest.Reply{ok}, Check: want200("text/event-stream")},
		{Name: "四种流式组合/Responses 非流式（Codex 只收流式，走转换）", EntryPath: "POST /v1/responses", Body: respBody(false), Replies: []coretest.Reply{ok}, Check: want200("application/json")},
		{Name: "工具短名冲突", EntryPath: "POST /v1/messages", Body: toolsBody(true), Replies: []coretest.Reply{{From: callSecondTool}},
			Check: func(t *testing.T, r *coretest.AttemptResult) {
				names := toolNames(r.Upstream[0].Body)
				if len(names) != 2 || names[0] == names[1] || len(names[1]) > 64 {
					t.Fatalf("短名不对：%+v", names)
				}
				if !bytes.Contains(r.Body, []byte(`"name":"`+long2+`"`)) {
					t.Errorf("回复里的工具名没还原成原名")
				}
			}},
		{Name: "换节点重建状态", EntryPath: "POST /v1/messages", Body: toolsBody(true), Nodes: 2,
			Replies: []coretest.Reply{sseOf(fakecodex.UsageLimit(429, time.Now().Add(time.Hour), 0)), {From: callSecondTool}},
			Check: func(t *testing.T, r *coretest.AttemptResult) {
				if len(r.Upstream) != 2 || r.Upstream[0].Node == r.Upstream[1].Node {
					t.Fatalf("要换节点：%d 个请求", len(r.Upstream))
				}
				if !bytes.Contains(r.Body, []byte(`"name":"`+long2+`"`)) {
					t.Errorf("换节点以后回复里的工具名没还原")
				}
			}},
		{Name: "落空重试（同节点再试）", EntryPath: "POST /v1/messages", Body: claudeBody(true), Nodes: 2,
			Replies: []coretest.Reply{sseOf(fakecodex.RateLimited("0")), ok},
			Check: func(t *testing.T, r *coretest.AttemptResult) {
				if len(r.Upstream) != 2 || r.Upstream[0].Node != r.Upstream[1].Node || r.Status != 200 {
					t.Fatalf("要同节点再试一次后成功：%d 个请求，状态码 %d", len(r.Upstream), r.Status)
				}
			}},
		{Name: "回复头只交一次（非 2xx）", EntryPath: "POST /v1/messages", Body: claudeBody(true), Replies: []coretest.Reply{sseOf(fakecodex.ServerError())},
			Check: func(t *testing.T, r *coretest.AttemptResult) {
				if r.Status != 500 {
					t.Fatalf("回 %d，要 500", r.Status)
				}
			}},
		{Name: "签名带回", EntryPath: "POST /v1/messages", Body: claudeBody(true), Replies: []coretest.Reply{sseOf(fakecodex.Reasoning("resp_r", "想", "gAAAenc", "答"))},
			Check: func(t *testing.T, r *coretest.AttemptResult) {
				if !bytes.Contains(r.Body, []byte(`"signature_delta","signature":"rs1.`)) {
					t.Errorf("回复里没有 rs1 签名")
				}
			}},
		{Name: "strip_thinking 重试标记", EntryPath: "POST /v1/messages",
			Body: []byte(`{"model":"gpt-6.1-sol","max_tokens":100,"stream":true,"messages":[{"role":"user","content":"一"},` +
				`{"role":"assistant","content":[{"type":"thinking","thinking":"想","signature":"x"},{"type":"text","text":"答"}]},{"role":"user","content":"二"}]}`),
			Replies: []coretest.Reply{sseOf(fakecodex.InvalidEncryptedContent()), ok},
			Check: func(t *testing.T, r *coretest.AttemptResult) {
				if len(r.Upstream) != 2 || r.Status != 200 {
					t.Fatalf("要再试一次后成功：%d 个请求，状态码 %d", len(r.Upstream), r.Status)
				}
			}},
	}
	coretest.Attempt(t, entries, core.Upstream[ir.Request, ir.Event](codex.Converter{}), opts, cases)
}
