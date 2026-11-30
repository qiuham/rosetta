// Package chat 是 OpenAI Chat Completions 格式（格式名 chat）的编解码（11-26 加；上游转换器 Upstream 在 upstream.go）：
//
//	入口  POST /v1/chat/completions：客户端的请求 → 中间格式（decode.go）；中间格式事件 → chat 的流或整个回复（reply.go）
//	上游  Upstream：chat 格式的上游（插件 deepseek 登记），POST {地址}/chat/completions，鉴权头 Authorization: Bearer；
//	      中间格式 → chat 请求（encode.go）；chat 的流或整个回复 → 中间格式（stream.go）
//
// 两头放在一个包：chat 的写法（停止原因、用量、错误体）只在这里定义一次（errors.go、usage.go）。
// chat 入口来的请求到 chat 格式的号时两头直通（同 claude、responses 的同格式直通），只按 model_map 换模型名。
// 字段对照和做法照 OpenAI 的 Chat Completions 文档和 CPA（internal/translator/claude/openai/chat-completions、
// internal/translator/openai/claude），见 rosetta-experiments/step4-chat-report.md 的映射表。
package chat

import (
	"strings"

	"rosetta/sdk/jsonv"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/plugin"
	"rosetta/sdk/sse"
)

// Codec 是 chat 报文和中间格式之间的转换。零值可用。
type Codec struct{}

// Entry 是 chat 入口转换器，实现 plugin.Client[ir.Request, ir.Event]。零值可用。
type Client struct{}

var _ plugin.Client[ir.Request, ir.Event] = Client{}

// replyUsage 是 Inspect.Reply 的值：客户端要流式、写了 stream_options.include_usage: true，流尾多写一块用量（choices 为空）。
const replyUsage = "usage"

// Format 返回 chat。
func (Client) Format() string { return string(llm.FormatChat) }

// Inspect 见 plugin.Client：路由键是 model；粘性键按 SessionOrder 取第一个有值的会话标识候选。
func (Client) Inspect(r *plugin.Req) (plugin.Inspect, error) {
	info, err := Codec{}.peek(parsed(r), r.Header)
	if err != nil {
		return plugin.Inspect{}, err
	}
	ins := plugin.Inspect{RouteKey: info.Model, ClientStream: info.Stream}
	for _, name := range (Codec{}).SessionOrder() {
		if v := info.SessionCands[name]; v != "" {
			ins.StickyKey = v
			break
		}
	}
	if info.Stream && info.IncludeUsage {
		ins.Reply = replyUsage
	}
	return ins, nil
}

// parsed 是解析好的请求体：Inspect 解析一次放进 Req.Memo，Decode 直接用。
func parsed(r *plugin.Req) jsonv.Body {
	if b, ok := r.Memo.(jsonv.Body); ok {
		return b
	}
	b := jsonv.ParseBody(r.Body)
	r.Memo = b
	return b
}

// Decode 见 plugin.Client。
func (Client) Decode(r *plugin.Req) (*ir.Request, error) {
	return Codec{}.DecodeRequest(parsed(r), r.Header)
}

// Writer 见 plugin.Client。
func (Client) Writer(ins plugin.Inspect) plugin.ClientWriter[ir.Event] {
	w := &writer{stream: ins.ClientStream}
	w.enc = Codec{}.encodeReply(&w.s, ins.ClientStream, ins.Reply == replyUsage)
	return w
}

// sink 是编码器写回复的出口（sse.Out 实现它）。
type sink interface {
	Head(status int, h plugin.Header)
	Event(ev *sse.Event)
}

// writer 是一次尝试的写者。回复直通时原始帧照写，写过内容以后网关自己的错误写成一块 {"error":{…}}。
type writer struct {
	s      sse.Out
	enc    *replyEncoder
	raw    bool // 回复直通：核心调过 Head
	stream bool // 客户端要流式
}

func (w *writer) use(o plugin.Out) { w.s.O = o }

// Head 见 plugin.ClientWriter：回复直通时照上游的头写。客户端要流式、上游的 Content-Type 却不是 SSE 时写成 text/event-stream
// （同 responses 入口）。
func (w *writer) Head(o plugin.Out, status int, h plugin.Header) error {
	w.raw = true
	if w.stream && !strings.HasPrefix(strings.ToLower(h.Get("Content-Type")), "text/event-stream") {
		out := make(plugin.Header, 0, len(h)+1)
		for _, f := range h {
			if !strings.EqualFold(f.Name, "Content-Type") {
				out = append(out, f)
			}
		}
		out = append(out, plugin.Field{Name: "Content-Type", Value: "text/event-stream"})
		h = out
	}
	o.Head(status, h)
	return nil
}

// WriteRaw 见 plugin.ClientWriter：原始帧照写。
func (w *writer) WriteRaw(o plugin.Out, ev plugin.RawEvent) error { return o.Write(ev.Frame) }

// Write 见 plugin.ClientWriter。
func (w *writer) Write(o plugin.Out, evs []ir.Event) error {
	w.use(o)
	w.enc.Write(evs...)
	return w.s.Err
}

// Fail 见 plugin.ClientWriter：照原文的错误原样回，别的写成 OpenAI 的错误体。
func (w *writer) Fail(o plugin.Out, f plugin.Failure) error {
	w.use(o)
	if f.Body != nil {
		o.Head(f.Status, plugin.WithoutHop(f.Header))
		return o.Write(f.Body)
	}
	w.enc.Fail(errorInfo(f))
	return w.s.Err
}

// StreamError 见 plugin.ClientWriter。回复直通时上游的错误已经随流原样写出，不再写；网关自己的错误写成一块错误。
func (w *writer) StreamError(o plugin.Out, f plugin.Failure) error {
	w.use(o)
	if f.Body != nil {
		return nil
	}
	if w.raw {
		return o.Write(sse.EncodeEvent(nil, errorEvent(errorInfo(f))))
	}
	w.enc.StreamError(errorInfo(f))
	return w.s.Err
}

// Finish 见 plugin.ClientWriter。
func (w *writer) Finish(o plugin.Out) error {
	w.use(o)
	if w.raw {
		return nil
	}
	w.enc.Close()
	return w.s.Err
}

func errorInfo(f plugin.Failure) ir.ErrorInfo {
	if e, ok := f.Detail.(ir.ErrorInfo); ok {
		return e
	}
	return ir.ErrorInfo{Status: f.Status, Type: ir.ErrType(f.Code), Message: f.Message}
}
