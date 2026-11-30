package chat

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"rosetta/sdk/errtab"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/opt"
	"rosetta/sdk/plugin"
	"rosetta/sdk/sse"
)

// 上游方向：chat 格式的上游转换器 Upstream，和它用的几样（chat 报文的编码、回复的解码、错误体的读法）。
// 入口方向（Entry）和上游方向共用编解码，只在本包定义一次。插件（例 conv/deepseek）登记它，自己只写选项默认值。
//
// POST {地址}{chat_path}，鉴权头 Authorization: Bearer，没有默认身份。不改请求原文、不读用量窗口头，错误只查错误表
// （默认是空的：上游的错误一律回给客户端）。chat 入口来的请求两头直通，只按 model_map 换模型名；别的入口走中间格式，
// 请求一律流式，带 stream_options.include_usage。以前是 conv/chat 的 compatible-chat（v5-deepseek 搬来）。

// Decoder 把 chat 的流或整个回复解成中间格式事件（见 decoder）。
type Decoder = decoder

// NewDecoder 建一个解码器。r 是发给上游的中间值：工具名按它的 ToolNames 换回客户端原名。
func NewDecoder(r *ir.Request) *Decoder { return newDecoder(r) }

// Failure 是流里来的失败（{"error":{…}}）；没有时为 nil。
func (d *decoder) Failure() *ir.Failure { return d.failure }

// EncodeRequest 把中间值编成 chat 的请求体。maxName 是工具名的最大长度（选项 max_tool_name），超长的缩短。
func (c Codec) EncodeRequest(r *ir.Request, maxName int) ([]byte, ir.Dropped, error) {
	return c.encodeRequest(r, maxName)
}

// ErrorCodes 读错误体里的 error.code 和 error.type（没有时是空串），错误表按它们查。
func ErrorCodes(body []byte) (code, typ string) {
	e, _ := errorFields(body)
	return e.code, e.typ
}

// ParseError 把上游的错误回复读成中间格式的错误。
func ParseError(status int, body []byte) ir.ErrorInfo { return parseError(status, body) }

// Options 是 Upstream 的选项。插件的选项结构嵌它（yaml:",inline"），可以再加自己的项（例 conv/deepseek 加余额查询）；
// Upstream 经 ChatOptions 取它。
type Options struct {
	llm.Common `yaml:",inline"`
	opt.Base   `yaml:",inline"`
	// ChatPath 是对话的路径，接在号的地址后面（OpenAI Chat Completions 是 /chat/completions）。
	ChatPath string `yaml:"chat_path" jsonschema:"title=Chat 路径,description=接在地址后面,section=connection,order=20"`
	// MaxToolName 是工具名的最大长度，超长的缩短（OpenAI 的函数名限 64 个字符）。
	MaxToolName int `yaml:"max_tool_name" jsonschema:"title=工具名上限,description=超长的工具名会缩短,minimum=8,section=body,order=50"`
}

// ChatOptions 返回 o 自己：嵌了 Options 的插件选项结构经它交给 Upstream。
func (o *Options) ChatOptions() *Options { return o }

// DefaultOptions 是 OpenAI Chat Completions 的标准值：插件的默认值没给（Attempt.Opts 为空）时用。
func DefaultOptions() Options { return Options{ChatPath: "/chat/completions", MaxToolName: 64} }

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
	if !strings.HasPrefix(o.ChatPath, "/") {
		errs = append(errs, fmt.Errorf("chat_path 要以 / 开头：%q", o.ChatPath))
	}
	return errors.Join(errs...)
}

// optionsOf 是这次尝试的选项：Attempt.Opts 嵌了 Options 时取它，否则用标准值。
func optionsOf(a *plugin.Attempt) *Options {
	if x, ok := a.Opts.(interface{ ChatOptions() *Options }); ok {
		return x.ChatOptions()
	}
	d := DefaultOptions()
	return &d
}

// Upstream 是 chat 格式的上游转换器，实现 plugin.Upstream[ir.Request, ir.Event]。零值可用。
type Upstream struct{}

var _ plugin.Upstream[ir.Request, ir.Event] = Upstream{}

// Format 返回 chat。
func (Upstream) Format() string { return string(llm.FormatChat) }

// Mode 见 plugin.Upstream：chat 入口两头直通（流式、非流式都直通）；别的入口转换。
func (Upstream) Mode(_, entryFormat string, _ bool) plugin.Mode {
	if entryFormat == string(llm.FormatChat) {
		return plugin.Mode{RawRequest: true, RawReply: true}
	}
	return plugin.Mode{}
}

