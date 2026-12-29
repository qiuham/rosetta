package responses

import (
	"testing"

	"rosetta/sdk/convert"
	"rosetta/sdk/jsonv"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/opt"
)

const fidelityBody = `{"model":"g","store":true,"stream":false,"previous_response_id":"resp_1","background":true,"include":["x"],"max_output_tokens":7,"temperature":null,` +
	`"stop":["s"],"prompt_cache_key":"k","tools":[{"type":"function","name":"f","strict":true,"parameters":{ "type":"object" }}],"reasoning":{"effort":"max","summary":"auto"},"big":12345678901234567890,"x_new":{"a": [1, 2]},` +
	`"instructions":"INS","input":[{"role":"developer","content":[{"type":"input_text","text":"DEV"}]},{"role":"user","content":"hi"},` +
	`{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":"E"},{"type":"function_call","id":"fc_1","call_id":"c1","name":"f","arguments":"{}","status":"completed"},` +
	`{"type":"function_call_output","id":"o1","call_id":"c1","output":"r"},{"type":"item_reference","id":"msg_9"},{"role":"system","content":"MID"}]}`

// 选项开关前后保真：选项只改它管的字段，别的字段（store、stream、previous_response_id、各项 id、不认识的）原字节不变，
// 请求头、流式方式、回复直通也不变。
func TestPassFidelity(t *testing.T) {
	build := func(yaml string, marks ...string) (*jsonv.Node, *convert.OutRequest) {
		t.Helper()
		o, err := opt.Load(DefaultOptions(), []byte(yaml))
		if err != nil {
			t.Fatal(err)
		}
		req := &convert.Req{Body: []byte(fidelityBody)}
		out, rd, err := Upstream{}.Build(convert.NewInput[ir.Request](req, nil), &convert.Attempt{Opts: o, ClientFormat: "responses", Marks: marks})
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := rd.(*RawReader); !ok {
			t.Fatalf("%q：回复要直通", yaml)
		}
		n, err := jsonv.Parse(out.Body)
		if err != nil {
			t.Fatalf("%q：%v", yaml, err)
		}
		return n, out
	}
	base, baseOut := build("")
	const (
		dev  = `{"role":"developer","content":[{"type":"input_text","text":"DEV"}]}`
		rest = `{"role":"user","content":"hi"},{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":"E"},{"type":"function_call","id":"fc_1","call_id":"c1","name":"f","arguments":"{}","status":"completed"},{"type":"function_call_output","id":"o1","call_id":"c1","output":"r"},{"type":"item_reference","id":"msg_9"},{"role":"system","content":"MID"}]`
	)
	for _, c := range []struct {
		name, yaml string
		marks      []string
		want       map[string]string // 改了的顶层字段；空串是没有这个键
	}{
		{"加", "system_prompt: {prepend: [A, B]}\n", nil, map[string]string{"instructions": `"A\n\nB\n\nINS"`}},
		{"换", "system_prompt: {replace: R}\n", nil, map[string]string{"instructions": `"R"`, "input": `[` + rest}},
		{"删没匹配", "system_prompt: {remove: [{exact: MID}, {exact: hi}]}\n", nil, nil},
		{"删 instructions", "system_prompt: {remove: [{exact: INS}]}\n", nil, map[string]string{"instructions": ""}},
		{"删开头消息", "system_prompt: {remove: [{exact: DEV}]}\n", nil, map[string]string{"input": `[` + rest}},
		{"参数", "params: {max_tokens: 9, temperature: 0.5, top_p: 0.9}\n", nil, map[string]string{"temperature": "0.5", "top_p": "0.9"}},
		{"删思考", "", []string{llm.MarkStripThinking}, map[string]string{"input": `[` + dev +
			`,{"role":"user","content":"hi"},{"type":"function_call","id":"fc_1","call_id":"c1","name":"f","arguments":"{}","status":"completed"},{"type":"function_call_output","id":"o1","call_id":"c1","output":"r"},{"type":"item_reference","id":"msg_9"},{"role":"system","content":"MID"}]`}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, out := build(c.yaml, c.marks...)
			if out.UpstreamStream != baseOut.UpstreamStream || out.Header.Get("Accept") != baseOut.Header.Get("Accept") {
				t.Errorf("流式方式变了：%v %q", out.UpstreamStream, out.Header.Get("Accept"))
			}
			if len(c.want) == 0 && string(out.Body) != fidelityBody {
				t.Errorf("没有要改的要原样：%s", out.Body)
			}
			checkFields(t, base, got, c.want)
		})
	}
}

// checkFields 核对 got 和 base 的顶层字段：want 列了的等于 want，其余原字节相同，不多不少。
func checkFields(t *testing.T, base, got *jsonv.Node, want map[string]string) {
	t.Helper()
	for i := range base.Len() {
		k := base.Key(i)
		if _, ok := want[k]; !ok && got.Get(k).String() != base.Index(i).String() {
			t.Errorf("%s 变了：%s → %s", k, base.Index(i), got.Get(k))
		}
	}
	for i := range got.Len() {
		if _, ok := want[got.Key(i)]; !ok && base.Get(got.Key(i)) == nil {
			t.Errorf("多了 %s", got.Key(i))
		}
	}
	for k, w := range want {
		v := got.Get(k)
		if w == "" && v == nil {
			continue
		}
		if v == nil || v.String() != w {
			t.Errorf("%s：得到 %s，要 %s", k, v, w)
		}
	}
}

// instructions 不是字符串时改不了系统提示：明确报错，不静默盖掉或跳过。
func TestPassBadInstructions(t *testing.T) {
	raw := []byte(`{"instructions":[1],"input":"hi"}`)
	if _, _, err := (Codec{}).PassRequest(raw, PassOptions{SystemPrompt: llm.SystemPrompt{Prepend: []string{"A"}}}); err == nil {
		t.Error("要报错")
	}
	if out, _, err := (Codec{}).PassRequest(raw, PassOptions{}); err != nil || string(out) != string(raw) {
		t.Errorf("没有选项要原样：%s %v", out, err)
	}
}
