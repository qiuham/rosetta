package chat

import (
	"strconv"

	"rosetta/sdk/format/openai"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
)

const (
	toolMediaMovedMarker = "[Tool output media moved to the following user message]"
	roleTool             = ir.Role("tool")
)

func toolMediaMarker(callID string) string { return "[Tool output media for call " + callID + "]" }

type blockRef struct {
	block ir.Block
	path  string
}

type viewMessage struct {
	role       ir.Role
	toolCallID string
	isError    bool
	blocks     []blockRef
}

type chatView struct {
	messages []viewMessage
	drops    ir.Dropped
}

func (v *chatView) drop(path, action, what, reason string) {
	v.drops = append(v.drops, ir.Drop{Path: path, Action: action, What: what, Reason: reason})
}

func blockPath(msg, block int) string {
	return "messages[" + strconv.Itoa(msg) + "].blocks[" + strconv.Itoa(block) + "]"
}

func toolContentPath(msg, block, content int) string {
	return blockPath(msg, block) + ".tool_result.content[" + strconv.Itoa(content) + "]"
}

func chatMediaWritable(b *ir.Block) bool {
	switch b.Kind {
	case ir.KindImage:
		return b.Media != nil && (b.Media.URL != "" || !b.Media.Data.IsEmpty())
	case ir.KindDocument:
		return b.Media != nil && (b.Media.FileID != "" || !b.Media.Data.IsEmpty())
	}
	return false
}

func userBlock(v *chatView, b ir.Block, path string) (blockRef, bool) {
	switch b.Kind {
	case ir.KindText:
		if b.Text.IsEmpty() {
			return blockRef{}, false
		}
		return blockRef{block: b, path: path}, true
	case ir.KindImage, ir.KindDocument:
		if chatMediaWritable(&b) {
			return blockRef{block: b, path: path}, true
		}
	case ir.KindOpaque:
		if b.Ext[llm.FormatChat].Shape["opaque"] == "part" {
			return blockRef{block: b, path: path}, true
		}
	case ir.KindThinking:
		v.drop(path, "delete", "thinking", "chat 的 user 消息没有思考")
		return blockRef{}, false
	}
	v.drop(path, "delete", "block."+string(b.Kind), "chat 格式表示不了这种内容")
	return blockRef{}, false
}

func callProblemText(p ir.ToolCallProblem) (what, reason string) {
	what, reason = openai.ToolCallProblemText(p)
	if p == ir.ToolCallNoResult {
		reason += "，chat 要求调用后紧跟工具结果"
	}
	return what, reason
}

func resultProblemText(p ir.ToolResultProblem) (what, reason string) {
	return openai.ToolResultProblemText(p)
}

// normalizeForChat 生成适合 Chat 上游的消息视图（不改 r）：
//   - 用 ir.PairTools 配对工具调用和结果，丢掉孤儿结果和悬空调用；
//   - 所有配对上的结果紧跟在 assistant 后面，按调用顺序写成连续 tool 消息；
//   - tool 消息只留文字，图片/文件挪到工具消息后面的 user 消息并标上 call_id；
//   - is_error 由编码器写成文字前缀；reasoning_passback 控制 thinking 是否回传。
func normalizeForChat(r *ir.Request, passback string) chatView {
	var view chatView
	pairing := ir.PairTools(r.Messages)
	for _, d := range pairing.DropCalls {
		what, reason := callProblemText(d.Problem)
		view.drop(blockPath(d.Pos.Msg, d.Pos.Block), "delete", what, reason)
	}
	for _, d := range pairing.DropResults {
		what, reason := resultProblemText(d.Problem)
		view.drop(blockPath(d.Pos.Msg, d.Pos.Block), "delete", what, reason)
	}
	consumed := map[int]bool{}
	for mi := range r.Messages {
		m := &r.Messages[mi]
		switch m.Role {
		case ir.RoleSystem:
			var blocks []blockRef
			for bi := range m.Blocks {
				b := m.Blocks[bi]
				path := blockPath(mi, bi)
				if b.Kind != ir.KindText {
					view.drop(path, "delete", "block."+string(b.Kind), "chat 的系统提示只收文字")
					continue
				}
				if !b.Text.IsEmpty() {
					blocks = append(blocks, blockRef{block: b, path: path})
				}
			}
			if len(blocks) > 0 {
				view.messages = append(view.messages, viewMessage{role: ir.RoleSystem, blocks: blocks})
			}
		case ir.RoleUser:
			if consumed[mi] {
				continue
			}
			var blocks []blockRef
			for bi := range m.Blocks {
				b := m.Blocks[bi]
				if b.Kind == ir.KindToolResult {
					// 配对上的结果已跟在前面的 assistant 消息后写出；没配上的已经在上面记了丢弃。
					continue
				}
				if ref, ok := userBlock(&view, b, blockPath(mi, bi)); ok {
					blocks = append(blocks, ref)
				}
			}
			if len(blocks) > 0 {
				view.messages = append(view.messages, viewMessage{role: ir.RoleUser, blocks: blocks})
			}
		default:
			view.messages = append(view.messages, normalizeAssistant(&view, r, mi, passback, pairing, consumed)...)
		}
	}
	return view
}

