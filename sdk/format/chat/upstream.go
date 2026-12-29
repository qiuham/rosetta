package chat

import (
	"cmp"
	"errors"
	"fmt"
	"strings"
	"time"

	"rosetta/sdk/convert"
	"rosetta/sdk/errtab"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/opt"
	"rosetta/sdk/sse"
)

// 上游方向：chat 格式的上游转换器 Upstream，和它用的几样（chat 报文的编码、回复的解码、错误体的读法）。
// 入口方向（Entry）和上游方向共用编解码，只在本包定义一次。转换器（例 conv/deepseek）登记它，自己只写选项默认值。
//
// POST {地址}{chat_path}，鉴权头 Authorization: Bearer，没有默认身份。不改请求原文、不读用量窗口头，错误只查错误表
// （默认是空的：上游的错误一律回给客户端）。chat 入口来的请求两头直通，原文只改选项管的字段（PassRequest）；别的入口走中间格式，
// 请求一律流式，带 stream_options.include_usage。以前是 conv/chat 的 compatible-chat（v5-deepseek 搬来）。

// Decoder 把 chat 的流或整个回复解成中间格式事件（见 decoder）。
type Decoder = decoder

// Failure 是流里来的失败（{"error":{…}}）；没有时为 nil。
func (d *decoder) Failure() *ir.Failure { return d.failure }

// EncodeRequest 把中间值编成 chat 的请求体。
func (c Codec) EncodeRequest(r *ir.Request, opts EncodeOptions) ([]byte, ir.Dropped, error) {
	return c.encodeRequest(r, opts)
}

// DecodeStream 建一个协议解码器。
func (Codec) DecodeStream(r *ir.Request) *Decoder { return newDecoder(r) }

// EncodeStream 按客户端回复参数建客户端写者。
func (Codec) EncodeStream(ins convert.Inspect) convert.ClientWriter[ir.Event] {
	w := &writer{stream: ins.ClientStream}
	w.enc = Codec{}.encodeReply(&w.s, ins.ClientStream, ins.Reply == replyUsage)
	return w
}

// ErrorCodes 读错误体里的 error.code 和 error.type（没有时是空串），错误表按它们查。
func ErrorCodes(body []byte) (code, typ string) {
	e, _ := errorFields(body)
	return e.code, e.typ
}

// ParseError 把上游的错误回复读成中间格式的错误。
func ParseError(status int, body []byte) ir.ErrorInfo { return parseError(status, body) }

// Options 是 Upstream 的选项。转换器的选项结构嵌它（yaml:",inline"），可以再加自己的项（例 conv/deepseek 加余额查询）；
// Upstream 经 ChatOptions 取它。
type Options struct {
	llm.Common `yaml:",inline"`
	opt.Base   `yaml:",inline"`
	// ChatPath 是对话的路径，接在号的地址后面（OpenAI Chat Completions 是 /chat/completions）。
	ChatPath string `yaml:"chat_path" jsonschema:"title=Chat 路径,description=接在地址后面,section=connection,order=20"`
	// MaxToolName 是工具名的最大长度，超长的缩短（OpenAI 的函数名限 64 个字符）。
	MaxToolName int `yaml:"max_tool_name" jsonschema:"title=工具名上限,description=超长的工具名会缩短,minimum=8,section=body,order=50"`
	// ReasoningPassback 控制 assistant 思考是否回传：tool_calls（只在带工具调用的轮次回传，默认）、always、never。
	ReasoningPassback string `yaml:"reasoning_passback" jsonschema:"title=思考回传,description=思考回传方式,enum=tool_calls:只在带工具调用的轮次,enum=always:总是回传,enum=never:不回传,section=body,order=60"`
}

// ChatOptions 返回 o 自己：嵌了 Options 的转换器选项结构经它交给 Upstream。
func (o *Options) ChatOptions() *Options { return o }

// DefaultOptions 是 OpenAI Chat Completions 的标准值：转换器的默认值没给（Attempt.Opts 为空）时用。
func DefaultOptions() Options {
	return Options{ChatPath: "/chat/completions", MaxToolName: 64, ReasoningPassback: ReasoningToolCalls}
}

