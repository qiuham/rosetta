package chat

import (
	"encoding/json"
	"strings"
	"testing"

	"rosetta/sdk/jsonv"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/plugin"
	"rosetta/sdk/sse"
)

// 合成样本，形状照 OpenAI Chat Completions 文档的例子和 CPA 的测试（openai_claude_response_test.go、claude_openai_request_test.go）。

// feed 把一段 SSE 文字切成事件喂给 decoder，返回全部中间格式事件（去掉 EvRaw）和流完不完整。
func feed(t *testing.T, d *decoder, stream string) ([]ir.Event, bool) {
	t.Helper()
	rd := sse.NewReader(strings.NewReader(stream))
	var out []ir.Event
	for {
		ev, err := rd.Next()
		if err != nil {
			break
		}
		for _, e := range d.Feed(ev) {
			if e.Kind != ir.EvRaw {
				out = append(out, e)
			}
		}
	}
	evs, ok := d.Finish()
	return append(out, evs...), ok
}

// kinds 把事件写成一行好比对：种类和关键字段。
func kinds(evs []ir.Event) string {
	var b strings.Builder
	for _, e := range evs {
		b.WriteString(string(e.Kind))
		switch e.Kind {
		case ir.EvBlockStart:
			b.WriteString("(" + string(e.Block.Kind))
			if e.Block.ToolUse != nil {
				b.WriteString(" " + e.Block.ToolUse.ID + " " + e.Block.ToolUse.Name)
			}
			b.WriteString(")")
		case ir.EvBlockDelta:
			b.WriteString("(" + e.Delta.Text + e.Delta.Thinking + e.Delta.ArgsJSON + ")")
		case ir.EvMessageDelta:
			b.WriteString("(" + string(e.Stop) + ")")
		}
		b.WriteString(" ")
	}
	return strings.TrimSpace(b.String())
}

const chunkHead = `{"id":"chatcmpl-9","object":"chat.completion.chunk","created":1795491000,"model":"deepseek-v4","choices":`

// 上游流：思考（reasoning_content）、文字、两个工具调用（参数分片到达，工具名按 ToolNames 换回原名）、finish_reason、
// 用量块（DeepSeek 的 prompt_cache_hit_tokens、prompt_cache_miss_tokens）、[DONE]。
func TestDecodeStream(t *testing.T) {
	d := data
	stream := d(chunkHead+`[{"index":0,"delta":{"role":"assistant","content":"","reasoning_content":"想"},"finish_reason":null}]}`) +
		d(chunkHead+`[{"index":0,"delta":{"reasoning_content":"一想"},"finish_reason":null}]}`) +
		d(chunkHead+`[{"index":0,"delta":{"content":"好的"},"finish_reason":null}]}`) +
		d(chunkHead+`[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_a","type":"function","function":{"name":"short_1","arguments":""}}]},"finish_reason":null}]}`) +
		d(chunkHead+`[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"a\":"}}]},"finish_reason":null}]}`) +
		d(chunkHead+`[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"1}"}}]},"finish_reason":null}]}`) +
		d(chunkHead+`[{"index":0,"delta":{"tool_calls":[{"index":1,"id":"call_b","type":"function","function":{"name":"read","arguments":"{}"}}]},"finish_reason":null}]}`) +
		d(chunkHead+`[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`) +
		d(chunkHead+`[],"usage":{"prompt_tokens":100,"completion_tokens":20,"total_tokens":120,"prompt_cache_hit_tokens":90,"prompt_cache_miss_tokens":10,"completion_tokens_details":{"reasoning_tokens":7}}}`) +
		d("[DONE]")
	dec := newDecoder(&ir.Request{ToolNames: map[string]string{"short_1": "mcp__very_long_name"}})
	evs, ok := feed(t, dec, stream)
	want := "message_start block_start(thinking) block_delta(想) block_delta(一想) block_stop block_start(text) block_delta(好的) block_stop " +
		"block_start(tool_use call_a mcp__very_long_name) block_delta({\"a\":) block_delta(1}) block_stop " +
		"block_start(tool_use call_b read) block_delta({}) block_stop message_delta(tool_use) message_stop"
	if got := kinds(evs); !ok || got != want {
		t.Fatalf("完整=%v\n%s\n要\n%s", ok, got, want)
	}
	if m := evs[0].Message; m.ID != "chatcmpl-9" || m.Model != "deepseek-v4" || m.Created != 1795491000 {
		t.Errorf("message_start：%+v", m)
	}
	if u := evs[len(evs)-2].Usage; u == nil || *u != (ir.Usage{Input: 10, CacheRead: 90, Output: 20, Reasoning: 7}) {
		t.Errorf("用量：%+v", u)
	}
}

