package responses

import (
	"strings"
	"testing"

	"rosetta/sdk/convert"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/opt"
)

const passBody = `{"model":"g","top_p":0.1,"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]},{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"THINK"}],"encrypted_content":"THINKENC"},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"a"}]}]}`

// 同格式的请求写了选项也要生效：没有选项时原文一个字节不动；模型名用核心解析好的，不按原名再映射；
// system_prompt、params、strip_thinking 不会因为直通丢掉。
func TestPassAppliesOptions(t *testing.T) {
	build := func(yaml string, a convert.Attempt) (*convert.OutRequest, bool) {
		t.Helper()
		o, err := opt.Load(DefaultOptions(), []byte(yaml))
		if err != nil {
			t.Fatal(err)
		}
		req := &convert.Req{Body: []byte(passBody)}
		a.Opts, a.ClientFormat = o, Client{}.Format()
		out, rd, err := Upstream{}.Build(convert.NewInput(req, func() (*ir.Request, error) { return Client{}.Decode(req) }), &a)
		if err != nil {
			t.Fatal(err)
		}
		_, raw := rd.(*RawReader)
		return out, raw
	}
	client := convert.ClientInfo{Model: "g"}
	if out, raw := build("", convert.Attempt{Model: "g", Client: client}); !raw || string(out.Body) != passBody || out.Model != "g" {
		t.Errorf("没有选项：%v %s %s", raw, out.Model, out.Body)
	}
	// 原名映射到 g-low，选中的路由键解析成 g-high：直通、转换都发 g-high
	for _, y := range []string{"model_map: {g: g-low, g-high: zz}\n", "model_map: {g: g-low, g-high: zz}\nsystem_prompt: {prepend: [PRE]}\n"} {
		out, _ := build(y, convert.Attempt{Model: "g-high", Client: client})
		if s := string(out.Body); !strings.Contains(s, `"model":"g-high"`) || out.Model != "g-high" {
			t.Errorf("%s模型名：%s %s", y, out.Model, s)
		}
	}
	out, raw := build("system_prompt: {prepend: [PRE]}\nparams: {temperature: 0.5, top_p: 0.9}\n", convert.Attempt{Marks: []string{llm.MarkStripThinking}})
	s := string(out.Body)
	if !raw || !strings.Contains(s, "PRE") || !strings.Contains(s, `"temperature":0.5`) || !strings.Contains(s, `"top_p":0.1`) || strings.Contains(s, "THINK") || !strings.Contains(s, "hello") {
		t.Errorf("选项没生效（直通 %v）：%s", raw, s)
	}
	if _, err := opt.Load(DefaultOptions(), []byte("params: {foo: 1}\n")); err == nil {
		t.Error("不认识的参数要报错")
	}
}

func TestInspectClient(t *testing.T) {
	ins, err := Client{}.Inspect(&convert.Req{Body: []byte(`{"model":"g","reasoning":{"effort":"high"}}`),
		Header: convert.Header{{Name: "user-agent", Value: "ua/1"}, {Name: "originator", Value: "codex-tui"}}})
	want := convert.ClientInfo{Model: "g", Effort: "high", UserAgent: "ua/1", Originator: "codex-tui"}
	if err != nil || ins.Client != want {
		t.Errorf("%+v %v", ins.Client, err)
	}
	for _, bad := range []string{`{"model":"g"}`, `{"model":"g","reasoning":1,"output_config":[],"reasoning_effort":{}}`} {
		if ins, err := (Client{}).Inspect(&convert.Req{Body: []byte(bad)}); err != nil || ins.Client.Effort != "" {
			t.Errorf("%s：%+v %v", bad, ins.Client, err)
		}
	}
}
