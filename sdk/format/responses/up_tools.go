package responses

import (
	"bytes"
	"encoding/json"

	"rosetta/sdk/jsonv"
	"rosetta/sdk/jsonw"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/llm/schema"
)

// tools 写 tools、tool_choice、parallel_tool_calls。
// 函数工具写成 {"type":"function","name","description"（空的不写）,"strict":<bool>,"parameters"}；
// 客户端显式 strict 原样写，没有写 false（Responses 省略 strict 会向严格模式规范化，会改变非严格工具语义）。
// 原生 web_search / web_search_preview 定义从 Ext[responses] 原样写回。
func (e *Encoder) tools() {
	n := 0
	for i, t := range e.Req.Tools {
		path := At("tools", i)
		if t.Kind == ir.ToolOpaque && OwnOpaque(t.Ext) || t.Kind == ir.ToolWebSearch && nativeWebSearch(t) {
			n = e.toolSep(n)
			e.B = AppendOpaque(e.B, t.Ext[e.Format()].Known)
			continue
		}
		if t.Kind != ir.ToolFunction {
			e.Drop(path.String(), "delete", "tool."+string(t.Kind), "responses 格式不认识这种工具")
			continue
		}
		e.dropToolExt(path, t)
		n = e.toolSep(n)
		e.B = append(e.B, `{"type":"function"`...)
		e.B = AppendStr(e.B, "name", e.ToolName(t.Name))
		if !t.Description.IsEmpty() {
			e.B = AppendKey(e.B, false, "description")
			e.B = t.Description.AppendJSON(e.B)
		}
		e.B = append(e.B, `,"strict":`...)
		e.B = AppendBool(e.B, toolStrict(t))
		e.B = append(e.B, `,"parameters":`...)
		e.B = append(e.B, functionParameters(t.Schema)...)
		e.B = append(e.B, '}')
	}
	if n > 0 {
		e.B = append(e.B, ']')
		e.writeToolChoice()
	}
	if e.Req.ParallelTools != nil {
		e.B = append(e.B, `,"parallel_tool_calls":`...)
		e.B = AppendBool(e.B, *e.Req.ParallelTools)
	}
}

// dropToolExt 记工具上未使用的别家扩展丢弃。Claude/Chat 的 strict 已经写进 Responses 工具，不记丢弃。
func (e *Encoder) dropToolExt(path Loc, t ir.Tool) {
	consumed := false
	for _, f := range []llm.Format{llm.FormatClaude, llm.FormatChat} {
		if len(bytes.TrimSpace(t.Ext[f].Known["strict"])) > 0 {
			consumed = true
		}
	}
	if !consumed {
		e.DropExt(path, t.Ext)
		return
	}
	x := make(ir.Ext, len(t.Ext))
	for f, d := range t.Ext {
		if f == llm.FormatClaude || f == llm.FormatChat {
			if len(d.Known["strict"]) > 0 {
				k := make(map[string]json.RawMessage, len(d.Known))
				for kk, v := range d.Known {
					if kk != "strict" {
						k[kk] = v
					}
				}
				d.Known = k
			}
		}
		x[f] = d
	}
	e.DropExt(path, x)
}

// nativeWebSearch 报告 ToolWebSearch 是不是 Responses 原生定义（Ext[responses] 里 type 是 web_search 或 web_search_preview）。
func nativeWebSearch(t ir.Tool) bool {
	typ := KnownString(t.Ext[llm.FormatResponses].Known, "type")
	return typ == "web_search" || typ == "web_search_preview"
}

// toolStrict 取工具显式写的 strict（原生 Responses 或 Claude/Chat 显式值）；没写一律 false。
func toolStrict(t ir.Tool) bool {
	for _, f := range []llm.Format{llm.FormatResponses, llm.FormatClaude, llm.FormatChat} {
		raw := bytes.TrimSpace(t.Ext[f].Known["strict"])
		if len(raw) == 0 {
			continue
		}
		var b bool
		if json.Unmarshal(raw, &b) == nil {
			return b
		}
	}
	return false
}

