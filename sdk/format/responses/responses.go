// Package responses 是 Responses 入口转换器（OpenAI Responses，POST /v1/responses；设计稿 plan-core-sdk.md 第十一节 1A）：
// 客户端的 Responses 请求 → 中间格式（decode.go）；中间格式事件 → Responses 流或整个 response 对象（reply.go）；
// 错误体（clienterr.go）。代码从 codec/responses 的入口一半搬来，写出的字节和以前相同。
package responses

import (
	"strings"

	"rosetta/sdk/jsonv"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/plugin"
	"rosetta/sdk/sse"
)

// Codec 是 Responses 报文和中间格式之间的转换（入口一半）。零值可用。
type Codec struct{}

// Entry 是 Responses 入口转换器，实现 plugin.Client[ir.Request, ir.Event]。零值可用。
type Client struct{}

var _ plugin.Client[ir.Request, ir.Event] = Client{}

// Format 返回 responses。
func (Client) Format() string { return string(llm.FormatResponses) }

// Inspect 见 plugin.Client：路由键是 model；粘性键按 SessionOrder 取第一个有值的会话标识候选。
func (Client) Inspect(r *plugin.Req) (plugin.Inspect, error) {
	body := parsed(r)
	info, err := Codec{}.peek(body, r.Header)
	if err != nil {
		return plugin.Inspect{}, err
	}
	sticky := ""
	for _, name := range (Codec{}).SessionOrder() {
		if v := info.SessionCands[name]; v != "" {
			sticky = v
			break
		}
	}
	return plugin.Inspect{RouteKey: info.Model, ClientStream: info.Stream, StickyKey: sticky}, nil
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
	clientStream := ins.ClientStream
	w := &writer{stream: clientStream}
	w.enc = Codec{}.encodeStream(&w.s, clientStream)
	return w
}

// sink 是编码器写回复的出口（sse.Out 实现它）。
type sink interface {
	Head(status int, h plugin.Header)
	Event(ev *sse.Event)
}

// writer 是一次尝试的写者：包着以前的编码器。回复直通时原始帧照写，写过内容以后网关自己的错误写成 response.failed 事件。
type writer struct {
	s      sse.Out
	enc    *replyEncoder
	raw    bool // 回复直通：核心调过 Head
	stream bool // 客户端要流式
}

func (w *writer) use(o plugin.Out) { w.s.O = o }

// Head 见 plugin.ClientWriter：回复直通时照上游的头写。客户端要流式、上游的 Content-Type 却不是 SSE 时，
// 写成 text/event-stream：Codex 的 Responses Lite 回 SSE 时标的是 text/plain（第 2 步真实 Codex 实测），
// 照原样转，客户端看到的回复头就和以前不同了。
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

// Fail 见 plugin.ClientWriter：照原文的错误原样回，别的写成 Responses 错误体。
func (w *writer) Fail(o plugin.Out, f plugin.Failure) error {
	w.use(o)
	if f.Body != nil {
		o.Head(f.Status, plugin.WithoutHop(f.Header))
		return o.Write(f.Body)
	}
	w.enc.Fail(errorInfo(f))
	_ = w.enc.Close() // 以前 pipeline 回完错误总要 Close 一次：已经关了就什么都不做
	return w.s.Err
}

// StreamError 见 plugin.ClientWriter。回复直通时：上游的错误事件已经随流原样写出，不再写；
// 网关自己的错误写成 response.failed 事件（ErrorEvent）。
func (w *writer) StreamError(o plugin.Out, f plugin.Failure) error {
	w.use(o)
	if f.Body != nil {
		return nil
	}
	if w.raw {
		return o.Write(sse.EncodeEvent(nil, Codec{}.ErrorEvent(errorInfo(f))))
	}
	w.enc.StreamError(errorInfo(f))
	_ = w.enc.Close()
	return w.s.Err
}

// Finish 见 plugin.ClientWriter。
func (w *writer) Finish(o plugin.Out) error {
	w.use(o)
	if w.raw {
		return nil
	}
	_ = w.enc.Close()
	return w.s.Err
}

func errorInfo(f plugin.Failure) ir.ErrorInfo {
	if e, ok := f.Detail.(ir.ErrorInfo); ok {
		return e
	}
	return ir.ErrorInfo{Status: f.Status, Type: ir.ErrType(f.Code), Message: f.Message}
}
