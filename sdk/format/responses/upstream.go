package responses

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"rosetta/sdk/errtab"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/opt"
	"rosetta/sdk/plugin"
	"rosetta/sdk/sse"
)

// 上游方向：responses 格式（OpenAI Responses）的上游转换器 Upstream，和它用的几样：请求编码（Encoder，up_request.go、
// up_input.go、up_tools.go）、流的解码（Decoder，up_stream.go、up_items.go、up_terminal.go）、直通时看流（Watcher）、
// 错误体的读法（ParseError、ErrorFields）。插件 openai（conv/codex）照官方 Codex 组装时也用这几样（编码器的导出方法）；
// Upstream 由只有 API key 的插件登记（例 conv/deepseek），插件自己只写选项默认值。以前是 conv/codex 的 compatible-responses
// 和 Codex 的编解码（v5-deepseek 搬来）。请求生成按 Responses 协议写；Codex 订阅后端的专属策略在 conv/codex。
//
// Upstream：POST {地址}{responses_path}，鉴权头 Authorization: Bearer，没有默认身份。Responses 入口来的请求两头直通
// （流式、非流式都直通，请求原文只按 model_map 换模型名）；别的入口走中间格式。不读用量窗口头，错误只查错误表
// （默认是空的：上游的错误一律回给客户端）。

// NewWatcher 建一个回复直通时看流用的 Watcher。
func NewWatcher() Watcher { return Watcher{Decoder: Codec{}.DecodeStream(&ir.Request{})} }

// Options 是 Upstream 的选项。插件的选项结构嵌它（yaml:",inline"），可以再加自己的项（例 conv/deepseek 加余额查询）；
// Upstream 经 ResponsesOptions 取它。
type Options struct {
	llm.Common `yaml:",inline"`
	opt.Base   `yaml:",inline"`
	// ResponsesPath 是对话的路径，接在号的地址后面（OpenAI Responses 接口是 /responses）。
	ResponsesPath string `yaml:"responses_path" jsonschema:"title=Responses 路径,description=接在地址后面,section=connection,order=20"`
}

// ResponsesOptions 返回 o 自己：嵌了 Options 的插件选项结构经它交给 Upstream。
func (o *Options) ResponsesOptions() *Options { return o }

// DefaultOptions 是 OpenAI Responses 的标准值：插件的默认值没给（Attempt.Opts 为空）时用。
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
	if err := o.CheckFixed(Fixed); err != nil {
		errs = append(errs, err)
	}
	if !strings.HasPrefix(o.ResponsesPath, "/") {
		errs = append(errs, fmt.Errorf("responses_path 要以 / 开头：%q", o.ResponsesPath))
	}
	return errors.Join(errs...)
}

// Upstream 是 responses 格式的上游转换器，实现 plugin.Upstream[ir.Request, ir.Event]。零值可用。
// 它也是 Steps 的标准做法：插件嵌它、改写其中几步，再在自己的 Build 里调 BuildWith（docs/sdk.md 2.1“继承再改写”，同 claude.Upstream）。
type Upstream struct{}

var _ plugin.Upstream[ir.Request, ir.Event] = Upstream{}

// Steps 是 BuildWith 分开的几步（同 claude.Steps）。Go 的嵌入没有虚函数：改写了某一步的插件要把自己交给 BuildWith。
type Steps interface {
	// Options 是这次尝试的选项。标准做法：Attempt.Opts 嵌了 Options 时取它（ResponsesOptions），否则用 DefaultOptions。
	Options(a *plugin.Attempt) *Options
	// Headers 是请求头。标准做法：pass_headers 挑的客户端头 → headers 选项 → 鉴权槽 Authorization → 固定头。
	Headers(o *Options, in plugin.Input[ir.Request], a *plugin.Attempt) plugin.Header
	// Signal 是这次尝试的报错判法。标准做法见 Signal（包级函数）。
	Signal(o *Options, a *plugin.Attempt) Signaler
	// Head 修饰读者交给核心的回复头说明（plugin.Head）。标准做法原样返回。
	Head(o *Options, a *plugin.Attempt, h plugin.Header, head plugin.Head) plugin.Head
}

