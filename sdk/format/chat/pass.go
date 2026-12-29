package chat

import (
	"errors"
	"strings"

	"rosetta/sdk/jsonv"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
)

// PassOptions 是同格式直通时在请求原文上做的事；不配置时 PassRequest 返回原字节。
type PassOptions = ir.PassOptions

// rawFormat 是 chat 请求原文的改法。
var rawFormat = ir.RawFormat{System: systemRaw, StripThinking: stripThinkingRaw,
	ParamKeys: map[string][]string{llm.ParamMaxTokens.Name: {"max_tokens", "max_completion_tokens"}}}

// PassRequest 把一条 chat 请求原文按同格式直通处理：换模型名、system_prompt、params、strip_thinking，别的字段不动；
// 无配置时零解析返回原字节。
func (Codec) PassRequest(raw []byte, opts PassOptions) ([]byte, ir.Dropped, error) {
	body, err := rawFormat.Pass(raw, opts)
	return body, nil, err
}

// isSystemRaw 报告消息是系统提示（system、developer）。
func isSystemRaw(m *jsonv.Node) bool {
	r := jsonv.StrField(m, "role")
	return r == "system" || r == "developer"
}

// systemRaw 改开头的 system、developer 消息（和入口解码认的系统提示一样，对话中途的不算）。加的内容并进第一条
// （有的上游只收一条系统消息），没有就新开一条 system。
func systemRaw(n *jsonv.Node, sp *llm.SystemPrompt) (*jsonv.Node, error) {
	msgs := n.Get("messages")
	if msgs == nil || msgs.Kind() != jsonv.KindArray {
		return nil, errors.New("请求.messages 应该是数组")
	}
	var sys []*jsonv.Node
	for i := 0; i < msgs.Len() && isSystemRaw(msgs.Index(i)); i++ {
		c := msgs.Index(i).Get("content")
		if !ir.IsNullRaw(c) && c.Kind() != jsonv.KindString && c.Kind() != jsonv.KindArray {
			return nil, errors.New("系统消息的 content 应该是字符串或数组")
		}
		sys = append(sys, msgs.Index(i))
	}
	lead := len(sys)
	changed := false
	if sp.Replace != "" {
		m := newSystem()
		if lead > 0 {
			m = sys[0]
		}
		sys, changed = []*jsonv.Node{m.SetKey("content", jsonv.NewString(sp.Replace))}, true
	}
	kept := make([]*jsonv.Node, 0, len(sys)+1)
	for _, m := range sys {
		c := m.Get("content")
		out := ir.FilterSystemRaw(c, sp.Remove)
		if out != c {
			changed = true
			if out == nil {
				continue
			}
			m = m.SetKey("content", out)
		}
		kept = append(kept, m)
	}
	if len(sp.Prepend) > 0 {
		changed = true
		if len(kept) == 0 {
			kept = append(kept, newSystem())
		}
		kept[0] = kept[0].SetKey("content", prependRaw(kept[0].Get("content"), sp.Prepend))
	}
	if !changed {
		return n, nil
	}
	for i := lead; i < msgs.Len(); i++ {
		kept = append(kept, msgs.Index(i))
	}
	return n.SetKey("messages", jsonv.NewArray(kept)), nil
}

func newSystem() *jsonv.Node {
	return jsonv.NewObject([]string{"role"}, []*jsonv.Node{jsonv.NewString("system")})
}

// prependRaw 在 content 前面加几段：数组时每段一个文字部分，否则用空行连成一个字符串。
func prependRaw(c *jsonv.Node, texts []string) *jsonv.Node {
	if c != nil && c.Kind() == jsonv.KindArray {
		parts := make([]*jsonv.Node, 0, len(texts))
		for _, t := range texts {
			parts = append(parts, ir.TextPartRaw("text", t))
		}
		return c.InsertAt(0, parts...)
	}
	s := strings.Join(texts, "\n\n")
	if c != nil && c.Kind() == jsonv.KindString && c.Str() != "" {
		s += "\n\n" + c.Str()
	}
	return jsonv.NewString(s)
}

// stripThinkingRaw 删掉 assistant 消息的 reasoning_content、reasoning；删完只剩 role、name 的消息整条删掉。
func stripThinkingRaw(n *jsonv.Node) *jsonv.Node {
	msgs := n.Get("messages")
	if msgs == nil || msgs.Kind() != jsonv.KindArray {
		return n
	}
	out := make([]*jsonv.Node, 0, msgs.Len())
	changed := false
	for i := range msgs.Len() {
		m := msgs.Index(i)
		if jsonv.StrField(m, "role") == "assistant" {
			if s := m.DelKey("reasoning_content").DelKey("reasoning"); s != m {
				changed = true
				if emptyAssistant(s) {
					continue
				}
				m = s
			}
		}
		out = append(out, m)
	}
	if !changed {
		return n
	}
	return n.SetKey("messages", jsonv.NewArray(out))
}

func emptyAssistant(m *jsonv.Node) bool {
	for i := range m.Len() {
		v := m.Index(i)
		switch k := m.Key(i); {
		case k == "role", k == "name", v.Kind() == jsonv.KindNull:
		case v.Kind() == jsonv.KindString && v.Str() == "", v.Kind() == jsonv.KindArray && v.Len() == 0:
		default:
			return false
		}
	}
	return true
}
