package responses

import (
	"rosetta/sdk/jsonv"
	"rosetta/sdk/llm/ir"
)

// terminal 处理 response.completed、response.incomplete：
//  1. 没结束的项全部收尾（排队的补发）。
//  2. response.output 里有、流里没见过的 function_call 补出来（照 CPA appendCodexFunctionCallsFromTerminal）。
//  3. 发 message_delta（停止原因、用量）和 message_stop。
//
// 没有任何输出的 response.incomplete 不发结束事件，Finish 报“流不完整”。
func (d *Decoder) terminal(w *wireEvent) {
	d.flushAll()
	resp := w.response()
	if resp == nil {
		resp = &wireResponse{}
	}
	d.missingCalls(resp.output)
	incomplete := w.Type == "response.incomplete" || resp.Status == "incomplete"
	if incomplete && d.next == 0 && resp.outputLen() == 0 {
		return
	}
	d.messageStart(resp.ID, resp.Model, resp.Created)
	d.emit(
		ir.Event{Kind: ir.EvMessageDelta, Stop: d.stopReason(incomplete, resp), Usage: usageOf(resp.Usage)},
		ir.Event{Kind: ir.EvMessageStop},
	)
	d.done = true
}

func (d *Decoder) missingCalls(output *jsonv.Node) {
	for i := range output.Len() {
		n := output.Index(i)
		if n.Kind() != jsonv.KindObject || StrField(n, "type") != "function_call" {
			continue
		}
		var x wireItem
		readItem(n, &x)
		if x.Name == "" || d.calls[x.CallID] {
			continue
		}
		it := &item{typ: "function_call"}
		it.learn(&x)
		it.setArgs(x.Arguments)
		d.startCall(it)
		d.flushArgs(it)
		d.closeItem(it)
	}
}

// stopReason 照设计稿 9.4 的对照表：
//
//	incomplete + max_output_tokens → max_tokens
//	incomplete + content_filter    → refusal
//	incomplete + 别的原因          → other
//	completed，发过工具调用        → tool_use
//	completed                      → end_turn
func (d *Decoder) stopReason(incomplete bool, resp *wireResponse) ir.StopReason {
	if incomplete {
		switch resp.Incomplete {
		case "max_output_tokens":
			return ir.StopMaxTokens
		case "content_filter":
			return ir.StopRefusal
		}
		return ir.StopOther
	}
	if d.toolUsed {
		return ir.StopToolUse
	}
	return ir.StopEndTurn
}

// usageOf 换成中间格式的用量口径（设计稿 9.4）：Input 不含缓存读，Output 含推理。
func usageOf(u *wireUsage) *ir.Usage {
	if u == nil {
		return nil
	}
	cached := u.CachedTokens
	in := u.InputTokens - cached
	if in < 0 {
		in = 0
	}
	return &ir.Usage{
		Input:     in,
		CacheRead: cached,
		Output:    u.OutputTokens,
		Reasoning: u.ReasoningTokens,
	}
}
