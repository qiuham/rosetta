package claude

import (
	"strconv"
	"strings"

	"rosetta/sdk/convert"
	"rosetta/sdk/jsonv"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/sse"
)

// Client 是 Claude 客户端转换器，实现 convert.Client[ir.Request, ir.Event]。零值可用：答对话（POST /v1/messages）。
// 数 token（POST /v1/messages/count_tokens，按路径认，见 Op）：读法同对话，只是操作不同，也不粘会话
// （以前转发数 token 时轮流挑号，不看会话）。
type Client struct{}

// opCountTokens 同 llm.OpCountTokens。
const opCountTokens = llm.OpCountTokens

var _ convert.Client[ir.Request, ir.Event] = Client{}

// Format 返回 claude。
func (Client) Format() string { return string(llm.FormatClaude) }

// Inspect 见 convert.Client：路由键是 model；粘性键按 SessionOrder 取第一个有值的会话标识候选；操作按路径认（Op）。
func (e Client) Inspect(r *convert.Req) (convert.Inspect, error) {
	body := parsed(r)
	info, err := Codec{}.peek(body, r.Header)
	if err != nil {
		return convert.Inspect{}, err
	}
	ins := convert.Inspect{RouteKey: info.Model, ClientStream: info.Stream, Op: e.Op(r.Path),
		Client: convert.ClientInfoOf(r.Header, info.Model, info.Effort)}
	if ins.Op == "" {
		ins.StickyKey = pickSession(info.SessionCands)
		ins.Class = llm.Classify(view(body.JSON))
	}
	return ins, nil
}

// view 是请求类别要看的几样（llm.View；规则在 llm.Classify）。只读，不建中间值。
func view(n *jsonv.Node) llm.View {
	v := llm.View{HasSystem: n.Get("system") != nil, HasThinking: n.Get("thinking") != nil, HasFallbacks: n.Get("fallbacks") != nil}
	if mt := n.Get("max_tokens"); mt != nil && mt.Kind() == jsonv.KindNumber {
		v.MaxTokens, _ = strconv.Atoi(mt.Num())
	}
	viewMessages(&v, n.Get("messages"))
	if p := n.Get("output_config").Get("format"); text(p.Get("type")) == "json_schema" {
		props := p.Get("schema").Get("properties")
		v.TitleSchema = props != nil && props.Kind() == jsonv.KindObject && props.Len() == 1 && props.Key(0) == "title"
	}
	// 子代理：Claude Code 在 system 第一块的 billing 文字里自己写 cc_is_subagent=true
	if sys := n.Get("system"); sys != nil && sys.Kind() == jsonv.KindArray && sys.Len() > 0 {
		v.Subagent = strings.Contains(text(sys.Index(0).Get("text")), "cc_is_subagent=true")
	}
	return v
}

// viewMessages 读消息条数、只有一条用户消息时的字符串内容、最后一条用户消息的第一段文字。
func viewMessages(v *llm.View, ms *jsonv.Node) {
	if ms == nil || ms.Kind() != jsonv.KindArray || ms.Len() == 0 {
		return
	}
	v.Messages = ms.Len()
	last := ms.Index(ms.Len() - 1)
	if text(last.Get("role")) != "user" {
		return
	}
	switch c := last.Get("content"); {
	case c != nil && c.Kind() == jsonv.KindString:
		v.LastUserText = c.Str()
		if ms.Len() == 1 {
			v.OnlyText = c.Str()
		}
	case c != nil && c.Kind() == jsonv.KindArray && c.Len() > 0:
		v.LastUserText = text(c.Index(0).Get("text"))
	}
}

// text 是字符串节点的值；不是字符串时空串。
func text(n *jsonv.Node) string {
	if n == nil || n.Kind() != jsonv.KindString {
		return ""
	}
	return n.Str()
}

func pickSession(cands map[string]string) string {
	for _, name := range (Codec{}).SessionOrder() {
		if v := cands[name]; v != "" {
			return v
		}
	}
	return ""
}

