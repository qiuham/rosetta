package responses

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"rosetta/sdk/errtab"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/llm/session"
	"rosetta/sdk/opt"
	"rosetta/sdk/plugin"
	"rosetta/sdk/sse"
)

// 上游方向：responses 格式（OpenAI Responses）的上游转换器 Upstream，和它用的几样：请求编码（Encoder，up_request.go、
// up_input.go、up_tools.go）、流的解码（Decoder，up_stream.go、up_items.go、up_terminal.go）、直通时看流（Watcher）、
// 错误体的读法（ParseError、ErrorFields）。插件 openai（conv/codex）照官方 Codex 组装时也用这几样（编码器的导出方法）；
// Upstream 由只有 API key 的插件登记（例 conv/deepseek），插件自己只写选项默认值。以前是 conv/codex 的 compatible-responses
// 和 Codex 的编解码（v5-deepseek 搬来）。请求生成照 Codex 后端收的写（推断它们和标准 Responses 一致，见各处注释）。
//
// Upstream：POST {地址}{responses_path}，鉴权头 Authorization: Bearer，没有默认身份。Responses 入口来的请求两头直通
// （流式、非流式都直通，请求原文只按 model_map 换模型名）；别的入口走中间格式。不读用量窗口头，错误只查错误表
// （默认是空的：上游的错误一律回给客户端）。

// NewDecoder 建一个解码器（每次尝试一个）。r 是发给上游的中间值：工具名按它的 ToolNames 换回客户端原名。
func NewDecoder(r *ir.Request) *Decoder { return Codec{}.decodeStream(r) }

// NewWatcher 建一个回复直通时看流用的 Watcher。
func NewWatcher() Watcher { return Watcher{Decoder: NewDecoder(&ir.Request{})} }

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
	llm.PresetCredentialInvalid, llm.PresetStripThinking, llm.PresetReturn, llm.PresetCooldown, llm.PresetDisable)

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

// optionsOf 是这次尝试的选项：Attempt.Opts 嵌了 Options 时取它，否则用标准值。
func optionsOf(a *plugin.Attempt) *Options {
	if x, ok := a.Opts.(interface{ ResponsesOptions() *Options }); ok {
		return x.ResponsesOptions()
	}
	d := DefaultOptions()
	return &d
}

// Upstream 是 responses 格式的上游转换器，实现 plugin.Upstream[ir.Request, ir.Event]。零值可用。
type Upstream struct{}

var _ plugin.Upstream[ir.Request, ir.Event] = Upstream{}

// Format 返回 responses。
func (Upstream) Format() string { return string(llm.FormatResponses) }

// Mode 见 plugin.Upstream：Responses 入口两头直通（它也收非流式请求）；别的入口转换。
func (Upstream) Mode(_, entryFormat string, _ bool) plugin.Mode {
	if entryFormat == string(llm.FormatResponses) {
		return plugin.Mode{RawRequest: true, RawReply: true}
	}
	return plugin.Mode{}
}

// Build 见 plugin.Upstream。请求头：pass_headers 挑的客户端头 → headers 选项 → 固定头。
func (Upstream) Build(in plugin.Input[ir.Request], a *plugin.Attempt) (*plugin.OutRequest, plugin.UpstreamReader[ir.Event], error) {
	if a.Op != "" {
		return nil, nil, fmt.Errorf("responses 格式的上游不认识操作 %q", a.Op)
	}
	o := optionsOf(a)
	h := o.Apply(o.Pass(o.Profile(nil), in.Raw.Header))
	h = append(h,
		plugin.Field{Name: "Authorization", Slot: plugin.SlotRequired},
		plugin.Field{Name: "Content-Type", Value: "application/json"},
		plugin.Field{Name: "Accept", Value: "text/event-stream"}) // 转换时生成的请求都是流式
	out := &plugin.OutRequest{Transport: plugin.TransportHTTP, Method: "POST", Path: o.ResponsesPath, Header: h, TLS: o.TLS}
	sig := signal(&o.Common, a.Now)
	if in.Mid == nil {
		out.Body, out.UpstreamStream = o.MapBodyModel(in.Raw.Body), a.ClientStream // 直通也按 model_map 换模型名（11-26 起）
		return out, &rawReader{watch: NewWatcher(), sig: sig}, nil
	}
	r := in.Mid.Clone()
	r.SessionID, r.UpstreamSession, r.Account = a.StickyKey, session.Upstream(session.Key(a.Caller, a.ClientFormat, a.StickyKey), a.Node), a.Node
	r.Model = o.MapModel(r.Model)
	ir.ApplySystem(r, &o.Common)
	if slices.Contains(a.Marks, llm.MarkStripThinking) {
		ir.StripThinking(r)
	}
	body, _, err := Codec{}.encodeRequest(r)
	if err != nil {
		return nil, nil, err
	}
	out.Body, out.UpstreamStream = body, true
	return out, &reader{dec: NewDecoder(r), id: a.RequestID, created: a.Start.Unix(), sig: sig}, nil
}