var _ Steps = Upstream{}

// EncodeOptions 是 Responses 请求编码选项（Batch A 暂无字段；Batch B 再补 profile/协议策略）。
type EncodeOptions struct{}

// PassOptions 是同格式报文直通/轻改选项；不配置时 PassRequest 恒等返回原字节。
type PassOptions struct {
	ModelMap map[string]string
}

// EncodeRequest 从中间格式生成 Responses 请求体。
func (Codec) EncodeRequest(r *ir.Request, _ EncodeOptions) ([]byte, ir.Dropped, error) {
	return Codec{}.encodeRequest(r)
}

// PassRequest 把一条 Responses 请求原文按同格式直通处理；目前只支持 model_map，无配置时零解析返回原字节。
func (Codec) PassRequest(raw []byte, opts PassOptions) ([]byte, ir.Dropped, error) {
	if len(opts.ModelMap) == 0 {
		return raw, nil, nil
	}
	c := llm.Common{ModelMap: opts.ModelMap}
	return c.MapBodyModel(raw), nil, nil
}

// DecodeStream 建一个协议解码器（每次尝试一个）。r 是发给上游的中间值：工具名按它的 ToolNames 换回客户端原名。
func (Codec) DecodeStream(r *ir.Request) *Decoder { return Codec{}.decodeStream(r) }

// EncodeStream 按客户端回复参数建客户端写者。
func (Codec) EncodeStream(ins plugin.Inspect) plugin.ClientWriter[ir.Event] {
	w := &writer{stream: ins.ClientStream}
	w.enc = Codec{}.encodeStream(&w.s, ins.ClientStream)
	return w
}

// Format 返回 responses。
func (Upstream) Format() string { return string(llm.FormatResponses) }

// Options 见 Steps。
func (Upstream) Options(a *plugin.Attempt) *Options {
	if x, ok := a.Opts.(interface{ ResponsesOptions() *Options }); ok {
		return x.ResponsesOptions()
	}
	d := DefaultOptions()
	return &d
}

// Headers 见 Steps。
func (Upstream) Headers(o *Options, in plugin.Input[ir.Request], a *plugin.Attempt) plugin.Header {
	var client plugin.Header
	if in.Raw != nil {
		client = in.Raw.Header
	}
	h := append(o.Apply(o.Pass(o.Profile(nil), client)),
		plugin.Field{Name: "Authorization", Slot: plugin.SlotRequired},
		plugin.Field{Name: "Content-Type", Value: "application/json"})
	// 同格式非流式直通按客户端原样发，不请求流式，不加 SSE Accept；转换和流式请求一律流式。
	if !(in.Raw != nil && len(in.Raw.Body) > 0 && a != nil && a.ClientFormat == string(llm.FormatResponses) && !a.ClientStream) {
		h = append(h, plugin.Field{Name: "Accept", Value: "text/event-stream"})
	}
	return h // 转换时生成的请求都是流式
}

// Signal 见 Steps：包级的 Signal。
func (Upstream) Signal(o *Options, a *plugin.Attempt) Signaler { return Signal(&o.Common, a.Now) }

// Head 见 Steps：原样返回。
func (Upstream) Head(_ *Options, _ *plugin.Attempt, _ plugin.Header, head plugin.Head) plugin.Head {
	return head
}

// Build 见 plugin.Upstream：BuildWith(Upstream{}, …)。
func (u Upstream) Build(in plugin.Input[ir.Request], a *plugin.Attempt) (*plugin.OutRequest, plugin.UpstreamReader[ir.Event], error) {
	return BuildWith(u, in, a)
}

