package claude

import (
	"testing"

	"rosetta/sdk/llm"
)

// 选项开关前后保真：只改选项管的地方，别的字节（cache_control、thinking、不认识的字段）不变。
func TestPassFidelity(t *testing.T) {
	const (
		head = `{"model":"g","stream":false,"thinking":{"type":"enabled","budget_tokens":99},"x_new":{"a": 1},"max_tokens":7,"system":`
		sys  = `[{"type":"text","text":"L1\nL2","cache_control":{"type": "ephemeral"}},{"type":"text","text":"DROP"}]`
		msgs = `,"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":[{"type":"thinking","thinking":"T","signature":"s"}]},{"role":"user","content":[{"type":"text","text":"b","cache_control":{"type": "ephemeral"}}]}]`
	)
	body := head + sys + msgs + `}`
	sp := func(p llm.SystemPrompt) PassOptions { return PassOptions{SystemPrompt: p} }
	rm := func(m ...llm.Match) PassOptions { return sp(llm.SystemPrompt{Remove: m}) }
	for _, c := range []struct {
		name       string
		o          PassOptions
		body, want string
	}{
		{"加", sp(llm.SystemPrompt{Prepend: []string{"A"}}), body, head + `[{"type":"text","text":"A"},` + sys[1:] + msgs + `}`},
		{"换", sp(llm.SystemPrompt{Replace: "R"}), body, head + `[{"type":"text","text":"R"}]` + msgs + `}`},
		{"换完再删", sp(llm.SystemPrompt{Replace: "R1\nR2", Remove: []llm.Match{{Unit: llm.UnitLine, Exact: "R1"}}}), body, head + `[{"type":"text","text":"R2"}]` + msgs + `}`},
		{"删行和段", rm(llm.Match{Unit: llm.UnitLine, Exact: "L1"}, llm.Match{Exact: "DROP"}), body, head + `[{"type":"text","text":"L2","cache_control":{"type": "ephemeral"}}]` + msgs + `}`},
		{"删没匹配", rm(llm.Match{Exact: "hi"}), body, body},
		{"参数", PassOptions{Params: map[string]float64{"max_tokens": 9, "top_p": 0.9}}, body, head + sys + msgs + `,"top_p":0.9}`},
		{"删思考", PassOptions{StripThinking: true}, body, head + sys + `,"messages":[{"role":"user","content":"hi"},{"role":"user","content":[{"type":"text","text":"b","cache_control":{"type": "ephemeral"}}]}]}`},
		{"字符串删空", rm(llm.Match{Exact: "S"}), `{"system":"S","messages":[]}`, `{"messages":[]}`},
		{"字符串换", sp(llm.SystemPrompt{Replace: "R"}), `{"system":"S","messages":[]}`, `{"system":"R","messages":[]}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			out, _, err := Codec{}.PassRequest([]byte(c.body), c.o)
			if err != nil || string(out) != c.want {
				t.Errorf("%v\n得到 %s\n要   %s", err, out, c.want)
			}
		})
	}
}

func TestInvalidSystemNotOverwritten(t *testing.T) {
	raw := []byte(`{"system":{"unexpected":true}}`)
	if _, _, err := (Codec{}).PassRequest(raw, PassOptions{SystemPrompt: llm.SystemPrompt{Prepend: []string{"a"}}}); err == nil {
		t.Fatal("不能覆盖无法解析的系统提示")
	}
}
