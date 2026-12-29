package claude

import (
	"strings"
	"time"

	"rosetta/sdk/convert"
	"rosetta/sdk/jsonw"
)

var (
	_ convert.ModelLister = Client{}
	_ convert.Operator    = Client{}
)

// Op 见 convert.Operator：…/count_tokens 是数 token（Anthropic 的 POST /v1/messages/count_tokens），别的是对话。
func (Client) Op(path string) string {
	if strings.HasSuffix(path, "/count_tokens") {
		return opCountTokens
	}
	return ""
}

// Match 见 convert.ModelLister：请求带 anthropic-version 头，或 User-Agent 以 claude-cli 开头时是 Claude 的客户端
// （CPA server_routes.go 第 641 到 646 行，docs/plan-features.md 7.6）。
func (Client) Match(h convert.Header) bool {
	return h.Get("Anthropic-Version") != "" || strings.HasPrefix(h.Get("User-Agent"), "claude-cli")
}

// ModelList 见 convert.ModelLister：Anthropic 的 GET /v1/models 写法（https://platform.claude.com/docs/en/api/models/list）：
// {"data":[{"type":"model","id","display_name","created_at"}],"has_more":false,"first_id","last_id"}。
// display_name 等于 id；分页参数不看，只回一页。
func (Client) ModelList(models []convert.Model) []byte {
	b := []byte(`{"data":[`)
	for i, m := range models {
		if i > 0 {
			b = append(b, ',')
		}
		b = append(b, `{"type":"model","id":`...)
		b = jsonw.AppendQuoted(b, m.ID)
		b = append(b, `,"display_name":`...)
		b = jsonw.AppendQuoted(b, m.ID)
		b = append(b, `,"created_at":`...)
		created := m.Created
		if created.IsZero() {
			created = time.Unix(0, 0) // 配置里直接写的模型名：没有拉到的时刻，写 1970-01-01，和 OpenAI 写法的 0 一样
		}
		b = jsonw.AppendQuoted(b, created.UTC().Format(time.RFC3339))
		b = append(b, '}')
	}
	b = append(b, `],"has_more":false,"first_id":`...)
	b = appendEnd(b, models, 0)
	b = append(b, `,"last_id":`...)
	b = appendEnd(b, models, len(models)-1)
	return append(b, '}')
}

// appendEnd 写第 i 个模型的 id；没有模型时写 null。
func appendEnd(b []byte, models []convert.Model, i int) []byte {
	if len(models) == 0 {
		return append(b, "null"...)
	}
	return jsonw.AppendQuoted(b, models[i].ID)
}
