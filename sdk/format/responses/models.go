package responses

import (
	"strings"

	"rosetta/sdk/format/openai"
	"rosetta/sdk/plugin"
)

var _ plugin.ModelLister = Client{}

// ModelList 见 plugin.ModelLister：OpenAI 的写法（openai.ModelList）。
func (Client) ModelList(models []plugin.Model) []byte { return openai.ModelList(models) }

// Match 见 plugin.ModelLister：Codex 带 originator 头（例 codex_cli_rs），或 User-Agent 以 codex 开头。
func (Client) Match(h plugin.Header) bool {
	return h.Get("Originator") != "" || strings.HasPrefix(strings.ToLower(h.Get("User-Agent")), "codex")
}
