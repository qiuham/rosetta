package antigravity

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"

	"rosetta/sdk/jsonv"
	"rosetta/sdk/jsonw"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/sse"
)

// decodeStream 建读回复流的解码器。每次尝试新建一个，r 是这次尝试的请求副本。对照表见 docs/plan-antigravity.md 3.5。
//
// 每个 SSE 事件的 data 是 {"response":{"candidates":[{"content":{"parts":[…]},"finishReason"}],"usageMetadata",
// "responseId","modelVersion"}}。Gemini 的流没有“块开始、块结束”，只有一个个 part，这里补出来：
//  1. part 的种类（思考、文字、工具调用）变了就换块；每个带名字的 functionCall 都是一个新块，参数整段作为一个增量。
//  2. part 带 thoughtSignature：当前块上一个签名增量 Delta.Ext[antigravity]{thoughtSignature, acct}，Model 写本次的模型。
//     只有签名、没有文字的 part 挂在当前块上；没有当前块时记下，挂到下一个块上。
//     落在回答文字上的签名丢掉（当前块是文字，或记下的签名等到的下一个块是文字，或到结束都没有下一个块）：
//     照 CPA antigravity_claude_response.go 第 273 到 276 行（文字后面的签名交给 cache.CacheSignatureBestEffort，
//     它在 signature_cache.go 第 127 行遇到空文字直接返回，等于丢掉）。
//     不照 sub2api stream_transformer.go 第 502 到 506 行补一个只有签名的思考块：入口格式包会把它写成回答后面的
//     最后一块，claude -p 取最后一块当结果，结果成了空串。文字上的签名下一轮不带回，Gemini 不校验（推断，
//     Google 文档只要求当前一轮的工具调用带签名）。
//  3. 思考块要有文字或签名才开：只有空 part 不算写过内容，这时流里失败还能换号重试。
//  4. finishReason 先记下，不马上结束：用量可能在后面单独的尾块里（设计稿 9.4）。上游的流结束时 Finish 补
//     message_delta（停止原因、最后一次的用量）和 message_stop。没见过 finishReason 的流不完整。
//  5. finishReason 是 MALFORMED_FUNCTION_CALL 而且没有可见输出（文字、工具调用）时不算正常结束，由 Failure() 报出
//     （CPA antigravity_claude_response.go 第 106 到 110 行），状态码 502。流里的 {"error":…} 也由 Failure() 报出。
//  6. 工具名按 r.ToolNames 换回客户端的原名。
func decodeStream(r *ir.Request) *decoder {
	return &decoder{model: r.Model, acct: ir.AcctTag(r.Account), names: r.ToolNames}
}

// titleOpen、titleClose 包着起标题的回答：agy 的起标题请求回一行文字，客户端（Claude Code）要的是只有 title 的 JSON
// （输出格式 json_schema），网关把文字写成 {"title":"…"}（推断：Claude Code 读不了纯文字的标题）。
const (
	titleOpen  = `{"title":"`
	titleClose = `"}`
)

type decoder struct {
	titleJSON bool // 起标题、客户端要 JSON：回答文字写成 {"title":"…"}（titleOpen）
	model     string
	acct      string            // 账号标记；账号名为空时也为空
	names     map[string]string // 上游工具名 → 客户端原名

	started  bool
	respID   string
	next     int          // 下一个块的序号
	open     ir.BlockKind // 当前开着的块；空串表示没有
	pending  []byte       // 等下一个块的签名（JSON 字符串字面量）
	toolUsed bool
	visible  bool   // 有过可见输出：文字或工具调用
	content  bool   // 见过语义输出（真实文字或工具调用；只有签名的空 part 不算）
	finish   string // 见过的 finishReason
	usage    *ir.Usage
	failure  *ir.Failure

	out []ir.Event
}

