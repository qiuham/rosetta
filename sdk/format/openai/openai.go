// Package openai 是 OpenAI 接口里 Responses、Chat 两种格式共用的写法（名字暂定）。包括模型列表和工具错误前缀。
package openai

import (
	"strconv"

	"rosetta/sdk/convert"
	"rosetta/sdk/jsonw"
)

// ModelList 是 OpenAI 的 GET /v1/models 写法 {"object":"list","data":[{"id","object":"model","created","owned_by"}]}
// （CPA sdk/api/handlers/openai/openai_handlers.go 第 65 到 109 行）。created 是 Unix 秒（没拉过的写 0），owned_by 写 rosetta。
func ModelList(models []convert.Model) []byte {
	b := []byte(`{"object":"list","data":[`)
	for i, m := range models {
		if i > 0 {
			b = append(b, ',')
		}
		b = append(b, `{"id":`...)
		b = jsonw.AppendQuoted(b, m.ID)
		b = append(b, `,"object":"model","created":`...)
		var created int64
		if !m.Created.IsZero() {
			created = m.Created.Unix()
		}
		b = strconv.AppendInt(b, created, 10)
		b = append(b, `,"owned_by":"rosetta"}`...)
	}
	return append(b, `]}`...)
}
