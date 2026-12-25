package claude

import (
	"encoding/json"
	"strconv"

	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
)

// blockSrc 记一个块在原始请求里的位置。msg < 0 表示顶层 system 里的块。
type blockSrc struct{ msg, block int }

func (s blockSrc) path() wpath {
	if s.msg < 0 {
		return wpath{top: atSystem, i: -1, n: 1, j: [4]int{s.block}}
	}
	return wpath{top: atMessages, i: s.msg, n: 1, j: [4]int{s.block}}
}

// claudeMessage 是写给 Claude 的一条消息，带每个块原来的位置，丢弃清单用原始下标。
type claudeMessage struct {
	msg     ir.Message
	src     []blockSrc
	origMsg int // 消息级附加信息用的原始消息下标
}

// claudeView 是适合 Claude 消息接口的一份视图，不改原请求。
type claudeView struct {
	messages  []claudeMessage
	system    []ir.Block
	systemSrc []blockSrc
	drops     ir.Dropped
}

type msgExt struct {
	orig       int
	ext        ir.Ext
	pureResult bool // 消息只含 tool_result 块
}

type workMsg struct {
	role   ir.Role
	blocks []ir.Block
	src    []blockSrc
	exts   []msgExt
	orig   int // 第一条原始消息的下标
}

// normalizeForClaude 生成适合 Anthropic Messages 的消息视图（照 sub2api apicompat 的
// normalizeAnthropicToolPairing、mergeConsecutiveMessages）：
//
//   - 对话中途的 system 消息并进顶层系统提示（claude 的消息角色只有 user、assistant）；
//   - 相邻同角色消息合并；
//   - 工具调用和结果相邻、一一对应：没有结果的 tool_use 丢掉，没有调用的 tool_result 丢掉，
//     结果按调用顺序紧跟在 assistant 消息后，同一个结果只用一次；下一轮同编号调用会截断前一次调用寻找结果的范围；
//   - 不要的块（别家签名的思考、claude 表示不了的块）留下的空消息不进 messages。
//
// 消息级附加信息按原始消息分别处理：写出时保留 claude 自有字段，别家字段记丢弃；整条删掉的消息连
// claude 自有字段也记丢弃。不改 r。
func normalizeForClaude(r *ir.Request) claudeView {
	var view claudeView
	view.system = append([]ir.Block(nil), r.System...)
	view.systemSrc = make([]blockSrc, len(r.System))
	for i := range r.System {
		view.systemSrc[i] = blockSrc{msg: -1, block: i}
	}

	var extraSystem []ir.Block
	var extraSystemSrc []blockSrc
	work := make([]workMsg, 0, len(r.Messages))
	for i := range r.Messages {
		m := &r.Messages[i]
		if m.Role == ir.RoleSystem {
			extraSystem = append(extraSystem, m.Blocks...)
			for j := range m.Blocks {
				extraSystemSrc = append(extraSystemSrc, blockSrc{msg: i, block: j})
			}
			view.drops = append(view.drops, ir.Drop{
				Path:    "messages[" + strconv.Itoa(i) + "].role",
				Action:  "rewrite",
				What:    "message.role.system",
				Reason:  "claude 的消息角色只有 user、assistant，移到系统提示",
				Routine: true,
			})
			dropWholeMessageExt(&view, msgExt{orig: i, ext: m.Ext})
			continue
		}
		if len(m.Blocks) == 0 {
			view.drops = append(view.drops, ir.Drop{
				Path: "messages[" + strconv.Itoa(i) + "]", Action: "delete",
				What: "message.empty", Reason: "claude 不接受空消息",
			})
			dropWholeMessageExt(&view, msgExt{orig: i, ext: m.Ext})
			continue
		}
		src := make([]blockSrc, len(m.Blocks))
		for j := range src {
			src[j] = blockSrc{msg: i, block: j}
		}
		var exts []msgExt
		if len(m.Ext) > 0 {
			exts = []msgExt{{
				orig:       i,
				ext:        m.Ext,
				pureResult: m.Role == ir.RoleUser && !hasNonResult(m.Blocks),
			}}
		}
		if n := len(work); n > 0 && work[n-1].role == m.Role {
			work[n-1].blocks = append(work[n-1].blocks, m.Blocks...)
			work[n-1].src = append(work[n-1].src, src...)
			work[n-1].exts = append(work[n-1].exts, exts...)
			continue
		}
		work = append(work, workMsg{
			role: m.Role, blocks: append([]ir.Block(nil), m.Blocks...), src: src, exts: exts, orig: i,
		})
	}
	if len(extraSystem) > 0 {
		view.system = append(view.system, extraSystem...)
		view.systemSrc = append(view.systemSrc, extraSystemSrc...)
	}

	pairMsgs := make([]ir.Message, len(work))
	for i := range work {
		pairMsgs[i] = ir.Message{Role: work[i].role, Blocks: work[i].blocks}
	}
	pairing := ir.PairTools(pairMsgs)
	callDrop := map[ir.ToolPos]ir.ToolCallDrop{}
	for _, dc := range pairing.DropCalls {
		callDrop[dc.Pos] = dc
	}
	resultDrop := map[ir.ToolPos]ir.ToolResultDrop{}
	for _, dr := range pairing.DropResults {
		resultDrop[dr.Pos] = dr
	}

	out := make([]claudeMessage, 0, len(work))
	appendMsg := func(role ir.Role, blocks []ir.Block, src []blockSrc, exts []msgExt, orig int) {
		if len(blocks) == 0 {
			return
		}
		if n := len(out); n > 0 && out[n-1].msg.Role == role {
			out[n-1].msg.Blocks = append(out[n-1].msg.Blocks, blocks...)
			out[n-1].src = append(out[n-1].src, src...)
			for _, me := range exts {
				out[n-1].msg.Ext = takeMessageExt(&view, out[n-1].msg.Ext, me)
			}
			return
		}
		var ext ir.Ext
		for _, me := range exts {
			ext = takeMessageExt(&view, ext, me)
		}
		out = append(out, claudeMessage{
			msg:     ir.Message{Role: role, Blocks: blocks, Ext: ext},
			src:     src,
			origMsg: orig,
		})
	}
	dropBlock := func(p blockSrc, what, reason string) {
		view.drops = append(view.drops, ir.Drop{
			Path:   p.path().String(),
			Action: "delete",
			What:   what,
			Reason: reason,
		})
	}
	dropUnwritable := func(bs []ir.Block, src []blockSrc) {
		for bi := range bs {
			if what, reason, ok := blockDrop(&bs[bi]); ok {
				dropBlock(src[bi], what, reason)
			}
		}
	}
	movedExt := make(map[int]bool)
	extsFor := func(wm *workMsg, origins map[int]bool) []msgExt {
		var out []msgExt
		for _, me := range wm.exts {
			if movedExt[me.orig] {
				continue
			}
			if origins[me.orig] {
				out = append(out, me)
			} else {
				dropWholeMessageExt(&view, me)
			}
		}
		return out
	}
	for wi := range work {
		wm := &work[wi]
		switch wm.role {
		case ir.RoleAssistant:
			if !hasBlock(wm.blocks, ir.KindToolUse) {
				if !anyWritable(wm.blocks) {
					dropUnwritable(wm.blocks, wm.src)
					extsFor(wm, nil)
					continue
				}
				appendMsg(ir.RoleAssistant, wm.blocks, wm.src, extsFor(wm, originsOfWritable(wm.blocks, wm.src)), wm.orig)
				continue
			}
			kept := make([]ir.Block, 0, len(wm.blocks))
			keptSrc := make([]blockSrc, 0, len(wm.blocks))
			var resultBlocks []ir.Block
			var resultSrc []blockSrc
			var resultExts []msgExt
			resultOrig := -1
			for bi, b := range wm.blocks {
				if b.Kind != ir.KindToolUse {
					kept = append(kept, b)
					keptSrc = append(keptSrc, wm.src[bi])
					continue
				}
				pos := ir.ToolPos{Msg: wi, Block: bi}
				rpos, ok := pairing.ByCall[pos]
				if !ok {
					what, reason := callDropText(callDrop[pos])
					dropBlock(wm.src[bi], what, reason)
					continue
				}
				kept = append(kept, b)
				keptSrc = append(keptSrc, wm.src[bi])
				rb := work[rpos.Msg].blocks[rpos.Block]
				resultBlocks = append(resultBlocks, rb)
				resultSrc = append(resultSrc, work[rpos.Msg].src[rpos.Block])
				if resultOrig < 0 {
					resultOrig = work[rpos.Msg].src[rpos.Block].msg
				}
				srcMsg := work[rpos.Msg].src[rpos.Block].msg
				if !movedExt[srcMsg] {
					if me, ok := findMsgExt(work[rpos.Msg].exts, srcMsg); ok && me.pureResult {
						movedExt[srcMsg] = true
						resultExts = append(resultExts, me)
					}
				}
			}
			if anyWritable(kept) {
				appendMsg(ir.RoleAssistant, kept, keptSrc, extsFor(wm, originsOfWritable(kept, keptSrc)), wm.orig)
			} else {
				dropUnwritable(kept, keptSrc)
				extsFor(wm, nil)
			}
			if len(resultBlocks) > 0 {
				appendMsg(ir.RoleUser, resultBlocks, resultSrc, resultExts, resultOrig)
			}

		case ir.RoleUser:
			if !hasBlock(wm.blocks, ir.KindToolResult) {
				if !anyWritable(wm.blocks) {
					dropUnwritable(wm.blocks, wm.src)
					extsFor(wm, nil)
					continue
				}
				appendMsg(ir.RoleUser, wm.blocks, wm.src, extsFor(wm, originsOfWritable(wm.blocks, wm.src)), wm.orig)
				continue
			}
			rest := make([]ir.Block, 0, len(wm.blocks))
			restSrc := make([]blockSrc, 0, len(wm.blocks))
			for bi, b := range wm.blocks {
				if b.Kind == ir.KindToolResult {
					pos := ir.ToolPos{Msg: wi, Block: bi}
					if _, ok := pairing.ByResult[pos]; !ok {
						_, reason := resultDropText(resultDrop[pos])
						dropBlock(wm.src[bi], "tool_result", reason)
					}
					continue
				}
				rest = append(rest, b)
				restSrc = append(restSrc, wm.src[bi])
			}
			if len(rest) == 0 {
				extsFor(wm, nil)
				continue
			}
			if !anyWritable(rest) {
				dropUnwritable(rest, restSrc)
				extsFor(wm, nil)
				continue
			}
			appendMsg(ir.RoleUser, rest, restSrc, extsFor(wm, originsOfWritable(rest, restSrc)), wm.orig)

		default:
			if !anyWritable(wm.blocks) {
				dropUnwritable(wm.blocks, wm.src)
				extsFor(wm, nil)
				continue
			}
			appendMsg(wm.role, wm.blocks, wm.src, extsFor(wm, originsOfWritable(wm.blocks, wm.src)), wm.orig)
		}
	}
	view.messages = out
	return view
}

