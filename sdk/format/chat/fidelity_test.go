package chat

import (
	"testing"

	"rosetta/sdk/convert"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/opt"
)

// 选项开关前后保真：同格式请求只改选项管的地方，别的字节（stream、store、n、长工具名、思考、不认识的字段）不变，
// 流式方式、回复直通也不变。
func TestPassFidelity(t *testing.T) {
	const (
		head = `{"model":"g","stream":false,"store":true,"n":2,"seed":1,"reasoning_effort":"max","max_completion_tokens":7,"x_new":{"a": 1},"messages":[`
		dev  = `{"role":"developer","name":"d","content":[{"type":"text","text":"DEV"},{"type":"text","text":"KEEP","x":1}]}`
		user = `,{"role":"user","content":"hi"},`
		asst = `{"role":"assistant","reasoning_content":"T","content":null,"tool_calls":[{"id":"c","type":"function","function":{"name":"f","arguments":"{}"}}]}`
		tail = `,{"role":"tool","tool_call_id":"c","content":"r"},{"role":"system","content":"MID"}]`
	)
	body := head + dev + user + asst + tail + `}`
	for _, c := range []struct {
		name, yaml string
		marks      []string
		body, want string
	}{
		{"没有选项", "", nil, body, body},
		{"加", "system_prompt: {prepend: [A]}\n", nil, body, head + `{"role":"developer","name":"d","content":[{"type":"text","text":"A"},{"type":"text","text":"DEV"},{"type":"text","text":"KEEP","x":1}]}` + user + asst + tail + `}`},
		{"换", "system_prompt: {replace: R}\n", nil, body, head + `{"role":"developer","name":"d","content":"R"}` + user + asst + tail + `}`},
		{"删", "system_prompt: {remove: [{exact: DEV}, {exact: MID}]}\n", nil, body, head + `{"role":"developer","name":"d","content":[{"type":"text","text":"KEEP","x":1}]}` + user + asst + tail + `}`},
		{"删没匹配", "system_prompt: {remove: [{exact: MID}]}\n", nil, body, body},
		{"参数", "params: {max_tokens: 9, top_p: 0.9}\n", nil, body, head + dev + user + asst + tail + `,"top_p":0.9}`},
		{"删思考", "", []string{llm.MarkStripThinking}, body, head + dev + user + `{"role":"assistant","content":null,"tool_calls":[{"id":"c","type":"function","function":{"name":"f","arguments":"{}"}}]}` + tail + `}`},
		{"字符串系统提示", "system_prompt: {prepend: [A, B]}\n", nil, `{"messages":[{"role":"system","content":"S"}]}`, `{"messages":[{"role":"system","content":"A\n\nB\n\nS"}]}`},
		{"没有系统提示", "system_prompt: {prepend: [A]}\n", nil, `{"messages":[{"role":"user","content":"hi"}]}`, `{"messages":[{"role":"system","content":"A"},{"role":"user","content":"hi"}]}`},
		{"系统提示删空", "system_prompt: {remove: [{exact: S}]}\n", nil, `{"messages":[{"role":"system","content":"S"},{"role":"user","content":"hi"}]}`, `{"messages":[{"role":"user","content":"hi"}]}`},
		{"只有思考的消息", "", []string{llm.MarkStripThinking}, `{"messages":[{"role":"assistant","reasoning":"T","content":""},{"role":"user","content":"hi"}]}`, `{"messages":[{"role":"user","content":"hi"}]}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			o, err := opt.Load(DefaultOptions(), []byte(c.yaml))
			if err != nil {
				t.Fatal(err)
			}
			out, rd, err := Upstream{}.Build(convert.NewInput[ir.Request](&convert.Req{Body: []byte(c.body)}, nil),
				&convert.Attempt{Opts: o, ClientFormat: "chat", Marks: c.marks})
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := rd.(*RawReader); !ok || out.UpstreamStream || out.Header.Has("Accept") {
				t.Errorf("要直通、照客户端非流式：%T %v %q", rd, out.UpstreamStream, out.Header.Get("Accept"))
			}
			if string(out.Body) != c.want {
				t.Errorf("得到 %s\n要   %s", out.Body, c.want)
			}
		})
	}
	if _, _, err := (Codec{}).PassRequest([]byte(`{"messages":"x"}`), PassOptions{SystemPrompt: llm.SystemPrompt{Prepend: []string{"A"}}}); err == nil {
		t.Error("messages 不是数组时改不了系统提示，要报错")
	}
}

func TestInvalidSystemNotOverwritten(t *testing.T) {
	raw := []byte(`{"messages":[{"role":"system","content":{"unexpected":true}}]}`)
	if _, _, err := (Codec{}).PassRequest(raw, PassOptions{SystemPrompt: llm.SystemPrompt{Prepend: []string{"a"}}}); err == nil {
		t.Fatal("不能覆盖无法解析的系统提示")
	}
}