// presets 是错误表许用的信号预设。credential_invalid 也许用：api key 不刷新，凭据回“不刷新”，核心摘除这个号、换号。
var presets = llm.Presets(llm.PresetUsageLimit, llm.PresetUsageWindow, llm.PresetRetryAfter, llm.PresetRetryOther,
	llm.PresetCredentialInvalid, llm.PresetStripThinking, llm.PresetReturn, llm.PresetCooldown, llm.PresetCooldownBackoff,
	llm.PresetModelMissing, llm.PresetDisable)

// Fixed 是 Upstream 自己写的固定头：headers、pass_headers 选项里写了就报错（登记时写进 reg.Upstream.Fixed）。
var Fixed = []string{"X-Api-Key", "Authorization", "Content-Type", "Accept"}

// Validate 查选项。
func (o *Options) Validate() error {
	var errs []error
	if err := o.Base.Validate(); err != nil {
		errs = append(errs, err)
	}
	if err := o.Common.Validate(presets); err != nil {
		errs = append(errs, err)
	}
	if err := o.ValidateParams(llm.StandardParams); err != nil {
		errs = append(errs, err)
	}
	if err := o.CheckFixed(Fixed); err != nil {
		errs = append(errs, err)
	}
	if !strings.HasPrefix(o.ChatPath, "/") {
		errs = append(errs, fmt.Errorf("chat_path 要以 / 开头：%q", o.ChatPath))
	}
	switch o.ReasoningPassback {
	case "", ReasoningToolCalls, ReasoningAlways, ReasoningNever:
	default:
		errs = append(errs, fmt.Errorf("reasoning_passback 只能是 tool_calls、always 或 never：%q", o.ReasoningPassback))
	}
	return errors.Join(errs...)
}

// Upstream 是 chat 格式的上游转换器，实现 convert.Upstream[ir.Request, ir.Event]。零值可用。
// 它也是 Steps 的标准做法：转换器嵌它、改写其中几步，再在自己的 Build 里调 BuildWith（docs/sdk.md 2.1“继承再改写”，同 claude.Upstream）。
type Upstream struct{}

var _ convert.Upstream[ir.Request, ir.Event] = Upstream{}

// Steps 是 BuildWith 分开的几步（同 claude.Steps）。Go 的嵌入没有虚函数：改写了某一步的转换器要把自己交给 BuildWith。
type Steps interface {
	// Options 是这次尝试的选项。标准做法：Attempt.Opts 嵌了 Options 时取它（ChatOptions），否则用 DefaultOptions。
	Options(a *convert.Attempt) *Options
	// Headers 是请求头。标准做法：pass_headers 挑的客户端头 → headers 选项 → 鉴权槽 Authorization → 固定头。
	Headers(o *Options, in convert.Input[ir.Request], a *convert.Attempt) convert.Header
	// Signal 是这次尝试的报错判法。标准做法见 Signal（包级函数）。
	Signal(o *Options, a *convert.Attempt) Signaler
	// Head 修饰读者交给核心的回复头说明（convert.Head）。标准做法原样返回。
	Head(o *Options, a *convert.Attempt, h convert.Header, head convert.Head) convert.Head
}

var _ Steps = Upstream{}

// Format 返回 chat。
func (Upstream) Format() string { return string(llm.FormatChat) }

// Options 见 Steps。
func (Upstream) Options(a *convert.Attempt) *Options {
	if x, ok := a.Opts.(interface{ ChatOptions() *Options }); ok {
		return x.ChatOptions()
	}
	d := DefaultOptions()
	return &d
}

// Headers 见 Steps。
func (Upstream) Headers(o *Options, in convert.Input[ir.Request], a *convert.Attempt) convert.Header {
	var client convert.Header
	if in.Raw != nil {
		client = in.Raw.Header
	}
	h := append(o.Apply(o.Pass(o.Profile(nil), client)),
		convert.Field{Name: "Authorization", Slot: convert.SlotRequired},
		convert.Field{Name: "Content-Type", Value: "application/json"})
	// 同格式非流式直通按客户端原样发，不请求流式，不加 SSE Accept；转换和流式请求一律流式。
	if a == nil || a.ClientStream || !passes(in, a) {
		h = append(h, convert.Field{Name: "Accept", Value: "text/event-stream"})
	}
	return h
}

// Signal 见 Steps：包级的 Signal。
func (Upstream) Signal(o *Options, a *convert.Attempt) Signaler { return Signal(&o.Common, a.Now) }