// originsOfWritable 返回实际会写出的块来自哪些原始消息；只有不可写块的消息不算。
func originsOfWritable(blocks []ir.Block, src []blockSrc) map[int]bool {
	out := make(map[int]bool)
	for i := range blocks {
		if _, _, dropped := blockDrop(&blocks[i]); dropped {
			continue
		}
		out[src[i].msg] = true
	}
	return out
}

func findMsgExt(exts []msgExt, orig int) (msgExt, bool) {
	for _, me := range exts {
		if me.orig == orig {
			return me, true
		}
	}
	return msgExt{}, false
}

func dropOtherMessageExt(view *claudeView, orig int, ext ir.Ext) {
	other := make(ir.Ext)
	for fm, d := range ext {
		if fm == llm.FormatClaude || (len(d.Known) == 0 && len(d.Unknown) == 0) {
			continue
		}
		other[fm] = d
	}
	if len(other) == 0 {
		return
	}
	w := &reqWriter{drops: view.drops}
	w.dropExt(other, wpath{top: atMessages, i: orig})
	view.drops = w.drops
}

func takeMessageExt(view *claudeView, dst ir.Ext, me msgExt) ir.Ext {
	dropOtherMessageExt(view, me.orig, me.ext)
	cd, ok := me.ext[llm.FormatClaude]
	if !ok || (len(cd.Known) == 0 && len(cd.Unknown) == 0 && len(cd.Shape) == 0 && cd.Model == "") {
		return dst
	}
	if dst == nil {
		dst = ir.Ext{}
	}
	cur := dst[llm.FormatClaude]
	path := "messages[" + strconv.Itoa(me.orig) + "]"
	cur.Known = mergeMessageExtFields(view, path, cur.Known, cd.Known)
	cur.Unknown = mergeMessageExtFields(view, path, cur.Unknown, cd.Unknown)
	if len(cd.Shape) > 0 {
		if cur.Shape == nil {
			cur.Shape = make(map[string]string, len(cd.Shape))
		}
		for k, v := range cd.Shape {
			if _, ok := cur.Shape[k]; !ok {
				cur.Shape[k] = v
			}
		}
	}
	if cur.Model == "" {
		cur.Model = cd.Model
	}
	dst[llm.FormatClaude] = cur
	return dst
}

