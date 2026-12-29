package responses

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

// 上游方向：responses 格式（OpenAI Responses）的上游转换器 Upstream，和它用的几样：请求编码（Encoder，up_request.go、
// up_input.go、up_tools.go）、流的解码（Decoder，up_stream.go、up_items.go、up_terminal.go）、直通时看流（Watcher）、
// 错误体的读法（ParseError、ErrorFields）。转换器 openai（conv/codex）照官方 Codex 组装时也用这几样（编码器的导出方法）；
// Upstream 由只有 API key 的转换器登记（例 conv/deepseek），转换器自己只写选项默认值。以前是 conv/codex 的 compatible-responses
// 和 Codex 的编解码（v5-deepseek 搬来）。请求生成按 Responses 协议写；Codex 订阅后端的专属策略在 conv/codex。
//
// Upstream：POST {地址}{responses_path}，鉴权头 Authorization: Bearer，没有默认身份。Responses 入口来的请求两头直通
// （流式、非流式都直通，请求原文只改选项管的字段，见 PassRequest）；别的入口走中间格式。不读用量窗口头，错误只查错误表
// （默认是空的：上游的错误一律回给客户端）。

// NewWatcher 建一个回复直通时看流用的 Watcher。
func NewWatcher() Watcher { return Watcher{Decoder: Codec{}.DecodeStream(&ir.Request{})} }

// Options 是 Upstream 的选项。转换器的选项结构嵌它（yaml:",inline"），可以再加自己的项（例 conv/deepseek 加余额查询）；
// Upstream 经 ResponsesOptions 取它。
type Options struct {
	llm.Common `yaml:",inline"`
	opt.Base   `yaml:",inline"`
	// ResponsesPath 是对话的路径，接在号的地址后面（OpenAI Responses 接口是 /responses）。
	ResponsesPath string `yaml:"responses_path" jsonschema:"title=Responses 路径,description=接在地址后面,section=connection,order=20"`
}

// ResponsesOptions 返回 o 自己：嵌了 Options 的转换器选项结构经它交给 Upstream。
func (o *Options) ResponsesOptions() *Options { return o }

// DefaultOptions 是 OpenAI Responses 的标准值：转换器的默认值没给（Attempt.Opts 为空）时用。
func DefaultOptions() Options { return Options{ResponsesPath: "/responses"} }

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
	if !strings.HasPrefix(o.ResponsesPath, "/") {
		errs = append(errs, fmt.Errorf("responses_path 要以 / 开头：%q", o.ResponsesPath))
	}
	return errors.Join(errs...)
}

// Upstream 是 responses 格式的上游转换器，实现 convert.Upstream[ir.Request, ir.Event]。零值可用。
// 它也是 Steps 的标准做法：转换器嵌它、改写其中几步，再在自己的 Build 里调 BuildWith（docs/sdk.md 2.1“继承再改写”，同 claude.Upstream）。
type Upstream struct{}

var _ convert.Upstream[ir.Request, ir.Event] = Upstream{}

// Steps 是 BuildWith 分开的几步（同 claude.Steps）。Go 的嵌入没有虚函数：改写了某一步的转换器要把自己交给 BuildWith。
type Steps interface {
	// Options 是这次尝试的选项。标准做法：Attempt.Opts 嵌了 Options 时取它（ResponsesOptions），否则用 DefaultOptions。
	Options(a *convert.Attempt) *Options
	// Headers 是请求头。标准做法：pass_headers 挑的客户端头 → headers 选项 → 鉴权槽 Authorization → 固定头。
	Headers(o *Options, in convert.Input[ir.Request], a *convert.Attempt) convert.Header
	// Signal 是这次尝试的报错判法。标准做法见 Signal（包级函数）。
	Signal(o *Options, a *convert.Attempt) Signaler
	// Head 修饰读者交给核心的回复头说明（convert.Head）。标准做法原样返回。
	Head(o *Options, a *convert.Attempt, h convert.Header, head convert.Head) convert.Head
}

var _ Steps = Upstream{}

// EncodeOptions 是 Responses 请求编码选项（Batch A 暂无字段；Batch B 再补 profile/协议策略）。
type EncodeOptions struct{}

// EncodeRequest 从中间格式生成 Responses 请求体。
func (Codec) EncodeRequest(r *ir.Request, _ EncodeOptions) ([]byte, ir.Dropped, error) {
	return Codec{}.encodeRequest(r)
}