// Feed 收一个事件，交出中间事件。直接读 ev.Data.JSON（分帧器已经解析好的树）。不是 JSON 对象时返回错误，读者跳过这个事件。
func (d *decoder) Feed(ev *sse.Event) ([]ir.Event, error) {
	n := ev.Data.JSON
	if n == nil || n.Kind() != jsonv.KindObject {
		return nil, fmt.Errorf("antigravity 流事件 %q 不是 JSON 对象", ev.Name)
	}
	d.out = nil
	if e := n.Get("error"); e != nil && e.Kind() == jsonv.KindObject {
		d.fail(e)
	} else if resp := n.Get("response"); resp != nil && resp.Kind() == jsonv.KindObject {
		d.response(resp)
	}
	out := d.out
	d.out = nil
	if len(out) == 0 {
		return []ir.Event{{Kind: ir.EvRaw, Raw: ev}}, nil
	}
	out[len(out)-1].Raw = ev
	return out, nil
}

// Finish 在上游的流读完时调：补结束事件。complete 为假表示没见过 finishReason（截断）或流里失败了。
func (d *decoder) Finish() ([]ir.Event, bool) {
	if d.failure != nil || d.finish == "" {
		return nil, false
	}
	d.out = nil
	d.pending = nil // 到结束都没有下一个块：丢掉（2）
	d.stopBlock()
	d.messageStart()
	d.emit(ir.Event{Kind: ir.EvMessageDelta, Stop: d.stopReason(), Usage: d.usage}, ir.Event{Kind: ir.EvMessageStop})
	out := d.out
	d.out = nil
	return out, true
}

// Failure 是流里的失败；没有时为 nil。
func (d *decoder) Failure() *ir.Failure { return d.failure }

// Content 报告流里已经见过语义输出（真实文字或工具调用）；只带签名的空 part 不算。
func (d *decoder) Content() bool { return d.content }

func (d *decoder) emit(evs ...ir.Event) { d.out = append(d.out, evs...) }

func (d *decoder) response(resp *jsonv.Node) {
	if d.respID == "" {
		d.respID = jsonv.StrField(resp, "responseId")
	}
	if u := resp.Get("usageMetadata"); u != nil && u.Kind() == jsonv.KindObject {
		d.usage = usageOf(u)
	}
	cand := firstCandidate(resp)
	if cand == nil {
		return
	}
	if c := cand.Get("content"); c != nil && c.Kind() == jsonv.KindObject {
		if parts := c.Get("parts"); parts != nil && parts.Kind() == jsonv.KindArray {
			for i := range parts.Len() {
				if p := parts.Index(i); p.Kind() == jsonv.KindObject {
					d.part(p)
				}
			}
		}
	}
	if f := jsonv.StrField(cand, "finishReason"); f != "" {
		d.finished(f)
	}
}

// firstCandidate 返回 candidates[0]；没有或不是对象返回 nil。
func firstCandidate(resp *jsonv.Node) *jsonv.Node {
	cands := resp.Get("candidates")
	if cands == nil || cands.Kind() != jsonv.KindArray || cands.Len() == 0 {
		return nil
	}
	if c := cands.Index(0); c.Kind() == jsonv.KindObject {
		return c
	}
	return nil
}

// finished 记下 finishReason。MALFORMED_FUNCTION_CALL 而没有可见输出时记失败。
func (d *decoder) finished(f string) {
	d.finish = f
	if f == "MALFORMED_FUNCTION_CALL" && !d.visible {
		d.failure = &ir.Failure{Status: 502, Body: []byte(
			`{"error":{"code":502,"message":"Gemini 的回复以 MALFORMED_FUNCTION_CALL 结束，没有可见输出","status":"MALFORMED_FUNCTION_CALL"}}`)}
	}
}

// part 处理一个 part。
func (d *decoder) part(p *jsonv.Node) {
	sig := p.Get("thoughtSignature")
	if sig != nil && (sig.Kind() != jsonv.KindString || sig.Str() == "") {
		sig = nil
	}
	if fc := p.Get("functionCall"); fc != nil && fc.Kind() == jsonv.KindObject {
		d.functionCall(fc, sig)
		return
	}
	text := p.Get("text")
	hasText := text != nil && text.Kind() == jsonv.KindString && text.Str() != ""
	th := p.Get("thought")
	thought := th != nil && th.Kind() == jsonv.KindBool && th.Bool()
	if !hasText {
		d.sigOnlyPart(sig, thought)
		return
	}
	d.content = true
	if thought {
		d.ensure(ir.KindThinking)
		d.emit(ir.Event{Kind: ir.EvBlockDelta, Index: d.next, Delta: ir.Delta{Thinking: text.Str()}})
	} else {
		d.ensure(ir.KindText)
		d.visible = true
		t := text.Str()
		if d.titleJSON {
			t = string(jsonw.AppendEscaped(nil, t))
		}
		d.emit(ir.Event{Kind: ir.EvBlockDelta, Index: d.next, Delta: ir.Delta{Text: t}})
	}
	if sig != nil {
		d.signature(sig)
	}
}