func data(s string) string { return "data: " + s + "\n\n" }

// 用量的几种写法：OpenAI 的 prompt_tokens_details.cached_tokens、DeepSeek 的命中和没命中、Kimi 的顶层 cached_tokens（推断）。
func TestReadUsage(t *testing.T) {
	for _, c := range []struct {
		in   string
		want ir.Usage
	}{
		{`{"prompt_tokens":100,"completion_tokens":5,"prompt_tokens_details":{"cached_tokens":80}}`, ir.Usage{Input: 20, CacheRead: 80, Output: 5}},
		{`{"prompt_tokens":100,"completion_tokens":5,"prompt_cache_hit_tokens":60,"prompt_cache_miss_tokens":40}`, ir.Usage{Input: 40, CacheRead: 60, Output: 5}},
		{`{"prompt_tokens":100,"completion_tokens":5,"cached_tokens":30}`, ir.Usage{Input: 70, CacheRead: 30, Output: 5}},
		{`{"prompt_tokens":12,"completion_tokens":5}`, ir.Usage{Input: 12, Output: 5}},
	} {
		if got := readUsage(jsonv.MustParse(c.in)); got == nil || *got != c.want {
			t.Errorf("%s：%+v，要 %+v", c.in, got, c.want)
		}
	}
}

// 没有 [DONE] 但见过 finish_reason：流读完算完整；两样都没有：不完整。流里的 {"error":…}：记下失败，状态码按 code 推断。
func TestDecodeEnd(t *testing.T) {
	_, ok := feed(t, newDecoder(&ir.Request{}), data(chunkHead+`[{"index":0,"delta":{"content":"a"},"finish_reason":"stop"}]}`))
	if !ok {
		t.Error("见过 finish_reason 要算完整")
	}
	_, ok = feed(t, newDecoder(&ir.Request{}), data(chunkHead+`[{"index":0,"delta":{"content":"a"},"finish_reason":null}]}`))
	if ok {
		t.Error("没有 finish_reason、没有 [DONE] 要算不完整")
	}
	dec := newDecoder(&ir.Request{})
	_, ok = feed(t, dec, data(`{"error":{"message":"overloaded","type":"server_error","code":"server_is_overloaded"}}`))
	if ok || dec.failure == nil || dec.failure.Status != 503 || !strings.Contains(string(dec.failure.Body), "overloaded") {
		t.Fatalf("流里的错误：%v %+v", ok, dec.failure)
	}
	if e := parseError(0, []byte(`{"error":{"message":"x","code":429}}`)); e.Status != 429 || e.Type != ir.ErrRateLimit {
		t.Errorf("数字 code：%+v", e)
	}
}

// 非流式的整个回复（直通时客户端要非流式）拆成同样的事件。
func TestDecodeWhole(t *testing.T) {
	body := `{"id":"chatcmpl-2","object":"chat.completion","created":1,"model":"kimi-k2","choices":[{"index":0,"message":{"role":"assistant",` +
		`"content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"ls","arguments":"{}"}}]},"finish_reason":"tool_calls"}],` +
		`"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`
	dec := newDecoder(&ir.Request{})
	evs := dec.Feed(&sse.Event{Data: jsonv.ParseBody([]byte(body))})
	evs2, ok := dec.Finish()
	got := kinds(append(evs, evs2...))
	if want := "message_start block_start(tool_use c1 ls) block_delta({}) block_stop message_delta(tool_use) message_stop"; !ok || got != want {
		t.Fatalf("%v %s", ok, got)
	}
}

