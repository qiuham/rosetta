// Package tokens 在本地估算一个请求的输入 token 数（count_tokens 不转发给上游时用，docs/plan-features.md 7.5）。
// 纯函数：输入是中间格式，不认识格式和厂商。分词表用 o200k（GPT 系列的分词表，CPA、sub2api 都这样估），
// 词表编进程序（github.com/tiktoken-go/tokenizer），启动时不下载。
//
// 数的东西：系统提示、消息里的文字和思考文字、工具调用的名字和参数、工具结果里的文字、工具的名字和说明和 schema。
// 图片和文件每个按 ImageTokens 算。
package tokens

import (
	"strings"
	"sync"

	"github.com/tiktoken-go/tokenizer"

	"rosetta/sdk/llm/ir"
)

// ImageTokens 是一张图片或一个文件按多少 token 算：照 Anthropic 文档“一张图约 1600 token”的上限（推断，没核实；
// 文件也按它算，没有更好的依据）。
const ImageTokens = 1600

var (
	once  sync.Once
	codec tokenizer.Codec
	cerr  error
)

// o200k 第一次用时载入词表（约 100 毫秒，推断）。
func o200k() (tokenizer.Codec, error) {
	once.Do(func() { codec, cerr = tokenizer.Get(tokenizer.O200kBase) })
	return codec, cerr
}

// Count 估算 r 的输入 token 数。分词表载入失败时返回 error（只会在程序坏了时发生）。
func Count(r *ir.Request) (int, error) {
	c, err := o200k()
	if err != nil {
		return 0, err
	}
	var b strings.Builder
	media := 0
	add := func(s string) {
		if s != "" {
			b.WriteString(s)
			b.WriteByte('\n')
		}
	}
	var blocks func(bs []ir.Block)
	blocks = func(bs []ir.Block) {
		for _, x := range bs {
			add(x.Text.String())
			if x.Media != nil {
				media++
			}
			if u := x.ToolUse; u != nil {
				add(u.Name)
				add(string(u.Input))
			}
			if t := x.ToolResult; t != nil {
				blocks(t.Content)
			}
		}
	}
	blocks(r.System)
	for _, m := range r.Messages {
		blocks(m.Blocks)
	}
	for _, t := range r.Tools {
		add(t.Name)
		add(t.Description.String())
		add(string(t.Schema))
	}
	n, err := c.Count(b.String())
	if err != nil {
		return 0, err
	}
	return n + media*ImageTokens, nil
}