func mergeMessageExtFields(view *claudeView, path string, dst, src map[string]json.RawMessage) map[string]json.RawMessage {
	if len(src) == 0 {
		return dst
	}
	if dst == nil {
		dst = make(map[string]json.RawMessage, len(src))
	}
	for _, k := range sortedKeys(src) {
		if _, ok := dst[k]; ok {
			view.drops = append(view.drops, ir.Drop{
				Path: path, Action: "delete", What: "claude." + k,
				Reason: "同名消息级附加信息以先到的为准",
			})
			continue
		}
		dst[k] = src[k]
	}
	return dst
}

func dropWholeMessageExt(view *claudeView, me msgExt) {
	dropOtherMessageExt(view, me.orig, me.ext)
	cd, ok := me.ext[llm.FormatClaude]
	if !ok {
		return
	}
	path := "messages[" + strconv.Itoa(me.orig) + "]"
	for _, k := range sortedKeys(cd.Known) {
		view.drops = append(view.drops, ir.Drop{
			Path: path, Action: "delete", What: "claude." + k,
			Reason: "消息被删掉，消息级附加信息没有写出位置",
		})
	}
	for _, k := range sortedKeys(cd.Unknown) {
		view.drops = append(view.drops, ir.Drop{
			Path: path, Action: "delete", What: "claude." + k,
			Reason: "消息被删掉，消息级附加信息没有写出位置",
		})
	}
}