// signal 按错误表算信号：错误码先查 error.code，再查 error.type；查不到时回错（Return）。
// 冷却到哪个时刻读错误体的 resets_at、resets_in_seconds，叫等多久读 Retry-After。
func signal(c *llm.Common, now time.Time) func(status int, h plugin.Header, body []byte) plugin.Signal {
	return func(status int, h plugin.Header, body []byte) plugin.Signal {
		e := ErrorFields(body)
		f := errtab.Facts{Now: now, Wait: -1}
		if d, ok := llm.RetryAfter(h.Get("Retry-After"), now); ok {
			f.Wait = d
		}
		if t, ok := ParseInstant(e.ResetsAt); ok {
			f.ResetAt = t
		} else if sec, ok := ParseNumber(e.ResetsIn); ok && sec > 0 {
			f.ResetAt = now.Add(time.Duration(min(sec, plugin.MaxEject.Seconds()) * float64(time.Second)))
		}
		if s, ok := c.Signal(c.Lookup(status, e.Code, e.Type), f); ok {
			return s
		}
		return plugin.Signal{Then: plugin.Return}
	}
}

// rawReader 是回复直通时的读者：帧原样写给客户端，这里只看开没开内容块、结束没有、失败没有。
type rawReader struct {
	watch Watcher
	hdr   plugin.Header
	sig   func(status int, h plugin.Header, body []byte) plugin.Signal
}

// ReadHead 见 plugin.UpstreamReader：回复是 SSE 就按 SSE 切，否则整个报文体算一个事件。
func (r *rawReader) ReadHead(_ int, h plugin.Header) plugin.Head {
	r.hdr = h
	if strings.HasPrefix(h.Get("Content-Type"), "text/event-stream") {
		return plugin.Head{Framer: sse.Framer}
	}
	return plugin.Head{Framer: plugin.WholeBody}
}

// Feed 见 plugin.UpstreamReader。
func (r *rawReader) Feed(ev plugin.RawEvent, out *plugin.Step[ir.Event]) {
	out.Raw = append(out.Raw, ev)
	evs, err := r.watch.Feed(sse.Of(ev))
	if err != nil {
		return
	}
	r.emit(evs, out)
}

func (r *rawReader) emit(evs []ir.Event, out *plugin.Step[ir.Event]) {
	out.Events = append(out.Events, evs...)
	out.Flush = ir.HasContent(evs)
	out.Meter = ir.UsageMeters(out.Meter, evs)
	if fl := r.watch.Failure(); fl != nil {
		out.Failure = &plugin.Failure{Status: fl.Status, Header: plugin.Header{{Name: "Content-Type", Value: "application/json"}}, Body: fl.Body}
		out.Signal = r.sig(fl.Status, r.hdr, fl.Body)
	}
}

// Finish 见 plugin.UpstreamReader。
func (r *rawReader) Finish(out *plugin.Step[ir.Event]) bool {
	evs, complete := r.watch.Finish()
	r.emit(evs, out)
	return complete
}

// Classify 见 plugin.UpstreamReader：上游的错误回复照原状态、原文回。
func (r *rawReader) Classify(e *plugin.ErrReply) plugin.Verdict {
	return plugin.Verdict{Signal: r.sig(e.Status, e.Header, e.Body), Failure: plugin.Failure{Status: e.Status, Header: e.Header, Body: e.Body}}
}

// reader 是转换时的读者：回复一律按 SSE 切，坏的事件跳过。
type reader struct {
	dec     *Decoder
	id      string // 上游没给回复编号时用请求编号
	created int64  // 上游没给创建时刻时用收到请求的时刻
	hdr     plugin.Header
	sig     func(status int, h plugin.Header, body []byte) plugin.Signal
}

// ReadHead 见 plugin.UpstreamReader。
func (r *reader) ReadHead(_ int, h plugin.Header) plugin.Head {
	r.hdr = h
	return plugin.Head{Framer: sse.Framer}
}

// Feed 见 plugin.UpstreamReader。
func (r *reader) Feed(ev plugin.RawEvent, out *plugin.Step[ir.Event]) {
	evs, err := r.dec.Feed(sse.Of(ev))
	if err != nil {
		return
	}
	r.emit(evs, out)
}

func (r *reader) emit(evs []ir.Event, out *plugin.Step[ir.Event]) {
	for i := range evs {
		if m := evs[i].Message; evs[i].Kind == ir.EvMessageStart && m != nil {
			if m.ID == "" {
				m.ID = r.id
			}
			if m.Created == 0 {
				m.Created = r.created
			}
		}
	}
	out.Events = append(out.Events, evs...)
	out.Flush = ir.HasContent(evs)
	out.Meter = ir.UsageMeters(out.Meter, evs)
	if fl := r.dec.Failure(); fl != nil {
		info := ParseError(fl.Status, fl.Body)
		out.Failure = &plugin.Failure{Status: info.Status, Code: string(info.Type), Message: info.Message, Detail: info}
		out.Signal = r.sig(fl.Status, r.hdr, fl.Body)
	}
}

// Finish 见 plugin.UpstreamReader。
func (r *reader) Finish(out *plugin.Step[ir.Event]) bool {
	evs, complete := r.dec.Finish()
	r.emit(evs, out)
	return complete
}

// Classify 见 plugin.UpstreamReader。
func (r *reader) Classify(e *plugin.ErrReply) plugin.Verdict {
	info := ParseError(e.Status, e.Body)
	return plugin.Verdict{Signal: r.sig(e.Status, e.Header, e.Body),
		Failure: plugin.Failure{Status: info.Status, Code: string(info.Type), Message: info.Message, Detail: info}}
}

// Done 说流已经完整结束（见过 response.completed 或 response.incomplete 的结尾）。
func (d *Decoder) Done() bool { return d.done }
