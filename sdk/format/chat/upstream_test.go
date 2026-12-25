package chat

import (
	"fmt"
	"strings"
	"testing"

	"rosetta/sdk/llm/ir"
	"rosetta/sdk/opt"
	"rosetta/sdk/plugin"
	"rosetta/sdk/testkit"
)

// Upstream 的选项（v4-options）：路径、工具名上限改了，发出的请求跟着变；默认值和以前写死的一样。
func TestUpstreamOptions(t *testing.T) {
	long := strings.Repeat("t", 50)
	req := func() *ir.Request {
		r := &ir.Request{Model: "m", Tools: []ir.Tool{{Kind: ir.ToolFunction, Name: long, Schema: []byte(`{"type":"object"}`)}}}
		r.Messages = []ir.Message{{Role: ir.RoleUser, Blocks: []ir.Block{{Kind: ir.KindText, Text: ir.S("hi")}}}}
		return r
	}
	build := func(o *Options) *plugin.OutRequest {
		t.Helper()
		out, _, err := Upstream{}.Build(plugin.MidInput[ir.Request](&plugin.Req{}, req()), &plugin.Attempt{Opts: o})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	d, err := opt.Load(DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	out := build(d)
	if out.Path != "/chat/completions" || !strings.Contains(string(out.Body), `"name":"`+long+`"`) {
		t.Errorf("默认值：%s %s", out.Path, out.Body)
	}
	o, err := opt.Load(DefaultOptions(), []byte("chat_path: /v4/chat\nmax_tool_name: 20\n"))
	if err != nil {
		t.Fatal(err)
	}
	out = build(o)
	if out.Path != "/v4/chat" || strings.Contains(string(out.Body), long) {
		t.Errorf("改了路径、工具名上限：%s %s", out.Path, out.Body)
	}
	if _, err := opt.Load(DefaultOptions(), []byte("chat_path: chat\n")); err == nil {
		t.Error("chat_path 不以 / 开头要报错")
	}
}

// token 计量（合成样本）：两个读者（经中间格式的 reader、直通的 rawReader）在流结束时交用量块的 4 个计量；
// 没有用量块（客户端没要 include_usage 的直通）或中途断开时不交。
func TestTokenMeters(t *testing.T) {
	text := data(chunkHead + `[{"index":0,"delta":{"role":"assistant","content":"好"},"finish_reason":null}]}`)
	end := data(chunkHead + `[{"index":0,"delta":{},"finish_reason":"stop"}]}`)
	usage := data(chunkHead + `[],"usage":{"prompt_tokens":100,"completion_tokens":20,"prompt_cache_hit_tokens":90,"prompt_cache_miss_tokens":10}}`)
	full := fmt.Sprint((&ir.Usage{Input: 10, CacheRead: 90, Output: 20}).AppendMeters(nil))
	sse := plugin.Header{{Name: "Content-Type", Value: "text/event-stream"}}
	readers := map[string]func() plugin.UpstreamReader[ir.Event]{
		"reader":    func() plugin.UpstreamReader[ir.Event] { return &Reader{Dec: newDecoder(&ir.Request{})} },
		"rawReader": func() plugin.UpstreamReader[ir.Event] { return &RawReader{Dec: newDecoder(&ir.Request{})} },
	}
	for name, mk := range readers {
		for _, c := range []struct{ name, body, want string }{
			{"带用量块", text + end + usage + data("[DONE]"), full},
			{"没有用量块", text + end + data("[DONE]"), ""},
			{"中途断开", text, ""},
		} {
			t.Run(name+"/"+c.name, func(t *testing.T) {
				ms, _ := testkit.ReadReply[ir.Event](mk(), 200, sse, []byte(c.body))
				got := ""
				if len(ms) > 0 {
					got = fmt.Sprint(ms)
				}
				if got != c.want {
					t.Fatalf("token 计量：\n得到 %s\n要   %s", got, c.want)
				}
			})
		}
	}
}

// reasoning_passback 选项：默认 tool_calls 只回传带工具调用的轮次；always 总回传；非法值加载报错。
func TestReasoningPassbackOption(t *testing.T) {
	req := func() *ir.Request {
		return &ir.Request{Messages: []ir.Message{
			{Role: ir.RoleUser, Blocks: []ir.Block{{Kind: ir.KindText, Text: ir.S("q")}}},
			{Role: ir.RoleAssistant, Blocks: []ir.Block{
				{Kind: ir.KindThinking, Text: ir.S("想")},
				{Kind: ir.KindText, Text: ir.S("答")},
			}},
		}}
	}
	build := func(o *Options) string {
		t.Helper()
		out, _, err := Upstream{}.Build(plugin.MidInput[ir.Request](&plugin.Req{}, req()), &plugin.Attempt{Opts: o})
		if err != nil {
			t.Fatal(err)
		}
		return string(out.Body)
	}
	d, err := opt.Load(DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	if d.ReasoningPassback != ReasoningToolCalls {
		t.Fatalf("默认 reasoning_passback=%q", d.ReasoningPassback)
	}
	if body := build(d); strings.Contains(body, "reasoning_content") {
		t.Errorf("默认 tool_calls 下纯文本轮次不该回传思考：%s", body)
	}
	o, err := opt.Load(DefaultOptions(), []byte("reasoning_passback: always\n"))
	if err != nil {
		t.Fatal(err)
	}
	if body := build(o); !strings.Contains(body, `"reasoning_content":"想"`) {
		t.Errorf("always 要回传思考：%s", body)
	}
	if _, err := opt.Load(DefaultOptions(), []byte("reasoning_passback: sometimes\n")); err == nil {
		t.Error("非法 reasoning_passback 要报错")
	}
}

func TestChatPassRequest(t *testing.T) {
	raw := []byte(`{"model":"a","messages":[]}`)
	out, drops, err := (Codec{}).PassRequest(raw, PassOptions{})
	if err != nil || len(drops) != 0 || len(out) != len(raw) || &out[0] != &raw[0] {
		t.Fatalf("恒等要返回原字节、不复制：%v %v", out, err)
	}
	out, _, err = (Codec{}).PassRequest(raw, PassOptions{ModelMap: map[string]string{"a": "b"}})
	if err != nil || string(out) != `{"model":"b","messages":[]}` {
		t.Fatalf("model_map：%s %v", out, err)
	}
}

func TestChatAcceptByActualStreaming(t *testing.T) {
	raw := []byte(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`)
	mid := &ir.Request{Model: "m", Messages: []ir.Message{{Role: ir.RoleUser, Blocks: []ir.Block{{Kind: ir.KindText, Text: ir.S("hi")}}}}}
	for _, c := range []struct {
		name   string
		client string
		body   []byte
		stream bool
		want   string
	}{
		{"同格式非流式直通", "chat", raw, false, ""},
		{"同格式流式直通", "chat", raw, true, "text/event-stream"},
		{"跨格式转换", "claude", raw, false, "text/event-stream"},
	} {
		t.Run(c.name, func(t *testing.T) {
			in := plugin.NewInput[ir.Request](&plugin.Req{Body: c.body}, func() (*ir.Request, error) { return mid, nil })
			out, _, err := Upstream{}.Build(in, &plugin.Attempt{ClientFormat: c.client, ClientStream: c.stream})
			if err != nil {
				t.Fatal(err)
			}
			if got := out.Header.Get("Accept"); got != c.want {
				t.Fatalf("Accept=%q，要 %q", got, c.want)
			}
			if c.client == "chat" && string(out.Body) != string(raw) {
				t.Errorf("直通请求体要原样：%s", out.Body)
			}
		})
	}
}
