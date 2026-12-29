package claude

import (
	"encoding/json"
	"fmt"
	"strconv"

	"rosetta/sdk/convert"

	"rosetta/sdk/jsonv"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/llm/toolname"
	"rosetta/sdk/sse"
)

// 本文件是转换路上读回复的部分（以前 codec/claude 的 upstream.go）：
// 把 Anthropic Messages 流变成中间格式事件，把错误回复变成 ErrorInfo。
// 生成请求是 encodeRequest（encode.go）。回复直通时看流用的是更轻的 watcher（raw.go）。

// decodeStream：Anthropic 流事件（https://platform.claude.com/docs/en/build-with-claude/streaming）
// → 中间格式事件。块的序号用中间格式自己的；签名（signature_delta）变成 Delta.Ext[claude].Known["signature"]，
// redacted_thinking 的 data 进思考块的 Ext[claude].Known["data"]，Model 写本次请求的模型。
// text、thinking、tool_use 以外的块（server_tool_use、web_search_tool_result 等）变成 opaque 块，整块进 Ext[claude].Known。
// error 事件不产出中间格式事件，只记下失败，由 Failure() 报出。
func decodeStream(r *ir.Request) *streamDecoder {
	return &streamDecoder{model: r.Model}
}

// streamDecoder 是一次尝试的流解析状态。
type streamDecoder struct {
	model string
	next  int  // 下一个块的序号
	open  bool // 有块开着
	kind  ir.BlockKind
	args  bool   // 工具调用块收到过参数增量
	seed  string // 工具调用块开始时就带了完整参数（有些兼容接口这样发），没收到增量时在块结束前补发
	usage ir.Usage
	done  bool
	fail  *ir.Failure
	out   []ir.Event
}

// Feed 收一个上游事件。
func (d *streamDecoder) Feed(ev *sse.Event) ([]ir.Event, error) {
	n := ev.Data.JSON
	if n == nil || n.Kind() != jsonv.KindObject {
		return nil, fmt.Errorf("claude 流事件 %q 不是 JSON 对象", ev.Name)
	}
	name := ev.Name
	if name == "" {
		name = n.Get("type").Str()
	}
	d.out = nil
	d.dispatch(name, n)
	out := d.out
	d.out = nil
	if len(out) == 0 {
		return []ir.Event{{Kind: ir.EvRaw, Raw: ev}}, nil
	}
	out[len(out)-1].Raw = ev
	return out, nil
}

func (d *streamDecoder) emit(evs ...ir.Event) { d.out = append(d.out, evs...) }

func (d *streamDecoder) dispatch(name string, n *jsonv.Node) {
	switch name {
	case "message_start":
		m := n.Get("message")
		readUsage(m.Get("usage"), &d.usage)
		model := m.Get("model").Str()
		if model == "" {
			model = d.model
		}
		d.emit(ir.Event{Kind: ir.EvMessageStart, Message: &ir.MessageInfo{ID: m.Get("id").Str(), Model: model}})
	case "content_block_start":
		d.blockStart(n.Get("content_block"))
	case "content_block_delta":
		d.blockDelta(n.Get("delta"))
	case "content_block_stop":
		d.blockStop()
	case "message_delta":
		readUsage(n.Get("usage"), &d.usage)
		dl := n.Get("delta")
		u := d.usage
		d.emit(ir.Event{Kind: ir.EvMessageDelta, Stop: stopOf(dl.Get("stop_reason").Str()), StopSeq: dl.Get("stop_sequence").Str(), Usage: &u})
	case "message_stop":
		d.blockStop()
		d.done = true
		d.emit(ir.Event{Kind: ir.EvMessageStop})
	case "ping":
		d.emit(ir.Event{Kind: ir.EvPing})
	case "error":
		if d.fail == nil {
			w := watcher{}
			w.failed(&sse.Event{Name: "error", Data: jsonv.JSONBody(n)})
			d.fail = w.fail
		}
	}
}

// blockStart 开一个块。开着的块先结束（正常的流不会这样）。
func (d *streamDecoder) blockStart(cb *jsonv.Node) {
	d.blockStop()
	b := &ir.Block{}
	switch typ := cb.Get("type").Str(); typ {
	case "text":
		b.Kind = ir.KindText
	case "thinking":
		b.Kind = ir.KindThinking
	case "redacted_thinking":
		b.Kind = ir.KindThinking
		b.Ext = ir.Ext{llm.FormatClaude: {Known: map[string]json.RawMessage{"data": rawOf(cb.Get("data"))}, Model: d.model}}
	case "tool_use":
		b.Kind = ir.KindToolUse
		b.ToolUse = &ir.ToolUse{ID: cb.Get("id").Str(), Name: cb.Get("name").Str()}
		d.args, d.seed = false, ""
		if in := cb.Get("input"); in != nil && in.Kind() == jsonv.KindObject && in.Len() > 0 {
			d.seed = string(rawOf(in))
		}
	default:
		b.Kind = ir.KindOpaque
		b.Ext = opaqueExt(cb)
	}
	d.open, d.kind = true, b.Kind
	d.emit(ir.Event{Kind: ir.EvBlockStart, Index: d.next, Block: b})
}

