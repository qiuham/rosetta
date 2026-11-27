package claude

import (
	"errors"
	"strings"

	"rosetta/sdk/jsonv"
	"rosetta/sdk/llm/ir"
)

var (
	atToolChoice   = &at{name: "tool_choice"}
	atThinking     = &at{name: "thinking"}
	atOutputConfig = &at{name: "output_config"}
)

// decodeSampling 读 max_tokens、temperature、top_p、stop_sequences、stream。
func decodeSampling(r *ir.Request, f *fields, _ *extb) error {
	var err error
	if r.MaxTokens, _, err = f.intField("max_tokens", atReq); err != nil {
		return err
	}
	if r.Sampling.Temperature, err = f.floatField("temperature", atReq); err != nil {
		return err
	}
	if r.Sampling.TopP, err = f.floatField("top_p", atReq); err != nil {
		return err
	}
	if v := f.take("stop_sequences"); v != nil {
		if r.Sampling.Stop, err = strings1(v); err != nil {
			return err
		}
	}
	r.Stream, _, err = f.boolField("stream", atReq)
	return err
}

// strings1 读字符串数组。null 元素当空串（和以前 json.Unmarshal 一样）。空数组得到非 nil 的空切片。
func strings1(v *jsonv.Node) ([]string, error) {
	bad := errors.New("stop_sequences 应该是字符串数组")
	if v.Kind() != jsonv.KindArray {
		return nil, bad
	}
	out := make([]string, v.Len())
	for i := range out {
		switch x := v.Index(i); x.Kind() {
		case jsonv.KindString:
			out[i] = x.Str()
		case jsonv.KindNull:
		default:
			return nil, bad
		}
	}
	return out, nil
}

// decodeToolChoice 读 tool_choice：type 进 Mode，name 进 Name，disable_parallel_tool_use 取反进 ParallelTools。
func decodeToolChoice(r *ir.Request, f *fields, e *extb) error {
	v := f.take("tool_choice")
	if v == nil {
		return nil
	}
	tc, err := asObj(v, atToolChoice)
	if err != nil {
		return err
	}
	if r.ToolChoice.Mode, _, err = tc.str("type", atToolChoice); err != nil {
		return err
	}
	if r.ToolChoice.Name, _, err = tc.str("name", atToolChoice); err != nil {
		return err
	}
	dis, ok, err := tc.boolField("disable_parallel_tool_use", atToolChoice)
	if err != nil {
		return err
	}
	if ok {
		p := !dis
		r.ParallelTools = &p
	}
	e.rest(&tc, nil, "tool_choice.")
	return nil
}

// decodeThinking 读 thinking（设计稿 9.6）：adaptive → adaptive；enabled + budget_tokens → budget；disabled → off。
// 不认识的 type 整个放进 Known["thinking"]，Mode 留空。
func decodeThinking(r *ir.Request, f *fields, e *extb) error {
	v := f.take("thinking")
	if v == nil {
		return nil
	}
	t, err := asObj(v, atThinking)
	if err != nil {
		return err
	}
	typ, _, err := t.str("type", atThinking)
	if err != nil {
		return err
	}
	switch typ {
	case "adaptive":
		r.Thinking.Mode = ir.ThinkAdaptive
	case "disabled":
		r.Thinking.Mode = ir.ThinkOff
	case "enabled":
		r.Thinking.Mode = ir.ThinkBudget
		if r.Thinking.Budget, _, err = t.intField("budget_tokens", atThinking); err != nil {
			return err
		}
	default:
		e.known("thinking", rawOf(v))
		return nil
	}
	e.rest(&t, displayKnown, "thinking.")
	return nil
}

var (
	displayKnown    = set("display")
	taskBudgetKnown = set("task_budget")
)

// decodeOutputConfig 读 output_config：effort 进 Thinking.Effort；format 是 json_schema 时 schema 进 OutputFormat。
// effort 不管思考模式都读：claude 格式里它和 thinking 是两个字段，写回时照原样分开写。
func decodeOutputConfig(r *ir.Request, f *fields, e *extb) error {
	v := f.take("output_config")
	if v == nil {
		return nil
	}
	oc, err := asObj(v, atOutputConfig)
	if err != nil {
		return err
	}
	eff, _, err := oc.str("effort", atOutputConfig)
	if err != nil {
		return err
	}
	r.Thinking.Effort = ir.Effort(eff)
	if fv := oc.take("format"); fv != nil {
		decodeFormat(r, fv, e)
	}
	e.rest(&oc, taskBudgetKnown, "output_config.")
	return nil
}

func decodeFormat(r *ir.Request, v *jsonv.Node, e *extb) {
	schema := v.Get("schema")
	if v.Kind() != jsonv.KindObject || v.Get("type").Str() != "json_schema" || schema == nil {
		e.known("output_config.format", rawOf(v))
		return
	}
	ff := fields{n: v}
	ff.mark("type")
	ff.mark("schema")
	r.OutputFormat = rawOf(schema)
	e.rest(&ff, nil, "output_config.format.")
}

// decodeTools 读工具表。没有 type 或 type=custom 是普通工具；web_search_* 是网页搜索；其余是 opaque。
func decodeTools(v *jsonv.Node) ([]ir.Tool, error) {
	if err := arr(v, atTools); err != nil {
		return nil, err
	}
	out := make([]ir.Tool, v.Len())
	for i := range out {
		where := at{up: atTools, idx: i}
		if err := decodeTool(&out[i], v.Index(i), &where); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func decodeTool(t *ir.Tool, v *jsonv.Node, where *at) error {
	f, err := asObj(v, where)
	if err != nil {
		return err
	}
	e := &extb{}
	if t.Name, _, err = f.str("name", where); err != nil {
		return err
	}
	typ, hasType, err := f.str("type", where)
	if err != nil {
		return err
	}
	switch {
	case !hasType || typ == "custom":
		t.Kind = ir.ToolFunction
		if hasType {
			e.shape("type", typ)
		}
		if t.Description, err = f.text("description", where); err != nil {
			return err
		}
		if s := f.take("input_schema"); s != nil {
			t.Schema = rawOf(s)
		}
		e.rest(&f, toolKnown, "")
	default:
		t.Kind = ir.ToolOpaque
		if strings.HasPrefix(typ, "web_search_") {
			t.Kind = ir.ToolWebSearch
		}
		e.known("type", rawOf(f.n.Get("type")))
		e.restKnown(&f, "")
	}
	t.Ext = e.ext()
	return nil
}
