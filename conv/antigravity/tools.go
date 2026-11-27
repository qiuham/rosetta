package antigravity

import (
	"rosetta/sdk/jsonw"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/llm/schema"
)

// tools 写 "tools":[{"functionDeclarations":[{"name","description"?,"parameters"}…]}]：全部函数工具放进一个对象。
// 不是函数的工具（opaque）进丢弃清单；网页搜索工具在 encodeRequest 开头就报错了。
// parameters 是 llm/schema 清洗过的 schema（Claude 模型的多支 anyOf 只留一支）。
func (e *encoder) tools() {
	n := 0
	for i, t := range e.req.Tools {
		path := at("tools", i)
		if t.Kind != ir.ToolFunction {
			e.drop(path.String(), "delete", "tool."+string(t.Kind), "antigravity 格式不认识这种工具")
			continue
		}
		e.dropExt(path, t.Ext)
		if n == 0 {
			e.b = append(e.b, `,"tools":[{"functionDeclarations":[`...)
		} else {
			e.b = append(e.b, ',')
		}
		n++
		e.b = append(e.b, `{"name":`...)
		e.b = jsonw.AppendQuoted(e.b, e.toolName(t.Name))
		if !t.Description.IsEmpty() {
			e.b = append(e.b, `,"description":`...)
			e.b = t.Description.AppendJSON(e.b)
		}
		e.b = append(e.b, `,"parameters":`...)
		e.b = append(e.b, schema.Gemini(t.Schema, e.claude)...)
		e.b = append(e.b, '}')
	}
	if n > 0 {
		e.b = append(e.b, ']', '}', ']')
	}
}