// DecodeStream 建一个协议解码器（每次尝试一个）。r 是发给上游的中间值：工具名按它的 ToolNames 换回客户端原名。
func (Codec) DecodeStream(r *ir.Request) *Decoder { return Codec{}.decodeStream(r) }

// EncodeStream 按客户端回复参数建客户端写者。
func (Codec) EncodeStream(ins convert.Inspect) convert.ClientWriter[ir.Event] {
	w := &writer{stream: ins.ClientStream}
	w.enc = Codec{}.encodeStream(&w.s, ins.ClientStream)
	return w
}

// Format 返回 responses。
func (Upstream) Format() string { return string(llm.FormatResponses) }

// Options 见 Steps。
func (Upstream) Options(a *convert.Attempt) *Options {
	if x, ok := a.Opts.(interface{ ResponsesOptions() *Options }); ok {
		return x.ResponsesOptions()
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
	return h // 转换时生成的请求都是流式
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
	return in.Raw != nil && len(in.Raw.Body) > 0 && a.ClientFormat == string(llm.FormatResponses)
}

// BuildWith 按 s 的几步生成上游请求和读者。直通（passes）时只在请求原文上改选项管的字段（PassRequest）；转换时 ir.Prepare，再生成请求体。
func BuildWith(s Steps, in convert.Input[ir.Request], a *convert.Attempt) (*convert.OutRequest, convert.UpstreamReader[ir.Event], error) {
	if a.Op != "" {
		return nil, nil, fmt.Errorf("responses 格式的上游不认识操作 %q", a.Op)
	}
	o := s.Options(a)
	out := &convert.OutRequest{Transport: convert.TransportHTTP, Method: "POST", Path: o.ResponsesPath, Header: s.Headers(o, in, a), TLS: o.TLS}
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
		return out, &RawReader{Watch: NewWatcher(), Sig: sig, HeadHook: head}, nil
	}
	mid, err := in.Request()
	if err != nil {
		return nil, nil, err
	}
	r := ir.Prepare(mid, &o.Common, a)
	body, _, err := Codec{}.EncodeRequest(r, EncodeOptions{})
	if err != nil {
		return nil, nil, err
	}
	out.Model, out.Body, out.UpstreamStream = r.Model, body, true
	return out, &Reader{Dec: Codec{}.DecodeStream(r), ID: a.RequestID, Created: a.Start.Unix(), Sig: sig, HeadHook: head}, nil
}

// Signaler 按上游的错误算信号：状态码、回复头、错误体。
type Signaler func(status int, h convert.Header, body []byte) convert.Signal

// Signal 是标准的报错判法：按错误表算信号，错误码先查 error.code，再查 error.type；查不到时回错（Return）。
// 冷却到哪个时刻读错误体的 resets_at、resets_in_seconds，叫等多久读 Retry-After。
func Signal(c *llm.Common, now time.Time) Signaler {
	return func(status int, h convert.Header, body []byte) convert.Signal {
		if _, ok := ContextLengthError(status, body); ok {
			return convert.Signal{Then: convert.Return, Reason: "context-too-large"}
		}
		e := ErrorFields(body)
		f := errtab.Facts{Now: now, Wait: llm.Wait(h.Get("Retry-After"), now)}
		if t, ok := llm.ParseInstant(e.ResetsAt); ok {
			f.ResetAt = t
		} else if sec, ok := llm.ParseNumber(e.ResetsIn); ok && sec > 0 {
			f.ResetAt = now.Add(time.Duration(min(sec, convert.MaxEject.Seconds()) * float64(time.Second)))
		}
		if s, ok := c.Signal(c.Lookup(status, e.Code, e.Type), f); ok {
			return s
		}
		return convert.Signal{Then: convert.Return}
	}
}

// headHook 是读者交给核心的回复头说明的修饰（Steps.Head）；nil 时原样。
func headHook(f func(convert.Header, convert.Head) convert.Head, h convert.Header, head convert.Head) convert.Head {
	if f == nil {
		return head
	}
	return f(h, head)
}

// RawReader 是回复直通时的读者：帧原样写给客户端，这里只看开没开内容块、结束没有、失败没有。
// 转换器要多看几样时嵌它、改写方法，在改写的方法里先调它的。
type RawReader struct {
	Watch    Watcher
	Hdr      convert.Header
	Sig      Signaler
	HeadHook func(h convert.Header, head convert.Head) convert.Head // Steps.Head；nil 时原样
}

