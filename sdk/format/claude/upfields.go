package claude

import (
	"encoding/json"

	"rosetta/sdk/jsonv"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
)

// opaqueExt 把一个块的全部键放进 Ext[claude].Known（服务端工具、opaque 块是 claude 格式自己的东西，字段都算认识）。
// 重复键后面的覆盖前面的。没有键时返回 nil。
func opaqueExt(n *jsonv.Node) ir.Ext {
	var known map[string]json.RawMessage
	for i, c := 0, n.Len(); i < c; i++ {
		if known == nil {
			known = map[string]json.RawMessage{}
		}
		known[n.Key(i)] = rawOf(n.Index(i))
	}
	if known == nil {
		return nil
	}
	return ir.Ext{llm.FormatClaude: {Known: known}}
}