// Head 见 Steps：原样返回。
func (Upstream) Head(_ *Options, _ *convert.Attempt, _ convert.Header, head convert.Head) convert.Head {
	return head
}

// Build 见 convert.Upstream：BuildWith(Upstream{}, …)。
func (u Upstream) Build(in convert.Input[ir.Request], a *convert.Attempt) (*convert.OutRequest, convert.UpstreamReader[ir.Event], error) {
	return BuildWith(u, in, a)
}

// passes 报告这次请求按原文直通：同格式的客户端请求。选项在原文上做（PassRequest），不会因为写了选项改走中间格式。
func passes(in convert.Input[ir.Request], a *convert.Attempt) bool {
	return in.Raw != nil && len(in.Raw.Body) > 0 && a.ClientFormat == string(llm.FormatChat)
}

// BuildWith 按 s 的几步生成上游请求和读者。直通（passes）时只在请求原文上改选项管的字段（PassRequest）；转换时 ir.Prepare，再生成请求体。
func BuildWith(s Steps, in convert.Input[ir.Request], a *convert.Attempt) (*convert.OutRequest, convert.UpstreamReader[ir.Event], error) {
	if a.Op != "" {
		return nil, nil, fmt.Errorf("chat 格式的上游不认识操作 %q", a.Op)
	}
	o := s.Options(a)
	out := &convert.OutRequest{Transport: convert.TransportHTTP, Method: "POST", Path: o.ChatPath, Header: s.Headers(o, in, a), TLS: o.TLS}
	head := func(h convert.Header, x convert.Head) convert.Head { return s.Head(o, a, h, x) }
	sig := s.Signal(o, a)
	if passes(in, a) {
		opts := ir.PassOptionsOf(&o.Common, a, in.Raw.Body)
		out.Model = cmp.Or(opts.Model, a.Model)
		body, _, err := Codec{}.PassRequest(in.Raw.Body, opts)
		if err != nil {
			return nil, nil, err
		}
		out.Body, out.UpstreamStream = body, a.ClientStream
		return out, &RawReader{Dec: Codec{}.DecodeStream(&ir.Request{}), Sig: sig, HeadHook: head}, nil
	}
	mid, err := in.Request()
	if err != nil {
		return nil, nil, err
	}
	r := ir.Prepare(mid, &o.Common, a)
	body, _, err := Codec{}.EncodeRequest(r, EncodeOptions{MaxToolName: o.MaxToolName, ReasoningPassback: o.ReasoningPassback})
	if err != nil {
		return nil, nil, err
	}
	out.Model, out.Body, out.UpstreamStream = r.Model, body, true
	return out, &Reader{Dec: Codec{}.DecodeStream(r), ID: a.RequestID, Created: a.Start.Unix(), Sig: sig, HeadHook: head}, nil
}

// Signaler 按上游的错误算信号：状态码、回复头、错误体。
type Signaler func(status int, h convert.Header, body []byte) convert.Signal

// Signal 是标准的报错判法：按错误表算信号，错误码先查 error.code，再查 error.type；查不到时回错（Return）。叫等多久读 Retry-After。
func Signal(c *llm.Common, now time.Time) Signaler {
	return func(status int, h convert.Header, body []byte) convert.Signal {
		code, typ := ErrorCodes(body)
		f := errtab.Facts{Now: now, Wait: llm.Wait(h.Get("Retry-After"), now)}
		if s, ok := c.Signal(c.Lookup(status, code, typ), f); ok {
			return s
		}
		return convert.Signal{Then: convert.Return}
	}
}

// framerOf 按回复头选分帧：SSE 按 SSE 切，否则整个报文体算一个事件（非流式的 chat.completion，或上游不理 stream）。
// hook 是 Steps.Head（nil 时原样）。
func framerOf(h convert.Header, hook func(convert.Header, convert.Head) convert.Head) convert.Head {
	head := convert.Head{Framer: convert.WholeBody}
	if strings.HasPrefix(strings.ToLower(h.Get("Content-Type")), "text/event-stream") {
		head.Framer = sse.Framer
	}
	if hook != nil {
		return hook(h, head)
	}
	return head
}

