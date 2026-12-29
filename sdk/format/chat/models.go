package chat

import (
	"rosetta/sdk/convert"
	"rosetta/sdk/format/openai"
)

var _ convert.ModelLister = Client{}

// ModelList 见 convert.ModelLister：OpenAI 的写法（openai.ModelList）。
func (Client) ModelList(models []convert.Model) []byte { return openai.ModelList(models) }

// Chat 协议本身没有识别客户端的依据，不能抢在其他客户端的明确匹配前面。
func (Client) Match(convert.Header) bool { return false }
