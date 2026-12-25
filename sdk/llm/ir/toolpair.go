package ir

import "sort"

// ToolPos 是工具调用或结果在消息列表里的位置。
type ToolPos struct {
	Msg   int
	Block int
}

// ToolPair 是一对匹配上的工具调用和结果。
type ToolPair struct {
	Call   ToolPos
	Result ToolPos
	ID     string
}

type ToolCallProblem uint8

const (
	ToolCallMissingContent ToolCallProblem = iota + 1
	ToolCallMissingID
	ToolCallDuplicateID
	ToolCallNoResult
)

type ToolResultProblem uint8

const (
	ToolResultMissingContent ToolResultProblem = iota + 1
	ToolResultMissingID
	ToolResultOrphan
)

type ToolCallDrop struct {
	Pos     ToolPos
	ID      string
	Problem ToolCallProblem
}

type ToolResultDrop struct {
	Pos     ToolPos
	ID      string
	Problem ToolResultProblem
}

// ToolPairs 是工具调用和结果的配对关系：按调用出现顺序给出配对，并列出没配上对的调用/结果。
type ToolPairs struct {
	Pairs       []ToolPair
	ByCall      map[ToolPos]ToolPos
	ByResult    map[ToolPos]ToolPos
	DropCalls   []ToolCallDrop
	DropResults []ToolResultDrop
}

// PairTools 只按 IR 块类型和位置计算工具配对（不拼消息、不改消息、不写协议文案）：
//   - 只把 assistant 里的 tool_use 和 user 里的 tool_result 当调用/结果；
//   - 同一个 ID 可以跨轮复用：下一次同 ID 调用之前的才算这一轮的，结果只能用一次；
//   - 按调用顺序配对，结果可以晚到、可以在后续用户消息里；
//   - 同一条 assistant 消息里重复 ID 只认第一个；没有结果、没有 ID、缺内容的调用和结果都列进 Drop。
func PairTools(msgs []Message) ToolPairs {
	out := ToolPairs{ByCall: map[ToolPos]ToolPos{}, ByResult: map[ToolPos]ToolPos{}}
	type resultEntry struct {
		pos  ToolPos
		id   string
		used bool
	}
	var results []resultEntry
	byID := map[string][]int{}
	for mi := range msgs {
		m := &msgs[mi]
		if m.Role != RoleUser {
			continue
		}
		for bi := range m.Blocks {
			b := &m.Blocks[bi]
			if b.Kind != KindToolResult {
				continue
			}
			pos := ToolPos{Msg: mi, Block: bi}
			if b.ToolResult == nil {
				out.DropResults = append(out.DropResults, ToolResultDrop{Pos: pos, Problem: ToolResultMissingContent})
				continue
			}
			id := b.ToolResult.ToolUseID
			if id == "" {
				out.DropResults = append(out.DropResults, ToolResultDrop{Pos: pos, Problem: ToolResultMissingID})
				continue
			}
			idx := len(results)
			results = append(results, resultEntry{pos: pos, id: id})
			byID[id] = append(byID[id], idx)
		}
	}

	callMsgs := map[string][]int{}
	for mi := range msgs {
		m := &msgs[mi]
		if m.Role != RoleAssistant {
			continue
		}
		for bi := range m.Blocks {
			b := &m.Blocks[bi]
			if b.Kind != KindToolUse || b.ToolUse == nil || b.ToolUse.ID == "" {
				continue
			}
			id := b.ToolUse.ID
			if ms := callMsgs[id]; len(ms) == 0 || ms[len(ms)-1] != mi {
				callMsgs[id] = append(ms, mi)
			}
		}
	}

	nextResult := map[string]int{}
	for mi := range msgs {
		m := &msgs[mi]
		if m.Role != RoleAssistant {
			continue
		}
		seenID := map[string]bool{}
		for bi := range m.Blocks {
			b := &m.Blocks[bi]
			if b.Kind != KindToolUse {
				continue
			}
			pos := ToolPos{Msg: mi, Block: bi}
			if b.ToolUse == nil {
				out.DropCalls = append(out.DropCalls, ToolCallDrop{Pos: pos, Problem: ToolCallMissingContent})
				continue
			}
			id := b.ToolUse.ID
			if id == "" {
				out.DropCalls = append(out.DropCalls, ToolCallDrop{Pos: pos, Problem: ToolCallMissingID})
				continue
			}
			if seenID[id] {
				out.DropCalls = append(out.DropCalls, ToolCallDrop{Pos: pos, ID: id, Problem: ToolCallDuplicateID})
				continue
			}
			seenID[id] = true
			nextCall := -1
			if ms := callMsgs[id]; len(ms) > 0 {
				if k := sort.SearchInts(ms, mi+1); k < len(ms) {
					nextCall = ms[k]
				}
			}
			ri := -1
			list := byID[id]
			p := nextResult[id]
			for p < len(list) {
				re := results[list[p]]
				if re.used || re.pos.Msg <= mi {
					p++
					continue
				}
				if nextCall >= 0 && re.pos.Msg >= nextCall {
					break
				}
				ri = list[p]
				break
			}
			nextResult[id] = p
			if ri < 0 {
				out.DropCalls = append(out.DropCalls, ToolCallDrop{Pos: pos, ID: id, Problem: ToolCallNoResult})
				continue
			}
			results[ri].used = true
			pair := ToolPair{Call: pos, Result: results[ri].pos, ID: id}
			out.Pairs = append(out.Pairs, pair)
			out.ByCall[pos] = pair.Result
			out.ByResult[pair.Result] = pos
		}
	}
	for i := range results {
		if results[i].used {
			continue
		}
		out.DropResults = append(out.DropResults, ToolResultDrop{Pos: results[i].pos, ID: results[i].id, Problem: ToolResultOrphan})
	}
	return out
}