// BuildWith 按 s 的几步生成上游请求和读者。直通时请求原文只按 model_map 换模型名（11-26 起）；转换时 ir.Prepare，再生成请求体。
func BuildWith(s Steps, in plugin.Input[ir.Request], a *plugin.Attempt) (*plugin.OutRequest, plugin.UpstreamReader[ir.Event], error) {
	if a.Op != "" {
		return nil, nil, fmt.Errorf("responses 格式的上游不认识操作 %q", a.Op)
	}
	o := s.Options(a)
	out := &plugin.OutRequest{Transport: plugin.TransportHTTP, Method: "POST", Path: o.ResponsesPath, Header: s.Headers(o, in, a), TLS: o.TLS}
	head := func(h plugin.Header, x plugin.Head) plugin.Head { return s.Head(o, a, h, x) }
	sig := s.Signal(o, a)
	if in.Raw != nil && len(in.Raw.Body) > 0 && a.ClientFormat == string(llm.FormatResponses) {
		body, _, err := Codec{}.PassRequest(in.Raw.Body, PassOptions{ModelMap: o.ModelMap})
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
	out.Body, out.UpstreamStream = body, true
	return out, &Reader{Dec: Codec{}.DecodeStream(r), ID: a.RequestID, Created: a.Start.Unix(), Sig: sig, HeadHook: head}, nil
}

// Signaler 按上游的错误算信号：状态码、回复头、错误体。
type Signaler func(status int, h plugin.Header, body []byte) plugin.Signal

// Signal 是标准的报错判法：按错误表算信号，错误码先查 error.code，再查 error.type；查不到时回错（Return）。
// 冷却到哪个时刻读错误体的 resets_at、resets_in_seconds，叫等多久读 Retry-After。
func Signal(c *llm.Common, now time.Time) Signaler {
	return func(status int, h plugin.Header, body []byte) plugin.Signal {
		if _, ok := ContextLengthError(status, body); ok {
			return plugin.Signal{Then: plugin.Return, Reason: "context-too-large"}
		}
		e := ErrorFields(body)
		f := errtab.Facts{Now: now, Wait: llm.Wait(h.Get("Retry-After"), now)}
		if t, ok := llm.ParseInstant(e.ResetsAt); ok {
			f.ResetAt = t
		} else if sec, ok := llm.ParseNumber(e.ResetsIn); ok && sec > 0 {
			f.ResetAt = now.Add(time.Duration(min(sec, plugin.MaxEject.Seconds()) * float64(time.Second)))
		}
		if s, ok := c.Signal(c.Lookup(status, e.Code, e.Type), f); ok {
			return s
		}
		return plugin.Signal{Then: plugin.Return}
	}
}

// headHook 是读者交给核心的回复头说明的修饰（Steps.Head）；nil 时原样。
func headHook(f func(plugin.Header, plugin.Head) plugin.Head, h plugin.Header, head plugin.Head) plugin.Head {
	if f == nil {
		return head
	}
	return f(h, head)
}

// RawReader 是回复直通时的读者：帧原样写给客户端，这里只看开没开内容块、结束没有、失败没有。
// 插件要多看几样时嵌它、改写方法，在改写的方法里先调它的。
type RawReader struct {
	Watch    Watcher
	Hdr      plugin.Header
	Sig      Signaler
	HeadHook func(h plugin.Header, head plugin.Head) plugin.Head // Steps.Head；nil 时原样
}

// ReadHead 见 plugin.UpstreamReader：回复是 SSE 就按 SSE 切，否则整个报文体算一个事件。
func (r *RawReader) ReadHead(_ int, h plugin.Header) plugin.Head {
	r.Hdr = h
	head := plugin.Head{Framer: plugin.WholeBody}
	if strings.HasPrefix(h.Get("Content-Type"), "text/event-stream") {
		head.Framer = sse.Framer
	}
	head.Raw = true
	return headHook(r.HeadHook, h, head)
}

// Feed 见 plugin.UpstreamReader。先看失败再决定是否写原始帧：上下文超限不能把原失败帧写出去。
func (r *RawReader) Feed(ev plugin.RawEvent, out *plugin.Step[ir.Event]) {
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
func (r *RawReader) Emit(evs []ir.Event, out *plugin.Step[ir.Event]) {
	out.Meter = ir.UsageMeters(out.Meter, evs)
	if fl := r.Watch.Failure(); fl != nil {
		if info, ok := ContextLengthError(fl.Status, fl.Body); ok {
			out.Flush, out.Events = false, nil
			f := info.Failure()
			out.Failure, out.Signal = &f, r.Sig(fl.Status, r.Hdr, fl.Body)
			return
		}
		out.Flush = ir.HasContent(evs)
		out.Failure = &plugin.Failure{Status: fl.Status, Header: plugin.Header{{Name: "Content-Type", Value: "application/json"}}, Body: fl.Body}
		out.Signal = r.Sig(fl.Status, r.Hdr, fl.Body)
		return
	}
	out.Flush = ir.HasContent(evs)
}

// Finish 见 plugin.UpstreamReader。
func (r *RawReader) Finish(out *plugin.Step[ir.Event]) bool {
	evs, complete := r.Watch.Finish()
	r.Emit(evs, out)
	return complete
}

// Classify 见 plugin.UpstreamReader：上游的错误回复照原状态、原文回；上下文超限规范化成 400 错误。
func (r *RawReader) Classify(e *plugin.ErrReply) plugin.Verdict {
	sig := r.Sig(e.Status, e.Header, e.Body)
	if info, ok := ContextLengthError(e.Status, e.Body); ok {
		return plugin.Verdict{Signal: sig, Failure: info.Failure()}
	}
	return plugin.Verdict{Signal: sig, Failure: plugin.RawFailure(e)}
}

// Reader 是转换时的读者：回复一律按 SSE 切，坏的事件跳过。插件要多看几样时嵌它、改写方法。
type Reader struct {
	Dec      *Decoder
	ID       string // 上游没给回复编号时用请求编号
	Created  int64  // 上游没给创建时刻时用收到请求的时刻
	Hdr      plugin.Header
	Sig      Signaler
	HeadHook func(h plugin.Header, head plugin.Head) plugin.Head // Steps.Head；nil 时原样
}

// ReadHead 见 plugin.UpstreamReader。
func (r *Reader) ReadHead(_ int, h plugin.Header) plugin.Head {
	r.Hdr = h
	return headHook(r.HeadHook, h, plugin.Head{Framer: sse.Framer})
}

// Feed 见 plugin.UpstreamReader。
func (r *Reader) Feed(ev plugin.RawEvent, out *plugin.Step[ir.Event]) {
	evs, err := r.Dec.Feed(sse.Of(ev))
	if err != nil {
		return
	}
	r.Emit(evs, out)
}

// Emit 把解出的事件交给核心：补回复编号、创建时刻，写用量；流里来了错误时写失败和信号。
func (r *Reader) Emit(evs []ir.Event, out *plugin.Step[ir.Event]) {
	ir.FillMessage(evs, r.ID, r.Created)
	out.Events = append(out.Events, evs...)
	out.Flush = ir.HasContent(evs)
	out.Meter = ir.UsageMeters(out.Meter, evs)
	if fl := r.Dec.Failure(); fl != nil {
		f := ParseError(fl.Status, fl.Body).Failure()
		out.Failure, out.Signal = &f, r.Sig(fl.Status, r.Hdr, fl.Body)
	}
}

// Finish 见 plugin.UpstreamReader。
func (r *Reader) Finish(out *plugin.Step[ir.Event]) bool {
	evs, complete := r.Dec.Finish()
	r.Emit(evs, out)
	return complete
}

// Classify 见 plugin.UpstreamReader。
func (r *Reader) Classify(e *plugin.ErrReply) plugin.Verdict {
	return plugin.Verdict{Signal: r.Sig(e.Status, e.Header, e.Body), Failure: ParseError(e.Status, e.Body).Failure()}
}

// Done 说流已经完整结束（见过 response.completed 或 response.incomplete 的结尾）。
func (d *Decoder) Done() bool { return d.done }
