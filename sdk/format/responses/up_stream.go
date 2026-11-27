package responses

import (
	"encoding/json"
	"fmt"

	"rosetta/sdk/jsonv"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/sse"
)

// DecodeStream 见 conv.go。每次尝试新建一个。事件对照表见设计稿 9.4、docs/host.md 9.4。
//
// 要点：
//  1. 同一时刻只开一个块。别的输出项的事件先排队，当前项结束（output_item.done）后按到达顺序补发。
//     例子：两个 function_call 的参数增量交错到达，第二个调用的事件等第一个结束后再发。
//  2. 一个 reasoning 项是一个思考块。output_item.added 时不开块，等第一个摘要增量或 output_item.done 再开：
//     只有“开始推理”还不算写过内容，这之前流里失败还能换号重试（docs/review-step2.md 代码第 2 条）。
//     output_item.done 时先发签名增量 Delta.Ext[responses]{encrypted_content, id, acct}，Model 写本次请求的模型，再结束块。
//     acct 是账号标记（ir.AcctTag），下一轮换了账号时生成请求会丢掉这块（input.go thinking）。
//  6. 文字块的 Phase 照消息项的 phase 写。commentary（中间解说）还在 Ext[responses].Known 里带 phase，
//     入口格式包把它放进签名，客户端下一轮带回时还原（docs/host.md 第八节）。final_answer 不带。
//  3. 工具名按 r.ToolNames 换回客户端的原名。
//  4. response.failed、error 不产出中间格式事件，只记下失败，由 Failure() 报出；pipeline 决定重试还是回错。
//  5. 没见过 response.completed / response.incomplete 时 Finish 报“流不完整”。
//     没有任何输出的 response.incomplete 也算不完整（照 CPA codex_executor_execute.go）。
func (Codec) decodeStream(r *ir.Request) *Decoder {
	return &Decoder{
		model: r.Model,
		acct:  ir.AcctTag(r.Account),
		names: r.ToolNames,
		items: map[itemKey]*item{},
		alias: map[string]itemKey{},
		calls: map[string]bool{},
	}
}

// decoder 是一次尝试的流解析状态。
type Decoder struct {
	model string
	acct  string            // 账号标记；账号名为空时也为空
	names map[string]string // 上游工具名 → 客户端原名

	started bool       // 发过 message_start
	next    int        // 下一个块的序号
	open    *openBlock // 当前开着的块

	items   map[itemKey]*item  // 输出项，键见 keyOf
	alias   map[string]itemKey // item_id → 键
	active  *item              // 当前在发的项
	pending []*item            // 有排队事件的项，按到达顺序

	calls    map[string]bool // 发过的工具调用编号
	toolUsed bool
	done     bool // 见过正常的结束事件
	failure  *ir.Failure

	out []ir.Event // 本次 Feed 产出的事件
}

// openBlock 是开着的块。
type openBlock struct {
	kind  ir.BlockKind
	owner *item
	delta bool // 这个块发过增量
}

// item 是一个输出项的状态。
type item struct {
	key    itemKey
	typ    string // message、reasoning、function_call
	phase  string
	id     string
	buf    []*wireEvent // 排队等发的事件
	queued bool
	closed bool

	text bool // message：发过文字；reasoning：发过思考文字

	callID, name, args string
	argsDelta          bool // 收到过参数增量
	started            bool // 工具调用块开过
	emitted            int  // 已经发出的参数长度
}

// Feed 见 stream.go 开头。直接读 ev.Data.JSON（内核已经解析好的树）。
func (d *Decoder) Feed(ev *sse.Event) ([]ir.Event, error) {
	n := ev.Data.JSON
	if n == nil || (n.Kind() != jsonv.KindObject && n.Kind() != jsonv.KindNull) {
		return nil, fmt.Errorf("codex 流事件 %q 不是 JSON 对象", ev.Name)
	}
	var w wireEvent
	readEvent(n, &w)
	if w.Type == "" {
		w.Type = ev.Name
	}
	d.out = nil
	d.dispatch(&w)
	out := d.out
	d.out = nil
	if len(out) == 0 {
		return []ir.Event{{Kind: ir.EvRaw, Raw: ev}}, nil
	}
	out[len(out)-1].Raw = ev
	return out, nil
}

// Finish 见 stream.go 开头。
func (d *Decoder) Finish() ([]ir.Event, bool) { return nil, d.done }

// Failure 见 stream.go 开头。
func (d *Decoder) Failure() *ir.Failure { return d.failure }

func (d *Decoder) dispatch(w *wireEvent) {
	switch w.Type {
	case "response.created":
		if r := w.response(); r != nil {
			d.messageStart(r.ID, r.Model, r.Created)
		}
	case "response.completed", "response.incomplete":
		d.terminal(w)
	case "response.failed":
		var body json.RawMessage
		if r := w.response(); r != nil {
			body = r.Error
		}
		d.fail(body)
	case "error":
		d.fail(errorEventBody(w))
	case "keepalive":
		d.emit(ir.Event{Kind: ir.EvPing})
	default:
		if itemEvents[w.Type] != "" {
			d.route(w)
		}
	}
}

// itemEvents 是属于某个输出项的事件，值是没有 item 字段时推断的项种类。
var itemEvents = map[string]string{
	"response.output_item.added":             "?",
	"response.output_item.done":              "?",
	"response.content_part.added":            "message",
	"response.content_part.done":             "message",
	"response.output_text.delta":             "message",
	"response.refusal.delta":                 "message",
	"response.reasoning_summary_part.added":  "reasoning",
	"response.reasoning_summary_text.delta":  "reasoning",
	"response.reasoning_text.delta":          "reasoning",
	"response.function_call_arguments.delta": "function_call",
	"response.function_call_arguments.done":  "function_call",
}

// knownItems 是会变成块的输出项种类。别的种类（例如 web_search_call）只带原事件，不占“当前项”。
var knownItems = map[string]bool{"message": true, "reasoning": true, "function_call": true}

func (d *Decoder) emit(evs ...ir.Event) { d.out = append(d.out, evs...) }

func (d *Decoder) messageStart(id, model string, created int64) {
	if d.started {
		return
	}
	d.started = true
	if model == "" {
		model = d.model
	}
	d.emit(ir.Event{Kind: ir.EvMessageStart, Message: &ir.MessageInfo{ID: id, Model: model, Created: created}})
}

// startBlock 开一个新块；开着的块先结束。没发过 message_start 先补一个。
func (d *Decoder) startBlock(owner *item, b *ir.Block) {
	d.messageStart("", "", 0)
	d.stopBlock()
	d.open = &openBlock{kind: b.Kind, owner: owner}
	d.emit(ir.Event{Kind: ir.EvBlockStart, Index: d.next, Block: b})
}

func (d *Decoder) delta(dl ir.Delta) {
	if d.open == nil {
		return
	}
	d.open.delta = true
	d.emit(ir.Event{Kind: ir.EvBlockDelta, Index: d.next, Delta: dl})
}

// stopBlock 结束开着的块。
func (d *Decoder) stopBlock() {
	if d.open == nil {
		return
	}
	d.emit(ir.Event{Kind: ir.EvBlockStop, Index: d.next})
	d.open = nil
	d.next++
}

// openOf 返回 it 开着的块；没开或种类不对返回 nil。
func (d *Decoder) openOf(it *item, kind ir.BlockKind) *openBlock {
	if d.open != nil && d.open.owner == it && d.open.kind == kind {
		return d.open
	}
	return nil
}
