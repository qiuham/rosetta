package responses

import (
	"errors"
	"strings"

	"rosetta/sdk/jsonv"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
)

// PassOptions 是同格式直通时在请求原文上做的事；不配置时 PassRequest 返回原字节。
type PassOptions = ir.PassOptions

// rawFormat 是 Responses 请求原文的改法。
var rawFormat = ir.RawFormat{System: systemRaw, StripThinking: stripThinkingRaw,
	ParamKeys: map[string][]string{llm.ParamMaxTokens.Name: {"max_output_tokens"}}}

// PassRequest 把一条 Responses 请求原文按同格式直通处理：换模型名、system_prompt、params、strip_thinking，别的字段
// （store、stream、previous_response_id 等）不动；无配置时零解析返回原字节。
func (Codec) PassRequest(raw []byte, opts PassOptions) ([]byte, ir.Dropped, error) {
	body, err := rawFormat.Pass(raw, opts)
	return body, nil, err
}

// itemTypeRaw 是输入项的种类；简写的消息项不带 type。
func itemTypeRaw(it *jsonv.Node) string {
	if t := jsonv.StrField(it, "type"); t != "" || it.Get("role") == nil {
		return t
	}
	return "message"
}

// systemRaw 改系统提示：instructions 和 input 开头的 system、developer 消息（和入口解码认的一样，对话中途的不算）。
// 替换、加的内容写进 instructions。
func systemRaw(n *jsonv.Node, sp *llm.SystemPrompt) (*jsonv.Node, error) {
	old := n.Get("instructions")
	if !ir.IsNullRaw(old) && old.Kind() != jsonv.KindString {
		return nil, errors.New("请求.instructions 应该是字符串")
	}
	n = leadingRaw(n, sp)
	ins := old
	if sp.Replace != "" {
		ins = jsonv.NewString(sp.Replace)
	}
	ins = ir.FilterSystemRaw(ins, sp.Remove)
	if len(sp.Prepend) > 0 {
		s := strings.Join(sp.Prepend, "\n\n")
		if !ir.IsNullRaw(ins) && ins.Str() != "" {
			s += "\n\n" + ins.Str()
		}
		ins = jsonv.NewString(s)
	}
	switch ins {
	case old:
		return n, nil
	case nil:
		return n.DelKey("instructions"), nil
	}
	return n.SetKey("instructions", ins), nil
}

// leadingRaw 改 input 开头的 system、developer 消息：替换时全删，否则按 remove 删；删空的消息整条删掉。
func leadingRaw(n *jsonv.Node, sp *llm.SystemPrompt) *jsonv.Node {
	input := n.Get("input")
	if input == nil || input.Kind() != jsonv.KindArray {
		return n
	}
	var drop []int
	set := map[int]*jsonv.Node{}
	for i := range input.Len() {
		it := input.Index(i)
		if r := jsonv.StrField(it, "role"); itemTypeRaw(it) != "message" || (r != "system" && r != "developer") {
			break
		}
		if sp.Replace != "" {
			drop = append(drop, i)
			continue
		}
		c := it.Get("content")
		switch out := ir.FilterSystemRaw(c, sp.Remove); out {
		case c:
		case nil:
			drop = append(drop, i)
		default:
			set[i] = it.SetKey("content", out)
		}
	}
	if len(drop) == 0 && len(set) == 0 {
		return n
	}
	return n.SetKey("input", input.SetIndexes(set).RemoveIndexes(drop))
}

// stripThinkingRaw 只删 reasoning 项，保留消息、工具调用及引用的标识。
func stripThinkingRaw(n *jsonv.Node) *jsonv.Node {
	input := n.Get("input")
	if input == nil || input.Kind() != jsonv.KindArray {
		return n
	}
	var drop []int
	for i := range input.Len() {
		if itemTypeRaw(input.Index(i)) == "reasoning" {
			drop = append(drop, i)
		}
	}
	if len(drop) == 0 {
		return n
	}
	return n.SetKey("input", input.RemoveIndexes(drop))
}