// RawReader 是回复直通时的读者：帧原样写给客户端，这里只看开没开内容块、结束没有、失败没有。转换器要多看几样时嵌它、改写方法。
type RawReader struct {
	Dec      *Decoder
	Hdr      convert.Header
	Sig      Signaler
	HeadHook func(h convert.Header, head convert.Head) convert.Head // Steps.Head；nil 时原样
}

// ReadHead 见 convert.UpstreamReader。
func (r *RawReader) ReadHead(_ int, h convert.Header) convert.Head {
	r.Hdr = h
	head := convert.Head{Framer: convert.WholeBody, Raw: true}
	if strings.HasPrefix(strings.ToLower(h.Get("Content-Type")), "text/event-stream") {
		head.Framer = sse.Framer
	}
	if r.HeadHook != nil {
		return r.HeadHook(h, head)
	}
	return head
}

// Feed 见 convert.UpstreamReader。
func (r *RawReader) Feed(ev convert.RawEvent, out *convert.Step[ir.Event]) {
	out.Raw = append(out.Raw, ev)
	r.Emit(r.Dec.Feed(sse.Of(ev)), out)
}

// Emit 把看到的事件交给核心；流里来了错误时把错误原样当错误体，写信号。
func (r *RawReader) Emit(evs []ir.Event, out *convert.Step[ir.Event]) {
	out.Flush = ir.HasContent(evs)
	out.Content, out.ContentSet = r.Dec.Content(), true
	out.Meter = ir.UsageMeters(out.Meter, evs)
	if fl := r.Dec.Failure(); fl != nil {
		out.Failure = &convert.Failure{Status: fl.Status, Header: convert.Header{{Name: "Content-Type", Value: "application/json"}}, Body: fl.Body}
		out.Signal = r.Sig(fl.Status, r.Hdr, fl.Body)
	}
}

// Finish 见 convert.UpstreamReader。
func (r *RawReader) Finish(out *convert.Step[ir.Event]) bool {
	evs, complete := r.Dec.Finish()
	r.Emit(evs, out)
	return complete
}

// Classify 见 convert.UpstreamReader：上游的错误回复照原状态、原文回。
func (r *RawReader) Classify(e *convert.ErrReply) convert.Verdict {
	return convert.Verdict{Signal: r.Sig(e.Status, e.Header, e.Body), Failure: convert.RawFailure(e)}
}

// Reader 是转换时的读者。转换器要多看几样时嵌它、改写方法。
type Reader struct {
	Dec      *Decoder
	ID       string // 上游没给回复编号时用请求编号
	Created  int64  // 上游没给创建时刻时用收到请求的时刻
	Hdr      convert.Header
	Sig      Signaler
	HeadHook func(h convert.Header, head convert.Head) convert.Head // Steps.Head；nil 时原样
}

// ReadHead 见 convert.UpstreamReader。
func (r *Reader) ReadHead(_ int, h convert.Header) convert.Head {
	r.Hdr = h
	return framerOf(h, r.HeadHook)
}

// Feed 见 convert.UpstreamReader。
func (r *Reader) Feed(ev convert.RawEvent, out *convert.Step[ir.Event]) {
	r.Emit(r.Dec.Feed(sse.Of(ev)), out)
}

// Emit 把解出的事件交给核心：补回复编号、创建时刻，写用量；流里来了错误时写失败和信号。
func (r *Reader) Emit(evs []ir.Event, out *convert.Step[ir.Event]) {
	ir.FillMessage(evs, r.ID, r.Created)
	out.Events = append(out.Events, evs...)
	out.Flush = ir.HasContent(evs)
	out.Content, out.ContentSet = r.Dec.Content(), true
	out.Meter = ir.UsageMeters(out.Meter, evs)
	if fl := r.Dec.Failure(); fl != nil {
		f := parseError(fl.Status, fl.Body).Failure()
		out.Failure, out.Signal = &f, r.Sig(fl.Status, r.Hdr, fl.Body)
	}
}

// Finish 见 convert.UpstreamReader。
func (r *Reader) Finish(out *convert.Step[ir.Event]) bool {
	evs, complete := r.Dec.Finish()
	r.Emit(evs, out)
	return complete
}

// Classify 见 convert.UpstreamReader。
func (r *Reader) Classify(e *convert.ErrReply) convert.Verdict {
	return convert.Verdict{Signal: r.Sig(e.Status, e.Header, e.Body), Failure: parseError(e.Status, e.Body).Failure()}
}
