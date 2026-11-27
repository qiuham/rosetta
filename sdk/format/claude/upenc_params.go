package claude

import (
	"encoding/json"
	"strconv"

	"rosetta/sdk/jsonv"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
)

// params 写请求参数：tool_choice、thinking、output_config、max_tokens、采样、stream。
// stream 一律写 true：转换路只读上游的流，客户端要非流式时由入口格式包拼成一条回复（同 responses 格式包）。
// tool_choice、thinking、output_config 是对象：顶层附加信息里同名开头的条目（例如 thinking.display）补在对象里面。
func (e *reqWriter) params(r *ir.Request, top *obj, ents []extEntry) {
	if r.ToolChoice.Mode != "" || r.ParallelTools != nil {
		e.key(top, "tool_choice")
		o := newObj()
		e.b = append(e.b, '{')
		mode := r.ToolChoice.Mode
		if mode == "" {
			mode = "auto"
		}
		e.str(&o, "type", mode)
		if r.ToolChoice.Name != "" {
			e.str(&o, "name", r.ToolChoice.Name)
		}
		if r.ParallelTools != nil {
			e.key(&o, "disable_parallel_tool_use")
			e.b = strconv.AppendBool(e.b, !*r.ParallelTools)
		}
		e.close(&o, ents, "tool_choice.")
	}
	e.thinkingParams(r.Thinking, top, ents)
	e.outputConfig(r, top, ents)
	e.key(top, "max_tokens")
	if r.MaxTokens > 0 {
		e.b = strconv.AppendInt(e.b, int64(r.MaxTokens), 10)
	} else {
		e.b = strconv.AppendInt(e.b, int64(e.maxTokens), 10) // 中间格式没有 max_tokens：选项 default_max_tokens（Wire）
	}
	if r.Sampling.Temperature != nil {
		e.key(top, "temperature")
		e.b = appendFloat(e.b, *r.Sampling.Temperature)
	}
	if r.Sampling.TopP != nil {
		e.key(top, "top_p")
		e.b = appendFloat(e.b, *r.Sampling.TopP)
	}
	if r.Sampling.Stop != nil {
		e.key(top, "stop_sequences")
		e.b = appendStrs(e.b, r.Sampling.Stop)
	}
	e.key(top, "stream")
	e.b = append(e.b, "true"...)
}

// outputSchema 取结构化输出的 schema。OutputFormat 可以是 schema 本身，也可以是 Responses 的
// {type: json_schema, name, strict, schema} 整个对象（codec/responses 读进来的）：这时取 schema，name、strict claude 格式没有。
func outputSchema(of json.RawMessage) json.RawMessage {
	n, err := jsonv.Parse(of)
	if err != nil || n.Kind() != jsonv.KindObject || n.Get("type").Str() != "json_schema" {
		return of
	}
	if s := n.Get("schema"); s != nil && s.Kind() == jsonv.KindObject {
		return rawOf(s)
	}
	return of
}

// thinkingParams 按设计稿 9.6 写 thinking。
func (e *reqWriter) thinkingParams(t ir.Thinking, top *obj, ents []extEntry) {
	typ := ""
	switch t.Mode {
	case ir.ThinkAdaptive:
		typ = "adaptive"
	case ir.ThinkOff:
		typ = "disabled"
	case ir.ThinkBudget:
		typ = "enabled"
		if t.Budget == -1 {
			typ = "adaptive"
			e.drop(wpath{top: atThinking, i: -1}, "rewrite", "thinking.budget", "claude 格式没有“上游自己定”，换成 adaptive")
		}
	default:
		return
	}
	e.key(top, "thinking")
	o := newObj()
	e.b = append(e.b, '{')
	e.str(&o, "type", typ)
	if typ == "enabled" {
		e.key(&o, "budget_tokens")
		e.b = strconv.AppendInt(e.b, int64(t.Budget), 10)
	}
	e.close(&o, ents, "thinking.")
}

// outputConfig 写 output_config：effort（设计稿 9.6）和结构化输出的 format。都没有时不写。
func (e *reqWriter) outputConfig(r *ir.Request, top *obj, ents []extEntry) {
	effort := string(r.Thinking.Effort)
	if effort == "" && r.OutputFormat == nil {
		return
	}
	e.key(top, "output_config")
	o := newObj()
	e.b = append(e.b, '{')
	switch effort {
	case "":
	case "minimal":
		e.str(&o, "effort", "low")
		e.drop(wpath{top: atThinkingEffort, i: -1}, "rewrite", "thinking.effort", "claude 格式没有 minimal，换成 low")
	default:
		e.str(&o, "effort", effort)
	}
	if r.OutputFormat != nil {
		e.key(&o, "format")
		f := newObj()
		e.b = append(e.b, '{')
		e.str(&f, "type", "json_schema")
		e.raw(&f, "schema", outputSchema(r.OutputFormat))
		e.close(&f, ents, "output_config.format.")
	}
	e.close(&o, ents, "output_config.")
}

var atThinkingEffort = &at{up: atThinking, name: "effort"}

// emptySchema 是没有参数的工具的 input_schema。
var emptySchema = json.RawMessage(`{"type":"object","properties":{}}`)

// tools 写工具表。web_search、opaque 工具只能从 Ext[claude] 写回；别家来的进丢弃清单。
// input_schema 照搬原文：claude 格式不用整理 schema。
func (e *reqWriter) tools(ts []ir.Tool) {
	e.b = append(e.b, '[')
	first := true
	for i := range ts {
		t := &ts[i]
		_, own := t.Ext[llm.FormatClaude]
		if t.Kind != ir.ToolFunction && !own && t.Kind != ir.ToolWebSearch {
			e.drop(wpath{top: atTools, i: i}, "delete", "tool."+string(t.Kind), "claude 格式表示不了别家的这种工具")
			continue
		}
		sep(&e.b, &first)
		x := e.objExt(t.Ext)
		o := newObj()
		e.b = append(e.b, '{')
		switch {
		case t.Kind == ir.ToolFunction:
			if typ := t.Ext[llm.FormatClaude].Shape["type"]; typ != "" {
				e.str(&o, "type", typ)
			}
			e.str(&o, "name", t.Name)
			if !t.Description.IsEmpty() {
				e.text(&o, "description", t.Description)
			}
			if t.Schema != nil {
				e.raw(&o, "input_schema", t.Schema)
			} else {
				e.raw(&o, "input_schema", emptySchema) // Anthropic 要求必填；别家来的无参数工具可能不写（照 sub2api normalizeAnthropicInputSchema）
			}
		case own:
			e.str(&o, "name", t.Name)
		default: // ToolWebSearch
			e.str(&o, "type", "web_search_20250305")
			e.str(&o, "name", t.Name)
		}
		e.end(&o, x, wpath{top: atTools, i: i})
	}
	e.b = append(e.b, ']')
}