// 中间格式 → chat 请求：系统提示、工具结果先写 tool 消息（里面的图片挪到后面的 user 消息）、思考写成 reasoning_content、
// 工具名超过 64 字节缩短、档位、结构化输出、采样参数、stream_options。
func TestEncodeRequest(t *testing.T) {
	long := strings.Repeat("x", 70)
	temp := 0.5
	r := &ir.Request{
		Model:  "kimi-k2",
		System: []ir.Block{{Kind: ir.KindText, Text: ir.S("甲")}, {Kind: ir.KindText, Text: ir.S("乙")}},
		Messages: []ir.Message{
			{Role: ir.RoleUser, Blocks: []ir.Block{{Kind: ir.KindText, Text: ir.S("你好")}}},
			{Role: ir.RoleAssistant, Blocks: []ir.Block{
				{Kind: ir.KindThinking, Text: ir.S("想"), Ext: ir.Ext{llm.FormatClaude: {Known: map[string]json.RawMessage{"signature": json.RawMessage(`"s"`)}}}},
				{Kind: ir.KindText, Text: ir.S("查一下")},
				{Kind: ir.KindToolUse, ToolUse: &ir.ToolUse{ID: "t1", Name: long, Input: json.RawMessage("{\n \"a\": 1\n}")}},
			}},
			{Role: ir.RoleUser, Blocks: []ir.Block{
				{Kind: ir.KindToolResult, ToolResult: &ir.ToolResult{ToolUseID: "t1", Content: []ir.Block{
					{Kind: ir.KindText, Text: ir.S("结果")},
					{Kind: ir.KindImage, Media: &ir.Media{MediaType: "image/png", Data: ir.S("AAAA")}},
				}}},
				{Kind: ir.KindText, Text: ir.S("看图")},
			}},
		},
		Tools:        []ir.Tool{{Kind: ir.ToolFunction, Name: long, Schema: json.RawMessage(`{"type":"object"}`)}, {Kind: ir.ToolOpaque, Name: "bash"}},
		ToolChoice:   ir.ToolChoice{Mode: "any"},
		OutputFormat: json.RawMessage(`{"type":"json_schema","name":"ans","schema":{"type":"object"},"strict":true}`),
		Thinking:     ir.Thinking{Mode: ir.ThinkBudget, Budget: 4096},
		MaxTokens:    100,
		Sampling:     ir.Sampling{Temperature: &temp, Stop: []string{"END"}},
	}
	body, drops, err := Codec{}.encodeRequest(r, EncodeOptions{MaxToolName: 64, ReasoningPassback: ReasoningAlways})
	if err != nil {
		t.Fatal(err)
	}
	short := r.ToolNames
	var sn string
	for k := range short {
		sn = k
	}
	if len(sn) > 64 || short[sn] != long {
		t.Fatalf("工具名缩短：%v", short)
	}
	want := `{"model":"kimi-k2","messages":[{"role":"system","content":"甲\n\n乙"},{"role":"user","content":"你好"},` +
		`{"role":"assistant","content":"查一下","reasoning_content":"想","tool_calls":[{"id":"t1","type":"function","function":{"name":"` + sn + `","arguments":"{\"a\":1}"}}]},` +
		`{"role":"tool","tool_call_id":"t1","content":"结果\n[Tool output media moved to the following user message]"},` +
		`{"role":"user","content":[{"type":"text","text":"[Tool output media for call t1]"},{"type":"image_url","image_url":{"url":"data:image/png;base64,AAAA"}},{"type":"text","text":"看图"}]}],` +
		`"tools":[{"type":"function","function":{"name":"` + sn + `","parameters":{"type":"object","properties":{}}}}],"tool_choice":"required",` +
		`"max_tokens":100,"temperature":0.5,"stop":["END"],"reasoning_effort":"medium",` +
		`"response_format":{"type":"json_schema","json_schema":{"name":"ans","schema":{"type":"object"},"strict":true}},` +
		`"stream":true,"stream_options":{"include_usage":true}}`
	if string(body) != want {
		t.Fatalf("请求体：\n%s\n要\n%s", body, want)
	}
	if !json.Valid(body) || len(drops) != 1 || drops[0].What != "tool.opaque" {
		t.Errorf("丢弃清单：%+v", drops)
	}
	if _, _, err := (Codec{}).encodeRequest(&ir.Request{Tools: []ir.Tool{{Kind: ir.ToolWebSearch}}}, EncodeOptions{MaxToolName: 64, ReasoningPassback: ReasoningAlways}); err == nil {
		t.Error("网页搜索要报错")
	}
}

