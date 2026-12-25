package schema

import (
	"bytes"
	"encoding/json"

	"rosetta/sdk/jsonv"
)

// EmptyParameters 是没有参数的工具用的函数参数 schema。
var EmptyParameters = json.RawMessage(`{"type":"object","properties":{}}`)

var parameters = NewCache()

// FunctionParameters 整理 OpenAI 风格的函数工具 parameters（Chat、Responses 共用的基础写法）：
//   - 空的、null、不是 JSON 对象 -> {"type":"object","properties":{}}；
//   - type 是 object 而缺 properties（或 null）-> 补空的 properties；
//   - 其它原样保留，不删 $schema、$defs 或合法约束；需要改时保留客户端的键顺序。
//
// 结果按原文缓存。Codex 后端额外不收的字段由需要的地方另做清理，不放在这里。
func FunctionParameters(raw json.RawMessage) json.RawMessage {
	t := bytes.TrimSpace(raw)
	if len(t) == 0 || bytes.Equal(t, []byte("null")) {
		return EmptyParameters
	}
	return parameters.Do(t, normalizeFunctionParameters)
}

func normalizeFunctionParameters(raw []byte) ([]byte, bool) {
	root, err := jsonv.Parse(raw)
	if err != nil || root.Kind() != jsonv.KindObject {
		return EmptyParameters, false
	}
	next := FunctionParametersTree(root)
	if next == root {
		return nil, true
	}
	return next.AppendCompact(make([]byte, 0, len(raw)+16)), false
}

// FunctionParametersTree 对已经解析的 schema 对象应用基础整理：type 是 object（或含 object 的联合）
// 而缺 properties（或为 null）时补空的 properties；其它原样返回。返回新树（没改时返回同一个节点）。
func FunctionParametersTree(root *jsonv.Node) *jsonv.Node {
	if root == nil || root.Kind() != jsonv.KindObject {
		return root
	}
	typ := root.Get("type")
	if typ == nil || !isObjectType(typ) {
		return root
	}
	if p := root.Get("properties"); p != nil && p.Kind() != jsonv.KindNull {
		return root
	}
	return root.SetKey("properties", jsonv.NewObject(nil, nil))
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
