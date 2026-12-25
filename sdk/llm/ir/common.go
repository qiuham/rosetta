package ir

import (
	"strings"

	"rosetta/sdk/llm"
)

// ApplySystem 按 system_prompt 选项改系统提示（设计稿 6.3）：Replace（写了就整个换掉）→ Remove → Prepend。
// r 是这次尝试的副本：要改时换新切片，不改原来的；没改的段原样留着（原文字节照搬）。
func ApplySystem(r *Request, c *llm.Common) {
	sp := &c.SystemPrompt
	if sp.Replace == "" && len(sp.Remove) == 0 && len(sp.Prepend) == 0 {
		return
	}
	sys := r.System
	if sp.Replace != "" {
		sys = []Block{{Kind: KindText, Text: S(sp.Replace)}}
	}
	if len(sp.Remove) > 0 && len(sys) > 0 {
		kept := make([]Block, 0, len(sys))
		for _, b := range sys {
			if b.Kind != KindText {
				kept = append(kept, b)
				continue
			}
			if segmentMatch(b.Text, sp.Remove) {
				continue
			}
			if !hasUnits(sp.Remove) {
				kept = append(kept, b)
				continue
			}
			text, changed, drop := removeIn(b.Text.String(), sp.Remove)
			switch {
			case drop:
			case changed:
				b.Text = S(text)
				kept = append(kept, b)
			default:
				kept = append(kept, b)
			}
		}
		sys = kept
	}
	if len(sp.Prepend) > 0 {
		out := make([]Block, 0, len(sp.Prepend)+len(sys))
		for _, t := range sp.Prepend {
			out = append(out, Block{Kind: KindText, Text: S(t)})
		}
		sys = append(out, sys...)
	}
	r.System = sys
}

// FilterSystemText 按 system_prompt.remove 处理一段系统提示文字：返回处理后的文字和是否保留。
func FilterSystemText(text string, ms []llm.Match) (string, bool) {
	if segmentMatch(S(text), ms) {
		return "", false
	}
	if !hasUnits(ms) {
		return text, true
	}
	out, _, drop := removeIn(text, ms)
	if drop {
		return "", false
	}
	return out, true
}

// segmentMatch 报告整段要不要删（按段匹配的项）。只解码要比的开头，不解码整段。
func segmentMatch(t Str, ms []llm.Match) bool {
	for _, m := range ms {
		if m.Unit != llm.UnitSegment {
			continue
		}
		if (m.Exact != "" && t.Is(m.Exact)) || (m.Prefix != "" && t.HasPrefix(m.Prefix)) {
			return true
		}
	}
	return false
}

// hasUnits 报告有没有按行、按句匹配的项（有才要解码整段）。
func hasUnits(ms []llm.Match) bool {
	for _, m := range ms {
		if m.Unit != llm.UnitSegment {
			return true
		}
	}
	return false
}

// removeIn 在一段系统提示里删匹配的块。drop：整段删掉；changed：删了段里的行或句子。
func removeIn(text string, ms []llm.Match) (out string, changed, drop bool) {
	for _, m := range ms {
		if m.Unit == llm.UnitSegment && m.Is(text) {
			return "", false, true
		}
	}
	out = text
	for _, m := range ms {
		var did bool
		switch m.Unit {
		case llm.UnitLine:
			out, did = removeLines(out, m)
		case llm.UnitSentence:
			out, did = removeSentences(out, m)
		}
		changed = changed || did
	}
	return out, changed, false
}

// removeLines 删匹配的行（行首空白不算），连行尾换行。
func removeLines(text string, m llm.Match) (string, bool) {
	var b strings.Builder
	did := false
	for rest := text; rest != ""; {
		line, tail, nl := strings.Cut(rest, "\n")
		if m.Is(strings.TrimLeft(line, " \t")) {
			did = true
		} else {
			b.WriteString(line)
			if nl {
				b.WriteByte('\n')
			}
		}
		rest = tail
	}
	if !did {
		return text, false
	}
	return b.String(), true
}