func normalizeAssistant(view *chatView, r *ir.Request, mi int, passback string, pairing ir.ToolPairs, consumed map[int]bool) []viewMessage {
	m := &r.Messages[mi]
	type pairAt struct {
		callBlock int
		result    ir.ToolPos
	}
	var pairs []pairAt
	for bi := range m.Blocks {
		if m.Blocks[bi].Kind != ir.KindToolUse {
			continue
		}
		if rp, ok := pairing.ByCall[ir.ToolPos{Msg: mi, Block: bi}]; ok {
			pairs = append(pairs, pairAt{callBlock: bi, result: rp})
		}
	}
	hasCall := len(pairs) > 0
	allowThink := passback == ReasoningAlways || (passback == ReasoningToolCalls && hasCall)
	var kept []blockRef
	for bi := range m.Blocks {
		b := m.Blocks[bi]
		path := blockPath(mi, bi)
		switch b.Kind {
		case ir.KindText:
			if !b.Text.IsEmpty() {
				kept = append(kept, blockRef{block: b, path: path})
			}
		case ir.KindThinking:
			if b.Text.IsEmpty() {
				continue
			}
			if allowThink {
				kept = append(kept, blockRef{block: b, path: path})
			} else if passback == ReasoningNever {
				view.drop(path, "delete", "thinking", "reasoning_passback 设为 never，不回传思考")
			} else {
				view.drop(path, "delete", "thinking", "只有带工具调用的 assistant 轮次才回传思考")
			}
		case ir.KindToolUse:
			if _, ok := pairing.ByCall[ir.ToolPos{Msg: mi, Block: bi}]; ok && b.ToolUse != nil {
				kept = append(kept, blockRef{block: b, path: path})
			}
		default:
			view.drop(path, "delete", "block."+string(b.Kind), "chat 格式表示不了这种内容")
		}
	}

	var out []viewMessage
	if len(kept) > 0 {
		out = append(out, viewMessage{role: ir.RoleAssistant, blocks: kept})
	}
	var trailing []blockRef
	hostSet := map[int]bool{}
	for _, pr := range pairs {
		rb := r.Messages[pr.result.Msg].Blocks[pr.result.Block]
		if rb.ToolResult == nil {
			continue
		}
		tr := rb.ToolResult
		tm := viewMessage{role: roleTool, toolCallID: tr.ToolUseID, isError: tr.IsError}
		var media []blockRef
		resultPath := blockPath(pr.result.Msg, pr.result.Block)
		for ci := range tr.Content {
			cb := tr.Content[ci]
			cp := toolContentPath(pr.result.Msg, pr.result.Block, ci)
			switch {
			case cb.Kind == ir.KindText:
				tm.blocks = append(tm.blocks, blockRef{block: cb, path: cp})
			case chatMediaWritable(&cb):
				media = append(media, blockRef{block: cb, path: cp})
			default:
				view.drop(cp, "delete", "block."+string(cb.Kind), "chat 格式表示不了这种内容")
			}
		}
		if len(media) > 0 {
			tm.blocks = append(tm.blocks, blockRef{
				block: ir.Block{Kind: ir.KindText, Text: ir.S(toolMediaMovedMarker)}, path: resultPath,
			})
			trailing = append(trailing, blockRef{
				block: ir.Block{Kind: ir.KindText, Text: ir.S(toolMediaMarker(tr.ToolUseID))}, path: resultPath,
			})
			trailing = append(trailing, media...)
		}
		out = append(out, tm)
		hostSet[pr.result.Msg] = true
	}
	// 只把紧跟在当前 assistant 后面、连续全是结果宿主的 user 消息里的普通内容一起提到 trailing；
	// 晚到的宿主留在原位置，由主循环跳过已配对的结果后输出剩余内容，避免把用户指令提前或颠倒。
	for k := mi + 1; k < len(r.Messages) && r.Messages[k].Role == ir.RoleUser; k++ {
		if !hostSet[k] || consumed[k] {
			break
		}
		consumed[k] = true
		hm := &r.Messages[k]
		for bi := range hm.Blocks {
			b := hm.Blocks[bi]
			if b.Kind == ir.KindToolResult {
				continue
			}
			if ref, ok := userBlock(view, b, blockPath(k, bi)); ok {
				trailing = append(trailing, ref)
			}
		}
	}
	if len(trailing) > 0 {
		out = append(out, viewMessage{role: ir.RoleUser, blocks: trailing})
	}
	return out
}
