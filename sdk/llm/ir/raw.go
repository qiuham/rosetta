package ir

import (
	"maps"
	"slices"
	"strconv"

	"rosetta/sdk/convert"
	"rosetta/sdk/jsonv"
	"rosetta/sdk/llm"
)

// 同格式直通时在请求原文上做选项（和 Prepare 对应：Prepare 改中间值，这里改原文）。只改选项管的字段，别的字段
// （例：store、stream、previous_response_id、各项的 id、不认识的字段）留原字节。三种格式的差别由 RawFormat 给出。

// PassOptions 是同格式直通时要在请求原文上做的事；零值是什么都不做。
type PassOptions struct {
	Model         string             // 换成的模型名（llm.PassModel）；空表示不换
	SystemPrompt  llm.SystemPrompt   // 改系统提示
	Params        map[string]float64 // 客户端没写时补的参数（选项 params）；数 token 的接口不收，不要传
	StripThinking bool               // 删思考块
}

// PassOptionsOf 取这次尝试的 PassOptions。body 是请求原文。
func PassOptionsOf(c *llm.Common, a *convert.Attempt, body []byte) PassOptions {
	return PassOptions{Model: llm.PassModel(a, c, body), SystemPrompt: c.SystemPrompt, Params: c.Params,
		StripThinking: slices.Contains(a.Marks, llm.MarkStripThinking)}
}

// RawFormat 是一种格式的原文改法。各函数没有要改的就返回 n 本身。
type RawFormat struct {
	// System 按 system_prompt 改系统提示（Replace → Remove → Prepend）。原文的写法改不了时返回错误（回客户端 400）。
	System func(n *jsonv.Node, sp *llm.SystemPrompt) (*jsonv.Node, error)
	// StripThinking 删全部思考。
	StripThinking func(n *jsonv.Node) *jsonv.Node
	// ParamKeys 是选项 params 的参数名在这种格式里的顶层键：补的时候写第一个，任何一个客户端写了就不补。没列的参数同名。
	ParamKeys map[string][]string
}

// Pass 在请求原文上做 o。没有要改的返回 raw 本身；只换模型名时别的字节不动。原文不是 JSON 对象时不改（上游回错）。
func (f RawFormat) Pass(raw []byte, o PassOptions) ([]byte, error) {
	body := raw
	if o.Model != "" {
		body = llm.SetBodyModel(body, o.Model)
	}
	if o.SystemPrompt.IsZero() && len(o.Params) == 0 && !o.StripThinking {
		return body, nil
	}
	src, err := jsonv.Parse(body)
	if err != nil || src.Kind() != jsonv.KindObject {
		return body, nil
	}
	n := src
	if !o.SystemPrompt.IsZero() {
		if n, err = f.System(n, &o.SystemPrompt); err != nil {
			return nil, err
		}
	}
	n = f.fillParams(n, o.Params)
	if o.StripThinking {
		n = f.StripThinking(n)
	}
	if n == src {
		return body, nil
	}
	return n.Encode(make([]byte, 0, len(body)+1024)), nil
}

func (f RawFormat) fillParams(n *jsonv.Node, params map[string]float64) *jsonv.Node {
	for _, p := range slices.Sorted(maps.Keys(params)) {
		keys := f.ParamKeys[p]
		if len(keys) == 0 {
			keys = []string{p}
		}
		if slices.ContainsFunc(keys, func(k string) bool { return !IsNullRaw(n.Get(k)) }) {
			continue
		}
		n = n.SetKey(keys[0], jsonv.NewNumber(strconv.FormatFloat(params[p], 'f', -1, 64)))
	}
	return n
}

// IsNullRaw 报告没有这个值或它是 null。
func IsNullRaw(v *jsonv.Node) bool { return v == nil || v.Kind() == jsonv.KindNull }

// TextPartRaw 是一个文字部分：{"type":typ,"text":text}。
func TextPartRaw(typ, text string) *jsonv.Node {
	return jsonv.NewObject([]string{"type", "text"}, []*jsonv.Node{jsonv.NewString(typ), jsonv.NewString(text)})
}

// FilterSystemRaw 按 system_prompt.remove 改一处系统提示的原文 v：字符串是一段，数组里每个文字部分是一段，别的部分不动。
// 没有要删的返回 v 本身；删得什么都不剩时返回 nil。
func FilterSystemRaw(v *jsonv.Node, ms []llm.Match) *jsonv.Node {
	if v == nil || len(ms) == 0 {
		return v
	}
	switch v.Kind() {
	case jsonv.KindString:
		return filterText(v, ms)
	case jsonv.KindArray:
	default:
		return v
	}
	kept := make([]*jsonv.Node, 0, v.Len())
	changed := false
	for i := range v.Len() {
		p := v.Index(i)
		if t := textOfPart(p); t != nil {
			switch out := filterText(t, ms); out {
			case t:
			case nil:
				changed = true
				continue
			default:
				p, changed = p.SetKey("text", out), true
			}
		}
		kept = append(kept, p)
	}
	switch {
	case !changed:
		return v
	case len(kept) == 0:
		return nil
	}
	return jsonv.NewArray(kept)
}

// textOfPart 是文字部分的 text 节点；不是文字部分时是 nil。
func textOfPart(p *jsonv.Node) *jsonv.Node {
	if p.Kind() != jsonv.KindObject {
		return nil
	}
	switch jsonv.StrField(p, "type") {
	case "", "text", "input_text", "output_text":
		if t := p.Get("text"); t != nil && t.Kind() == jsonv.KindString {
			return t
		}
	}
	return nil
}

// filterText 处理一段文字：没变返回 t 本身，删光返回 nil。
func filterText(t *jsonv.Node, ms []llm.Match) *jsonv.Node {
	text := t.Str()
	switch out, keep := FilterSystemText(text, ms); {
	case out == text && keep:
		return t
	case !keep || out == "":
		return nil
	default:
		return jsonv.NewString(out)
	}
}