// chat 请求 → 中间格式：开头的 system、developer 进 System；tool 消息并进 user 消息；reasoning_content 是思考块；
// response_format 的 json_schema 写成 {type: json_schema, …}；max_completion_tokens 优先；stop 是字符串；别的字段进 Ext[chat]。
func TestDecodeRequest(t *testing.T) {
	body := `{"model":"m","stream":true,"stream_options":{"include_usage":true},"user":"u1","messages":[` +
		`{"role":"developer","content":[{"type":"text","text":"规矩"}]},` +
		`{"role":"user","content":"hi","name":"amy"},` +
		`{"role":"assistant","reasoning_content":"想","content":"","tool_calls":[{"id":"c1","type":"function","function":{"name":"f","arguments":"bad json"}}]},` +
		`{"role":"tool","tool_call_id":"c1","content":"ok"},{"role":"user","content":[{"type":"input_audio","input_audio":{"data":"x","format":"wav"}}]}],` +
		`"response_format":{"type":"json_schema","json_schema":{"name":"n","schema":{"type":"object"}}},` +
		`"reasoning_effort":"high","max_tokens":5,"max_completion_tokens":7,"stop":"END","tool_choice":{"type":"function","function":{"name":"f"}}}`
	r, err := Codec{}.DecodeRequest(jsonv.ParseBody([]byte(body)), plugin.Header{{Name: "Session_id", Value: "s1"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.System) != 1 || r.System[0].Text.String() != "规矩" || len(r.Messages) != 3 || r.MaxTokens != 7 {
		t.Fatalf("%+v", r)
	}
	if r.Sampling.Stop[0] != "END" || r.Thinking.Effort != "high" || r.ToolChoice != (ir.ToolChoice{Mode: "tool", Name: "f"}) ||
		r.SessionCands["header.session_id"] != "s1" || !r.Stream {
		t.Errorf("参数：%+v", r)
	}
	checkMessages(t, r)
}

// checkMessages 查 TestDecodeRequest 的消息：assistant 的思考和工具调用、tool 并进 user、opaque 部分、结构化输出、附加信息。
func checkMessages(t *testing.T, r *ir.Request) {
	t.Helper()
	a := r.Messages[1].Blocks
	if len(a) != 2 || a[0].Kind != ir.KindThinking || a[1].ToolUse.Name != "f" || string(a[1].ToolUse.Input) != "{}" {
		t.Fatalf("assistant：%+v", a)
	}
	u := r.Messages[2].Blocks
	if len(u) != 2 || u[0].Kind != ir.KindToolResult || u[1].Kind != ir.KindOpaque {
		t.Fatalf("tool 和 user 并成一条：%+v", u)
	}
	if r2, err := (Codec{}).DecodeRequest(jsonv.ParseBody([]byte(`{"model":"m","messages":[{"role":"system","content":[{"text":"无 type"}]}]}`)), nil); err != nil ||
		len(r2.System) != 1 || r2.System[0].Kind != ir.KindText || r2.System[0].Text.String() != "无 type" {
		t.Fatalf("没有 type 的 text 部分：%v %+v", err, r2)
	}
	if string(r.OutputFormat) != `{"type":"json_schema","name":"n","schema":{"type":"object"}}` {
		t.Errorf("结构化输出：%s", r.OutputFormat)
	}
	if string(r.Ext[llm.FormatChat].Known["user"]) != `"u1"` || string(r.Messages[0].Blocks[0].Ext[llm.FormatChat].Unknown["name"]) != `"amy"` {
		t.Errorf("附加信息：%+v %+v", r.Ext, r.Messages[0].Blocks[0].Ext)
	}
}

// Inspect 读出路由键、粘性键、流式、Reply；坏请求报错。
func TestInspect(t *testing.T) {
	body := `{"model":"m","stream":true,"stream_options":{"include_usage":true},"messages":[]}`
	ins, err := Client{}.Inspect(&plugin.Req{Body: []byte(body), Header: plugin.Header{{Name: "Session_id", Value: "s1"}}})
	if err != nil || ins.Reply != replyUsage || !ins.ClientStream || ins.StickyKey != "s1" || ins.RouteKey != "m" {
		t.Errorf("Inspect：%+v %v", ins, err)
	}
	for _, bad := range []string{`[]`, `{"messages":[]}`, `{"model":"m","messages":[{"role":"bot"}]}`, `{"model":"m","stream":"yes","messages":[]}`} {
		if _, err := (Client{}).Inspect(&plugin.Req{Body: []byte(bad)}); err == nil {
			if _, err := (Codec{}).DecodeRequest(jsonv.ParseBody([]byte(bad)), nil); err == nil {
				t.Errorf("%s 要报错", bad)
			}
		}
	}
}

// out 收写者写出的东西。
type out struct {
	status int
	h      plugin.Header
	b      strings.Builder
}

func (o *out) Head(status int, h plugin.Header) { o.status, o.h = status, h }
func (o *out) Write(p []byte) error             { o.b.Write(p); return nil }

// 写过内容以后出错：流里写一块 {"error":…}，不写 [DONE]；没写过内容时回状态码和错误体。
func TestReplyErrors(t *testing.T) {
	o := &out{}
	w := Client{}.Writer(plugin.Inspect{ClientStream: true})
	_ = w.Write(o, []ir.Event{{Kind: ir.EvMessageStart, Message: &ir.MessageInfo{ID: "x", Model: "m", Created: 1}},
		{Kind: ir.EvBlockStart, Block: &ir.Block{Kind: ir.KindText}}, {Kind: ir.EvBlockDelta, Delta: ir.Delta{Text: "半"}}})
	_ = w.StreamError(o, plugin.Failure{Status: 502, Code: plugin.CodeAPI, Message: "断了"})
	got := o.b.String()
	if o.status != 200 || !strings.Contains(got, `"delta":{"content":"半"}`) ||
		!strings.HasSuffix(got, "data: {\"error\":{\"message\":\"断了\",\"type\":\"server_error\",\"param\":null,\"code\":null}}\n\n") ||
		strings.Contains(got, "[DONE]") {
		t.Fatalf("%d\n%s", o.status, got)
	}
	o = &out{}
	w = Client{}.Writer(plugin.Inspect{ClientStream: true})
	_ = w.Write(o, []ir.Event{{Kind: ir.EvMessageStart, Message: &ir.MessageInfo{ID: "x"}}})
	_ = w.Fail(o, plugin.Failure{Status: 503, Code: string(ir.ErrOverloaded), Message: "忙"})
	if o.status != 503 || o.b.String() != `{"error":{"message":"忙","type":"server_error","param":null,"code":"server_is_overloaded"}}` {
		t.Fatalf("%d %s", o.status, o.b.String())
	}
}

// 换模型名的选项：model_map 写了就只改请求原文的 model。
func TestMapBodyModel(t *testing.T) {
	c := llm.Common{ModelMap: map[string]string{"claude-*": "k2"}}
	in := []byte(`{"model":"claude-x", "messages":[ {"role":"user","content":"a"} ]}`)
	if got := string(c.MapBodyModel(in)); got != `{"model":"k2", "messages":[ {"role":"user","content":"a"} ]}` {
		t.Errorf("%s", got)
	}
	same := []byte(`{"model":"other"}`)
	if got := c.MapBodyModel(same); &got[0] != &same[0] {
		t.Error("不换名时原样返回")
	}
}

func TestErrorBodyUsesCode(t *testing.T) {
	b := string(ErrorBody(ir.ErrorInfo{Status: 400, Type: ir.ErrInvalidRequest, Code: "context_length_exceeded", Message: "too long"}))
	if !strings.Contains(b, `"code":"context_length_exceeded"`) || !strings.Contains(b, `"type":"invalid_request_error"`) {
		t.Fatalf("ErrorBody：%s", b)
	}
}

// Content 在不产出块开始时也标出语义输出（工具调用片段先攒着，等流尾才补块），首字耗时不至于等到 Finish。
func TestContentForBufferedToolCalls(t *testing.T) {
	d := newDecoder(&ir.Request{})
	one := func(s string) []ir.Event {
		rd := sse.NewReader(strings.NewReader(data(s)))
		ev, err := rd.Next()
		if err != nil {
			t.Fatal(err)
		}
		return d.Feed(ev)
	}
	evs := one(`{"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"role":"assistant","content":""},"finish_reason":null}]}`)
	if d.Content() || ir.HasContent(evs) {
		t.Fatal("只有元数据/空文字时不该算内容")
	}
	evs = one(`{"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"type":"function"}]},"finish_reason":null}]}`)
	if d.Content() || ir.HasContent(evs) {
		t.Fatalf("只有 index/type 的空工具片段不算内容：content=%v evs=%v", d.Content(), kinds(evs))
	}
	evs = one(`{"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"read","arguments":""}}]},"finish_reason":null}]}`)
	if !d.Content() || ir.HasContent(evs) {
		t.Fatalf("工具调用片段应标 Content 但还攒着不开块：content=%v evs=%v", d.Content(), kinds(evs))
	}
}

// 只有 index/type 的空工具片段不改内容判断，但要保留原来的索引切换（后面的无 index 参数接到它）。
func TestEmptyToolFragmentKeepsIndexOrder(t *testing.T) {
	d := newDecoder(&ir.Request{})
	one := func(s string) {
		rd := sse.NewReader(strings.NewReader(data(s)))
		ev, err := rd.Next()
		if err != nil {
			t.Fatal(err)
		}
		d.Feed(ev)
	}
	one(`{"id":"c","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"a","function":{"name":"one","arguments":""}}]},"finish_reason":null}]}`)
	one(`{"id":"c","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"id":"b","function":{"name":"two","arguments":""}}]},"finish_reason":null}]}`)
	one(`{"id":"c","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"type":"function"}]},"finish_reason":null}]}`)
	one(`{"id":"c","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"tool_calls":[{"function":{"arguments":"{\"x\":1}"}}]},"finish_reason":null}]}`)
	if len(d.byIndex[0].args) != 1 || d.byIndex[0].args[0].text != `{"x":1}` || len(d.byIndex[1].args) != 0 {
		t.Fatalf("无 index 参数应接到 index 0：%+v %+v", d.byIndex[0].args, d.byIndex[1].args)
	}
}
