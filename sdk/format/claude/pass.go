package claude

import (
	"errors"

	"rosetta/sdk/jsonv"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
)

// PassOptions 是同格式直通时在请求原文上做的事；不配置时 PassRequest 返回原字节。
type PassOptions = ir.PassOptions

// rawFormat 是 Claude 请求原文的改法。params 的参数名和顶层键相同。
var rawFormat = ir.RawFormat{System: systemRaw, StripThinking: stripThinkingRaw}

// PassRequest 把一条 Claude 请求原文按同格式直通处理：换模型名、system_prompt、params、strip_thinking，别的字段不动；
// 无配置时零解析返回原字节。
func (Codec) PassRequest(raw []byte, opts PassOptions) ([]byte, ir.Dropped, error) {
	body, err := rawFormat.Pass(raw, opts)
	return body, nil, err
}

// systemRaw 改 system：字符串，或文字块的数组（没改的块照原样，cache_control 留着）。
func systemRaw(n *jsonv.Node, sp *llm.SystemPrompt) (*jsonv.Node, error) {
	old := n.Get("system")
	if !ir.IsNullRaw(old) && old.Kind() != jsonv.KindString && old.Kind() != jsonv.KindArray {
		return nil, errors.New("请求.system 应该是字符串或数组")
	}
	sys := old
	if sp.Replace != "" {
		if old != nil && old.Kind() == jsonv.KindString {
			sys = jsonv.NewString(sp.Replace)
		} else {
			sys = jsonv.NewArray([]*jsonv.Node{ir.TextPartRaw("text", sp.Replace)})
		}
	}
	sys = ir.FilterSystemRaw(sys, sp.Remove)
	if len(sp.Prepend) > 0 {
		blocks := make([]*jsonv.Node, 0, len(sp.Prepend)+4)
		for _, t := range sp.Prepend {
			blocks = append(blocks, ir.TextPartRaw("text", t))
		}
		switch {
		case sys == nil:
		case sys.Kind() == jsonv.KindString:
			if sys.Str() != "" {
				blocks = append(blocks, ir.TextPartRaw("text", sys.Str()))
			}
		case sys.Kind() == jsonv.KindArray:
			for i := range sys.Len() {
				blocks = append(blocks, sys.Index(i))
			}
		}
		sys = jsonv.NewArray(blocks)
	}
	switch sys {
	case old:
		return n, nil
	case nil:
		return n.DelKey("system"), nil
	}
	return n.SetKey("system", sys), nil
}

// stripThinkingRaw 删掉消息内容里的 thinking、redacted_thinking 块；只有思考的消息整条删掉（上游不收空的 content）。
func stripThinkingRaw(n *jsonv.Node) *jsonv.Node {
	msgs := n.Get("messages")
	if msgs == nil || msgs.Kind() != jsonv.KindArray {
		return n
	}
	out := make([]*jsonv.Node, 0, msgs.Len())
	changed := false
	for i := range msgs.Len() {
		m := msgs.Index(i)
		c := m.Get("content")
		if c == nil || c.Kind() != jsonv.KindArray {
			out = append(out, m)
			continue
		}
		var idx []int
		for j := range c.Len() {
			if t := jsonv.StrField(c.Index(j), "type"); t == "thinking" || t == "redacted_thinking" {
				idx = append(idx, j)
			}
		}
		if len(idx) > 0 {
			changed = true
			if len(idx) == c.Len() {
				continue
			}
			m = m.SetKey("content", c.RemoveIndexes(idx))
		}
		out = append(out, m)
	}
	if !changed {
		return n
	}
	return n.SetKey("messages", jsonv.NewArray(out))
}