func callDropText(d ir.ToolCallDrop) (what, reason string) {
	switch d.Problem {
	case ir.ToolCallMissingContent:
		return "tool_use", "tool_use 块缺内容"
	case ir.ToolCallMissingID:
		return "tool_use", "工具调用缺少编号"
	case ir.ToolCallDuplicateID:
		return "tool_use", "同一条消息里工具调用编号重复"
	default:
		return "tool_use", "工具调用没有对应的结果，claude 要求调用和结果相邻"
	}
}

func resultDropText(d ir.ToolResultDrop) (what, reason string) {
	switch d.Problem {
	case ir.ToolResultMissingContent:
		return "tool_result", "tool_result 块缺内容"
	case ir.ToolResultMissingID:
		return "tool_result", "工具结果缺少编号"
	default:
		return "tool_result", "工具结果没有对应的工具调用，claude 要求调用和结果相邻"
	}
}

func hasBlock(bs []ir.Block, kind ir.BlockKind) bool {
	for _, b := range bs {
		if b.Kind == kind {
			return true
		}
	}
	return false
}

func hasNonResult(bs []ir.Block) bool {
	for _, b := range bs {
		if b.Kind != ir.KindToolResult {
			return true
		}
	}
	return false
}

func anyWritable(bs []ir.Block) bool {
	for i := range bs {
		if _, _, dropped := blockDrop(&bs[i]); !dropped {
			return true
		}
	}
	return false
}

// blockDrop 说一个块会不会被 claude 编码器丢掉，以及丢弃清单里的写法。
func blockDrop(b *ir.Block) (what, reason string, dropped bool) {
	switch b.Kind {
	case ir.KindText, ir.KindImage, ir.KindDocument, ir.KindToolUse, ir.KindToolResult:
		return "", "", false
	case ir.KindThinking:
		if reason := thinkingDropReason(b); reason != "" {
			return "thinking.signature", reason, true
		}
		return "", "", false
	default:
		if _, ok := b.Ext[llm.FormatClaude]; !ok {
			return "block." + string(b.Kind), "claude 格式表示不了别家的这种块", true
		}
		return "", "", false
	}
}