func (d *streamDecoder) blockDelta(dl *jsonv.Node) {
	if !d.open {
		return
	}
	var x ir.Delta
	switch dl.Get("type").Str() {
	case "text_delta":
		x.Text = dl.Get("text").Str()
	case "thinking_delta":
		x.Thinking = dl.Get("thinking").Str()
	case "signature_delta":
		x.Ext = ir.Ext{llm.FormatClaude: {Known: map[string]json.RawMessage{"signature": rawOf(dl.Get("signature"))}, Model: d.model}}
	case "input_json_delta":
		x.ArgsJSON = dl.Get("partial_json").Str()
		d.args = d.args || x.ArgsJSON != ""
	default:
		return
	}
	if x.Text == "" && x.Thinking == "" && x.ArgsJSON == "" && x.Ext == nil {
		return
	}
	d.emit(ir.Event{Kind: ir.EvBlockDelta, Index: d.next, Delta: x})
}

// blockStop 结束开着的块。工具调用块一直没收到参数增量、开始时带了参数的，先把参数当一个增量补发
// （照 sub2api anthropic_to_responses_response.go seedToolArguments）。
func (d *streamDecoder) blockStop() {
	if !d.open {
		return
	}
	if d.kind == ir.KindToolUse && !d.args && d.seed != "" {
		d.emit(ir.Event{Kind: ir.EvBlockDelta, Index: d.next, Delta: ir.Delta{ArgsJSON: d.seed}})
	}
	d.emit(ir.Event{Kind: ir.EvBlockStop, Index: d.next})
	d.open = false
	d.next++
}

// readUsage 把 Anthropic 的 usage 读进 dst，有值的字段覆盖（口径见 ir.Usage）。message_start 带输入，message_delta 带累计的
// 输出（新版也带输入）。
// input_tokens 不含缓存（样本 claude-code/2.1.358 tui-unset/tool/022：input_tokens 2、cache_read_input_tokens 30729、
// cache_creation_input_tokens 12320、output_tokens 82）。DeepSeek 的 prompt_cache_hit_tokens、prompt_cache_miss_tokens
// 出现时也认：命中算缓存读取，没命中算未缓存输入（推断：没有样本，照 DeepSeek 文档的字段名）。
func readUsage(u *jsonv.Node, dst *ir.Usage) {
	if u == nil || u.Kind() != jsonv.KindObject {
		return
	}
	for _, f := range [...]struct {
		k string
		p *int
	}{{"input_tokens", &dst.Input}, {"cache_read_input_tokens", &dst.CacheRead},
		{"cache_creation_input_tokens", &dst.CacheWrite}, {"output_tokens", &dst.Output},
		{"prompt_cache_hit_tokens", &dst.CacheRead}, {"prompt_cache_miss_tokens", &dst.Input}} {
		if v := u.Get(f.k); v != nil && v.Kind() == jsonv.KindNumber {
			if n, err := strconv.Atoi(v.Num()); err == nil {
				*f.p = n
			}
		}
	}
}

// stopOf 是 Anthropic 停止原因对应的中间格式停止原因（设计稿 9.4 反过来）。
func stopOf(s string) ir.StopReason {
	switch s {
	case "end_turn", "tool_use", "max_tokens", "stop_sequence", "pause_turn", "refusal":
		return ir.StopReason(s)
	case "model_context_window_exceeded":
		return ir.StopContextExceeded
	case "":
		return ""
	}
	return ir.StopOther
}

// Finish 返回收尾的事件和流完整没有。
func (d *streamDecoder) Finish() ([]ir.Event, bool) { return nil, d.done }

// Failure 返回流里的失败；没有时是 nil。
func (d *streamDecoder) Failure() *ir.Failure { return d.fail }

// parseError 把上游的错误回复变成 ErrorInfo。错误体 {"type":"error","error":{"type":"rate_limit_error","message":"…"}}；
// 认不出种类时按状态码认，没有文字时写“上游回 <状态码>”。
func parseError(status int, body []byte) ir.ErrorInfo {
	if status < 400 {
		status = 502
	}
	var v struct {
		Error struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	info := ir.ErrorInfo{Status: status}
	if json.Unmarshal(body, &v) == nil && v.Error.Type != "" {
		info.Type = errTypeOf(v.Error.Type)
		info.Message = v.Error.Message
	} else {
		info.Type = statusErrType(status)
		info.Message = toolname.Truncate(string(body), 500)
	}
	if info.Message == "" {
		info.Message = "上游回 " + strconv.Itoa(status) + " " + convert.StatusText(status)
	}
	return info
}

// statusErrType 按状态码认错误种类（errStatus 反过来）。
func statusErrType(status int) ir.ErrType {
	for t, s := range errStatus {
		if s == status && t != ir.ErrAPI {
			return t
		}
	}
	return ir.ErrAPI
}