// sigOnlyPart 处理没有文字的 part：只有签名时挂上（2）。只有签名的思考 part 开（或接着）思考块；
// 回答已经开始时按文字上的签名处理。
func (d *decoder) sigOnlyPart(sig *jsonv.Node, thought bool) {
	if sig == nil {
		return
	}
	if thought && d.open != ir.KindText {
		d.ensure(ir.KindThinking)
	}
	d.signature(sig)
}

// functionCall 开一个工具调用块：编号、名字，签名增量，参数整段一个增量，再结束块。
// 不带名字的 functionCall 接在当前工具调用块上，只发参数增量（推断参数可能分段给，设计稿 9.4）。
func (d *decoder) functionCall(fc *jsonv.Node, sig *jsonv.Node) {
	name := jsonv.StrField(fc, "name")
	if name == "" {
		if d.open == ir.KindToolUse {
			d.content = true
			d.args(fc)
		}
		return
	}
	d.content = true
	if orig, ok := d.names[name]; ok {
		name = orig
	}
	d.messageStart()
	d.stopBlock()
	id := jsonv.StrField(fc, "id")
	if id == "" {
		id = d.callID()
	}
	d.open = ir.KindToolUse
	d.toolUsed, d.visible = true, true
	d.emit(ir.Event{Kind: ir.EvBlockStart, Index: d.next, Block: &ir.Block{Kind: ir.KindToolUse, ToolUse: &ir.ToolUse{ID: id, Name: name}}})
	d.flushPending()
	if sig != nil {
		d.signature(sig)
	}
	d.args(fc)
}

// args 发参数增量：args 对象写成紧凑 JSON；没有 args 时发 {}。
func (d *decoder) args(fc *jsonv.Node) {
	a := fc.Get("args")
	s := "{}"
	if a != nil && a.Kind() == jsonv.KindObject {
		s = string(a.AppendCompact(nil))
	}
	d.emit(ir.Event{Kind: ir.EvBlockDelta, Index: d.next, Delta: ir.Delta{ArgsJSON: s}})
}

// callID 给没有编号的工具调用定编号：toolu_ag_ 加 responseId 的 sha256 前 12 个十六进制字符、下划线、块序号。
// 同样的流得到同样的编号。
func (d *decoder) callID() string {
	sum := sha256.Sum256([]byte(d.respID))
	return "toolu_ag_" + hex.EncodeToString(sum[:6]) + "_" + strconv.Itoa(d.next)
}

// ensure 保证开着的是 kind 种类的块：不是就换块。
func (d *decoder) ensure(kind ir.BlockKind) {
	if d.open == kind && kind != ir.KindToolUse {
		return
	}
	d.startBlock(kind)
}

// startBlock 开一个新块；开着的块先结束。没发过 message_start 先补一个。等着的签名挂上来；新块是文字时丢掉（2）。
func (d *decoder) startBlock(kind ir.BlockKind) {
	d.messageStart()
	d.stopBlock()
	d.open = kind
	d.emit(ir.Event{Kind: ir.EvBlockStart, Index: d.next, Block: &ir.Block{Kind: kind}})
	if kind == ir.KindText {
		d.pending = nil
		if d.titleJSON {
			d.emit(ir.Event{Kind: ir.EvBlockDelta, Index: d.next, Delta: ir.Delta{Text: titleOpen}})
		}
	}
	d.flushPending()
}

