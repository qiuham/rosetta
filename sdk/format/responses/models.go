package responses

import (
	"strings"

	"rosetta/sdk/convert"
	"rosetta/sdk/format/openai"
)

var _ convert.ModelLister = Client{}

// ModelList 见 convert.ModelLister：OpenAI 的写法（openai.ModelList）。
func (Client) ModelList(models []convert.Model) []byte { return openai.ModelList(models) }

// Match 见 convert.ModelLister：Codex 带 originator 头（例 codex_cli_rs），或 User-Agent 以 codex 开头。
func (Client) Match(h convert.Header) bool {
	return h.Get("Originator") != "" || strings.HasPrefix(strings.ToLower(h.Get("User-Agent")), "codex")
}