// writeToolChoice 写 tool_choice：客户端给了才写。
// 原生对象（如指定 web_search_preview）从 Ext[responses] 原样写回；IR 语义选择按 ToolChoice 换算。
func (e *Encoder) writeToolChoice() {
	e.wroteToolChoice = true
	if e.Req.ToolChoice.Mode == "" {
		if raw := e.Req.Ext[e.Format()].Known["tool_choice"]; len(bytes.TrimSpace(raw)) > 0 {
			e.B = AppendKey(e.B, false, "tool_choice")
			e.B = AppendCompact(e.B, raw)
		}
		return
	}
	if !e.toolChoiceVisible() {
		e.Drop("tool_choice", "delete", "tool_choice", "指定的工具不在工具表里")
		return
	}
	e.B = AppendKey(e.B, false, "tool_choice")
	e.B = e.ToolChoice(e.B)
}

// toolChoiceVisible 说 tool_choice 指定的工具在能发给 Responses 的工具表里。
func (e *Encoder) toolChoiceVisible() bool {
	tc := e.Req.ToolChoice
	if tc.Mode != "tool" {
		return true
	}
	if tc.Name == "" {
		return false
	}
	for i := range e.Req.Tools {
		t := &e.Req.Tools[i]
		if t.Kind == ir.ToolFunction && t.Name == tc.Name {
			return true
		}
	}
	return false
}

// toolSep 写第 n 个工具前的分隔（第一个写 ,"tools":[），返回 n+1。
func (e *Encoder) toolSep(n int) int {
	if n == 0 {
		e.B = append(e.B, `,"tools":[`...)
	} else {
		e.B = append(e.B, ',')
	}
	return n + 1
}

// ToolChoice 照 CPA convertClaudeToolChoiceToCodex：auto → "auto"，any → "required"，none → "none"，
// 指定工具 → {"name":短名,"type":"function"}（键按名字排，和改写前一样）。
func (e *Encoder) ToolChoice(dst []byte) []byte {
	tc := e.Req.ToolChoice
	switch tc.Mode {
	case "any":
		return append(dst, `"required"`...)
	case "none":
		return append(dst, `"none"`...)
	case "tool":
		if tc.Name != "" {
			dst = append(dst, `{"name":`...)
			dst = jsonw.AppendQuoted(dst, e.ToolName(tc.Name))
			return append(dst, `,"type":"function"}`...)
		}
	}
	return append(dst, `"auto"`...)
}

// respSchemas 是工具 schema 基础整理结果的缓存。
var respSchemas = schema.NewCache()

// functionParameters 整理函数工具 parameters：走共享 schema.FunctionParameters 的基础规则，
// 顶层缺 type 时补 object（保留现有通用 Responses 行为）。不删任何合法 JSON Schema 约束。
func functionParameters(raw json.RawMessage) json.RawMessage {
	t := bytes.TrimSpace(raw)
	if len(t) == 0 || bytes.Equal(t, []byte("null")) || t[0] != '{' {
		return schema.EmptyParameters
	}
	return respSchemas.Do(t, normalizeFunctionParameters)
}

func normalizeFunctionParameters(raw []byte) ([]byte, bool) {
	root, err := jsonv.Parse(raw)
	if err != nil || root.Kind() != jsonv.KindObject {
		return schema.EmptyParameters, false
	}
	if topOK(root) && root.IsCompact() {
		return nil, true
	}
	if t := root.Get("type"); t == nil || t.Kind() == jsonv.KindNull || (t.Kind() == jsonv.KindString && t.Str() == "") {
		root = root.SetKey("type", jsonv.NewString("object"))
	}
	root = schema.FunctionParametersTree(root)
	out := root.AppendCompact(make([]byte, 0, len(raw)+16))
	if bytes.Equal(out, raw) {
		return nil, true
	}
	return out, false
}

// topOK 报告顶层不用补：有 type（不是 null、空串）；type 含 object 时有 properties（不是 null）。
func topOK(root *jsonv.Node) bool {
	t := root.Get("type")
	if t == nil || t.Kind() == jsonv.KindNull || (t.Kind() == jsonv.KindString && t.Str() == "") {
		return false
	}
	if !isObjectType(t) {
		return true
	}
	p := root.Get("properties")
	return p != nil && p.Kind() != jsonv.KindNull
}

func isObjectType(t *jsonv.Node) bool {
	switch t.Kind() {
	case jsonv.KindString:
		return t.Str() == "object"
	case jsonv.KindArray:
		for i := range t.Len() {
			if x := t.Index(i); x.Kind() == jsonv.KindString && x.Str() == "object" {
				return true
			}
		}
	}
	return false
}