func (d *decoder) flushPending() {
	if d.pending == nil {
		return
	}
	d.emit(ir.Event{Kind: ir.EvBlockDelta, Index: d.next, Delta: ir.Delta{Ext: d.sigExt(d.pending)}})
	d.pending = nil
}

// signature 把签名挂在当前块上；没有当前块时记下，挂到下一个块。当前块是文字时丢掉（2）。
func (d *decoder) signature(sig *jsonv.Node) {
	switch d.open {
	case ir.KindText:
		return
	case "":
		d.pending = sigLiteral(sig)
		return
	}
	d.emit(ir.Event{Kind: ir.EvBlockDelta, Index: d.next, Delta: ir.Delta{Ext: d.sigExt(sigLiteral(sig))}})
}

// sigLiteral 是签名的 JSON 字符串字面量。
func sigLiteral(sig *jsonv.Node) []byte {
	if lit := sig.CleanRaw(); lit != nil {
		return lit
	}
	return jsonw.AppendQuoted(nil, sig.Str())
}

// sigExt 是签名增量的附加信息：{thoughtSignature, acct}，Model 写本次的模型。
func (d *decoder) sigExt(lit []byte) ir.Ext {
	known := map[string]json.RawMessage{"thoughtSignature": lit}
	if d.acct != "" {
		known["acct"] = jsonString(d.acct)
	}
	return ir.Ext{llm.FormatAntigravity: {Known: known, Model: d.model}}
}

func (d *decoder) messageStart() {
	if d.started {
		return
	}
	d.started = true
	d.emit(ir.Event{Kind: ir.EvMessageStart, Message: &ir.MessageInfo{ID: d.respID, Model: d.model}})
}

func (d *decoder) stopBlock() {
	if d.open == "" {
		return
	}
	if d.titleJSON && d.open == ir.KindText {
		d.emit(ir.Event{Kind: ir.EvBlockDelta, Index: d.next, Delta: ir.Delta{Text: titleClose}})
	}
	d.emit(ir.Event{Kind: ir.EvBlockStop, Index: d.next})
	d.open = ""
	d.next++
}

// stopReason 照设计稿 9.4 的对照表：用过工具 → tool_use；MAX_TOKENS → max_tokens；
// 内容安全类 → refusal；STOP → end_turn；其余 → other。
func (d *decoder) stopReason() ir.StopReason {
	if d.toolUsed {
		return ir.StopToolUse
	}
	switch d.finish {
	case "STOP":
		return ir.StopEndTurn
	case "MAX_TOKENS":
		return ir.StopMaxTokens
	case "SAFETY", "RECITATION", "PROHIBITED_CONTENT", "SPII", "BLOCKLIST", "IMAGE_SAFETY":
		return ir.StopRefusal
	}
	return ir.StopOther
}

// usageOf 换成中间格式的用量口径（照 sub2api stream_transformer.go 第 109 到 118 行）：
// Input 不含缓存读（promptTokenCount 含 cachedContentTokenCount），Output 含思考。
func usageOf(u *jsonv.Node) *ir.Usage {
	cached := intField(u, "cachedContentTokenCount")
	thoughts := intField(u, "thoughtsTokenCount")
	return &ir.Usage{
		Input:     max(intField(u, "promptTokenCount")-cached, 0),
		CacheRead: cached,
		Output:    intField(u, "candidatesTokenCount") + thoughts,
		Reasoning: thoughts,
	}
}

// intField 读对象 n 的整数字段；没有或不是整数返回 0。
func intField(n *jsonv.Node, k string) int {
	c := n.Get(k)
	if c == nil || c.Kind() != jsonv.KindNumber {
		return 0
	}
	v, _ := strconv.Atoi(c.Num())
	return v
}

// fail 记下流里的错误（Google 的错误对象），只记第一次。状态码取 error.code，没有按 502。
func (d *decoder) fail(e *jsonv.Node) {
	if d.failure != nil {
		return
	}
	status := intField(e, "code")
	if status < 400 {
		status = 502
	}
	body := append([]byte(`{"error":`), e.AppendCompact(nil)...)
	d.failure = &ir.Failure{Status: status, Body: append(body, '}')}
}
