package chat

import (
	"rosetta/sdk/format/openai"
	"rosetta/sdk/plugin"
)

var _ plugin.ModelLister = Client{}

// ModelList 见 plugin.ModelLister：OpenAI 的写法（openai.ModelList）。
func (Client) ModelList(models []plugin.Model) []byte { return openai.ModelList(models) }

// Match 见 plugin.ModelLister：chat 是 OpenAI 兼容的通用写法，谁发的都认（排在认得出客户端的插件后面）。
func (Client) Match(plugin.Header) bool { return true }