// parsed 是解析好的请求体：Inspect 解析一次放进 Req.Memo，Decode 直接用。
func parsed(r *convert.Req) jsonv.Body {
	if b, ok := r.Memo.(jsonv.Body); ok {
		return b
	}
	b := jsonv.ParseBody(r.Body)
	r.Memo = b
	return b
}

// Decode 见 convert.Client。
func (Client) Decode(r *convert.Req) (*ir.Request, error) {
	return Codec{}.DecodeRequest(parsed(r), r.Header)
}

// Writer 见 convert.Client。
func (Client) Writer(ins convert.Inspect) convert.ClientWriter[ir.Event] {
	return Codec{}.EncodeStream(ins)
}

// sink 是编码器写回复的出口（sse.Out 实现它）。
type sink interface {
	Head(status int, h convert.Header) // 回复头，只调一次，在第一个 Event 之前
	Event(ev *sse.Event)               // 一个 SSE 事件；非流式时整个回复体算一个事件，Name 为空
}

// writer 是一次尝试的写者：包着以前的编码器。回复直通时原始帧照写，写过内容以后网关自己的错误写成 error 事件。
type writer struct {
	s   sse.Out
	enc *encoder
	raw bool // 回复直通：核心调过 Head
}

func (w *writer) use(o convert.Out) { w.s.O = o }

// Head 见 convert.ClientWriter：回复直通时照上游的头写。
func (w *writer) Head(o convert.Out, status int, h convert.Header) error {
	w.raw = true
	o.Head(status, h)
	return nil
}

// WriteRaw 见 convert.ClientWriter：原始帧照写。
func (w *writer) WriteRaw(o convert.Out, ev convert.RawEvent) error { return o.Write(ev.Frame) }

// Write 见 convert.ClientWriter。
func (w *writer) Write(o convert.Out, evs []ir.Event) error {
	w.use(o)
	w.enc.Write(evs...)
	return w.s.Err
}

// Fail 见 convert.ClientWriter：照原文的错误原样回，别的写成 Claude 错误体。
func (w *writer) Fail(o convert.Out, f convert.Failure) error {
	w.use(o)
	if f.Body != nil {
		o.Head(f.Status, convert.WithoutHop(f.Header))
		return o.Write(f.Body)
	}
	w.enc.Fail(ErrorInfo(f))
	_ = w.enc.Close() // 以前 pipeline 回完错误总要 Close 一次：已经关了就什么都不做
	return w.s.Err
}

// StreamError 见 convert.ClientWriter。回复直通时：上游的错误事件已经随流原样写出，不再写；
// 网关自己的错误写成 error 事件（以前 pipeline 直接转发时的 ErrorEvent）。
func (w *writer) StreamError(o convert.Out, f convert.Failure) error {
	w.use(o)
	if f.Body != nil {
		return nil
	}
	if w.raw {
		return o.Write(sse.EncodeEvent(nil, &sse.Event{Name: "error", Data: jsonv.ParseBodyTrusted(ErrorBody(ErrorInfo(f)))}))
	}
	w.enc.StreamError(ErrorInfo(f))
	_ = w.enc.Close()
	return w.s.Err
}

// Finish 见 convert.ClientWriter。回复直通时原始帧已经写完，什么都不做。
func (w *writer) Finish(o convert.Out) error {
	w.use(o)
	if w.raw {
		return nil
	}
	_ = w.enc.Close()
	return w.s.Err
}

// ErrorInfo 把核心的错误换成中间格式的错误：上游转换器给了 ir.ErrorInfo 就用它。
func ErrorInfo(f convert.Failure) ir.ErrorInfo {
	if e, ok := f.Detail.(ir.ErrorInfo); ok {
		return e
	}
	return ir.ErrorInfo{Status: f.Status, Type: ir.ErrType(f.Code), Message: f.Message}
}