// Build 见 plugin.Upstream。请求头：pass_headers 挑的客户端头 → headers 选项 → 固定头。
func (Upstream) Build(in plugin.Input[ir.Request], a *plugin.Attempt) (*plugin.OutRequest, plugin.UpstreamReader[ir.Event], error) {
	if a.Op != "" {
		return nil, nil, fmt.Errorf("chat 格式的上游不认识操作 %q", a.Op)
	}
	o := optionsOf(a)
	h := o.Apply(o.Pass(o.Profile(nil), in.Raw.Header))
	h = append(h,
		plugin.Field{Name: "Authorization", Slot: plugin.SlotRequired},
		plugin.Field{Name: "Content-Type", Value: "application/json"},
		plugin.Field{Name: "Accept", Value: "text/event-stream"})
	out := &plugin.OutRequest{Transport: plugin.TransportHTTP, Method: "POST", Path: o.ChatPath, Header: h, TLS: o.TLS}
	sig := signal(&o.Common, a.Now)
	if in.Mid == nil {
		out.Body, out.UpstreamStream = o.MapBodyModel(in.Raw.Body), a.ClientStream
		return out, &rawReader{dec: newDecoder(&ir.Request{}), sig: sig}, nil
	}
	r := in.Mid.Clone()
	r.Model = o.MapModel(r.Model)
	ir.ApplySystem(r, &o.Common)
	if slices.Contains(a.Marks, llm.MarkStripThinking) {
		ir.StripThinking(r)
	}
	body, _, err := Codec{}.encodeRequest(r, o.MaxToolName)
	if err != nil {
		return nil, nil, err
	}
	out.Body, out.UpstreamStream = body, true
	return out, &reader{dec: newDecoder(r), id: a.RequestID, created: a.Start.Unix(), sig: sig}, nil
}

// signal 按错误表算信号：错误码先查 error.code，再查 error.type；查不到时回错（Return）。
func signal(c *llm.Common, now time.Time) func(status int, h plugin.Header, body []byte) plugin.Signal {
	return func(status int, h plugin.Header, body []byte) plugin.Signal {
		code, typ := ErrorCodes(body)
		f := errtab.Facts{Now: now, Wait: -1}
		if d, ok := llm.RetryAfter(h.Get("Retry-After"), now); ok {
			f.Wait = d
		}
		if s, ok := c.Signal(c.Lookup(status, code, typ), f); ok {
			return s
		}
		return plugin.Signal{Then: plugin.Return}
	}
}

// framerOf 按回复头选分帧：SSE 按 SSE 切，否则整个报文体算一个事件（非流式的 chat.completion，或上游不理 stream）。
func framerOf(h plugin.Header) plugin.Head {
	if strings.HasPrefix(strings.ToLower(h.Get("Content-Type")), "text/event-stream") {
		return plugin.Head{Framer: sse.Framer}
	}
	return plugin.Head{Framer: plugin.WholeBody}
}

// rawReader 是回复直通时的读者：帧原样写给客户端，这里只看开没开内容块、结束没有、失败没有。
type rawReader struct {
	dec *decoder
	hdr plugin.Header
	sig func(status int, h plugin.Header, body []byte) plugin.Signal
}

// ReadHead 见 plugin.UpstreamReader。
func (r *rawReader) ReadHead(_ int, h plugin.Header) plugin.Head {
	r.hdr = h
	return framerOf(h)
}

// Feed 见 plugin.UpstreamReader。
func (r *rawReader) Feed(ev plugin.RawEvent, out *plugin.Step[ir.Event]) {
	out.Raw = append(out.Raw, ev)
	r.emit(r.dec.Feed(sse.Of(ev)), out)
}

func (r *rawReader) emit(evs []ir.Event, out *plugin.Step[ir.Event]) {
	out.Events = append(out.Events, evs...)
	out.Flush = ir.HasContent(evs)
	out.Meter = ir.UsageMeters(out.Meter, evs)
	if fl := r.dec.Failure(); fl != nil {
		out.Failure = &plugin.Failure{Status: fl.Status, Header: plugin.Header{{Name: "Content-Type", Value: "application/json"}}, Body: fl.Body}
		out.Signal = r.sig(fl.Status, r.hdr, fl.Body)
	}
}

// Finish 见 plugin.UpstreamReader。
func (r *rawReader) Finish(out *plugin.Step[ir.Event]) bool {
	evs, complete := r.dec.Finish()
	r.emit(evs, out)
	return complete
}

// Classify 见 plugin.UpstreamReader：上游的错误回复照原状态、原文回。
func (r *rawReader) Classify(e *plugin.ErrReply) plugin.Verdict {
	return plugin.Verdict{Signal: r.sig(e.Status, e.Header, e.Body), Failure: plugin.Failure{Status: e.Status, Header: e.Header, Body: e.Body}}
}

// reader 是转换时的读者。
type reader struct {
	dec     *decoder
	id      string // 上游没给回复编号时用请求编号
	created int64  // 上游没给创建时刻时用收到请求的时刻
	hdr     plugin.Header
	sig     func(status int, h plugin.Header, body []byte) plugin.Signal
}

// ReadHead 见 plugin.UpstreamReader。
func (r *reader) ReadHead(_ int, h plugin.Header) plugin.Head {
	r.hdr = h
	return framerOf(h)
}

// Feed 见 plugin.UpstreamReader。
func (r *reader) Feed(ev plugin.RawEvent, out *plugin.Step[ir.Event]) {
	r.emit(r.dec.Feed(sse.Of(ev)), out)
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
		info := parseError(fl.Status, fl.Body)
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
	info := parseError(e.Status, e.Body)
	return plugin.Verdict{Signal: r.sig(e.Status, e.Header, e.Body),
		Failure: plugin.Failure{Status: info.Status, Code: string(info.Type), Message: info.Message, Detail: info}}
}