// ReadHead 见 convert.UpstreamReader：回复是 SSE 就按 SSE 切，否则整个报文体算一个事件。
func (r *RawReader) ReadHead(_ int, h convert.Header) convert.Head {
	r.Hdr = h
	head := convert.Head{Framer: convert.WholeBody}
	if strings.HasPrefix(h.Get("Content-Type"), "text/event-stream") {
		head.Framer = sse.Framer
	}
	head.Raw = true
	return headHook(r.HeadHook, h, head)
}

// Feed 见 convert.UpstreamReader。先看失败再决定是否写原始帧：上下文超限不能把原失败帧写出去。
func (r *RawReader) Feed(ev convert.RawEvent, out *convert.Step[ir.Event]) {
	evs, err := r.Watch.Feed(sse.Of(ev))
	if err != nil {
		out.Raw = append(out.Raw, ev)
		return
	}
	if fl := r.Watch.Failure(); fl != nil {
		if info, ok := ContextLengthError(fl.Status, fl.Body); ok {
			out.Raw, out.Events, out.Flush = nil, nil, false
			f := info.Failure()
			out.Failure, out.Signal = &f, r.Sig(fl.Status, r.Hdr, fl.Body)
			return
		}
	}
	out.Raw = append(out.Raw, ev)
	r.Emit(evs, out)
}

// Emit 把看到的事件交给核心；流里来了错误时把错误事件原样当错误体（按推断的状态码），写信号。
// 上下文超限时给规范化错误（不带原 Body），由客户端格式写标准错误体/精简 response.failed。
func (r *RawReader) Emit(evs []ir.Event, out *convert.Step[ir.Event]) {
	out.Meter = ir.UsageMeters(out.Meter, evs)
	if fl := r.Watch.Failure(); fl != nil {
		if info, ok := ContextLengthError(fl.Status, fl.Body); ok {
			out.Flush, out.Events = false, nil
			f := info.Failure()
			out.Failure, out.Signal = &f, r.Sig(fl.Status, r.Hdr, fl.Body)
			return
		}
		out.Flush = ir.HasContent(evs)
		out.Failure = &convert.Failure{Status: fl.Status, Header: convert.Header{{Name: "Content-Type", Value: "application/json"}}, Body: fl.Body}
		out.Signal = r.Sig(fl.Status, r.Hdr, fl.Body)
		return
	}
	out.Flush = ir.HasContent(evs)
}

// Finish 见 convert.UpstreamReader。
func (r *RawReader) Finish(out *convert.Step[ir.Event]) bool {
	evs, complete := r.Watch.Finish()
	r.Emit(evs, out)
	return complete
}

// Classify 见 convert.UpstreamReader：上游的错误回复照原状态、原文回；上下文超限规范化成 400 错误。
func (r *RawReader) Classify(e *convert.ErrReply) convert.Verdict {
	sig := r.Sig(e.Status, e.Header, e.Body)
	if info, ok := ContextLengthError(e.Status, e.Body); ok {
		return convert.Verdict{Signal: sig, Failure: info.Failure()}
	}
	return convert.Verdict{Signal: sig, Failure: convert.RawFailure(e)}
}

// Reader 是转换时的读者：回复一律按 SSE 切，坏的事件跳过。转换器要多看几样时嵌它、改写方法。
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
	return headHook(r.HeadHook, h, convert.Head{Framer: sse.Framer})
}

// Feed 见 convert.UpstreamReader。
func (r *Reader) Feed(ev convert.RawEvent, out *convert.Step[ir.Event]) {
	evs, err := r.Dec.Feed(sse.Of(ev))
	if err != nil {
		return
	}
	r.Emit(evs, out)
}

// Emit 把解出的事件交给核心：补回复编号、创建时刻，写用量；流里来了错误时写失败和信号。
func (r *Reader) Emit(evs []ir.Event, out *convert.Step[ir.Event]) {
	ir.FillMessage(evs, r.ID, r.Created)
	out.Events = append(out.Events, evs...)
	out.Flush = ir.HasContent(evs)
	out.Meter = ir.UsageMeters(out.Meter, evs)
	if fl := r.Dec.Failure(); fl != nil {
		f := ParseError(fl.Status, fl.Body).Failure()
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
	return convert.Verdict{Signal: r.Sig(e.Status, e.Header, e.Body), Failure: ParseError(e.Status, e.Body).Failure()}
}

// Done 说流已经完整结束（见过 response.completed 或 response.incomplete 的结尾）。
func (d *Decoder) Done() bool { return d.done }