// removeSentences 删匹配的句子：句子从段首、行首或“. ”后面开始，到这一行里第一个句号为止（含句号）；
// 这一行里没有句号的不算一句。删时连前面的一个空格一起删。
func removeSentences(text string, m llm.Match) (string, bool) {
	did := false
	for i := 0; i < len(text); i++ {
		if !sentenceStart(text, i) {
			continue
		}
		end := strings.IndexAny(text[i:], ".\n")
		if end < 0 || text[i+end] != '.' {
			continue
		}
		s := text[i : i+end+1]
		if !m.Is(s) {
			continue
		}
		from := i
		if from > 0 && text[from-1] == ' ' {
			from--
		}
		text = text[:from] + text[i+end+1:]
		did = true
		i = from - 1
	}
	return text, did
}

// sentenceStart 报告 text[i] 是不是一句的开头：段首、换行后，或“. ”后面（不是空格本身）。
func sentenceStart(text string, i int) bool {
	switch {
	case text[i] == ' ' || text[i] == '\n':
		return false
	case i == 0, text[i-1] == '\n':
		return true
	}
	return i >= 2 && text[i-1] == ' ' && text[i-2] == '.'
}

// billingPrefix 是 Claude Code 的 billing 块的开头；cc_entrypoint=cli 是交互式（Claude Code 2.1.358 样本）。
const billingPrefix = "x-anthropic-billing-header:"

// Interactive 报告客户端是交互式的（11-24 用户定：照官方组装的形状跟着客户端的实际模式走）。r 是客户端请求的中间值
// （还没按 system_prompt 删 billing 块），entry 是入口格式，originator 是客户端请求的 originator 头，tui 是交互式 Codex 的
// originator（例：codex-tui）：
//   - Claude 入口：系统提示里 Claude Code 的 billing 块写 cc_entrypoint=cli 是交互式；sdk-cli（claude -p）和别的客户端不是。
//   - Responses 入口：originator 是 tui（真的交互式 Codex 指向网关）才是；codex_exec、别的值、没有这个头不是。
func Interactive(r *Request, entry llm.Format, originator, tui string) bool {
	switch entry {
	case llm.FormatClaude:
		for _, b := range r.System {
			if b.Kind != KindText {
				continue
			}
			if b.Text.HasPrefix(billingPrefix) {
				return strings.Contains(b.Text.String(), " cc_entrypoint=cli;")
			}
		}
	case llm.FormatResponses:
		return tui != "" && originator == tui
	}
	return false
}

// ApplyParams 按 params 选项补客户端没给的参数：max_tokens、temperature、top_p。r 是这次尝试的副本。
func ApplyParams(r *Request, c *llm.Common) {
	for k, v := range c.Params {
		switch k {
		case llm.ParamMaxTokens.Name:
			if r.MaxTokens == 0 {
				r.MaxTokens = int(v)
			}
		case llm.ParamTemperature.Name:
			if r.Sampling.Temperature == nil {
				x := v
				r.Sampling.Temperature = &x
			}
		case llm.ParamTopP.Name:
			if r.Sampling.TopP == nil {
				x := v
				r.Sampling.TopP = &x
			}
		}
	}
}

// StripThinking 删掉全部思考块（重试标记 strip_thinking）。别家的签名都挂在思考块上，跟着一起没了。
// r 是这次尝试的副本，消息切片要换新的，不能改中间值。各上游转换器共用（11-26 从 anthropic、codex 并成一处）。
func StripThinking(r *Request) {
	msgs := make([]Message, len(r.Messages))
	copy(msgs, r.Messages)
	for i, m := range msgs {
		kept := make([]Block, 0, len(m.Blocks))
		for _, b := range m.Blocks {
			if b.Kind != KindThinking {
				kept = append(kept, b)
			}
		}
		msgs[i].Blocks = kept
	}
	r.Messages = msgs
}
