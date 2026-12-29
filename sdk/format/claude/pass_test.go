package claude

import (
	"strings"
	"testing"

	"rosetta/sdk/convert"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/opt"
)

const passBody = `{"model":"g","max_tokens":9,"top_p":0.1,"messages":[{"role":"user","content":"hello"},{"role":"assistant","content":[{"type":"thinking","thinking":"THINK","signature":"s"},{"type":"text","text":"a"}]},{"role":"user","content":"b"}]}`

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
	ins, err := Client{}.Inspect(&convert.Req{Body: []byte(`{"model":"g","output_config":{"effort":"high"}}`),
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

// 数 token 的接口不收 temperature 这些：params 不补，别的选项照样生效。
func TestCountSkipsParams(t *testing.T) {
	o, err := opt.Load(DefaultOptions(), []byte("system_prompt: {prepend: [PRE]}\nparams: {temperature: 0.5}\n"))
	if err != nil {
		t.Fatal(err)
	}
	out, _, err := Upstream{}.Build(convert.NewInput[ir.Request](&convert.Req{Body: []byte(passBody)}, nil),
		&convert.Attempt{Opts: o, ClientFormat: "claude", Op: llm.OpCountTokens})
	if err != nil || strings.Contains(string(out.Body), "temperature") || !strings.Contains(string(out.Body), "PRE") {
		t.Errorf("%v %s", err, out.Body)
	}
}
