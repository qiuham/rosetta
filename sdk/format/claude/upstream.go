package claude

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"rosetta/sdk/errtab"
	"rosetta/sdk/jsonv"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/llm/session"
	"rosetta/sdk/opt"
	"rosetta/sdk/plugin"
	"rosetta/sdk/sse"
)

// 上游方向：claude 格式（Anthropic Messages）的上游转换器 Upstream，和它用的几样：请求编码（EncodeRequest，upenc.go）、
// 流的解码（Decoder，upstream_decode.go）、直通时看流（Watcher，upwatch.go）、错误体的读法（ParseError、ErrorFields）。
// 插件 anthropic（conv/anthropic）的两个转换器也用这几样；Upstream 由只有 API key 的插件登记（例 conv/deepseek），
// 插件自己只写选项默认值。以前是 conv/anthropic 的 compatible-claude 和它的编解码（v5-deepseek 搬来）。
//
// Upstream：POST {地址}{messages_path}，鉴权头 X-Api-Key，默认身份只有 anthropic-version。Claude 入口来的请求、数 token 两头直通
// （请求原文只按 model_map 换模型名，回复头全转）；别的入口走中间格式。错误只查错误表（默认是空的：上游的错误一律回给客户端）。

// EncodeRequest 从中间格式生成 claude 请求体（见 encodeRequest）。maxTokens 是请求没写 max_tokens 时补的值。
func EncodeRequest(r *ir.Request, maxTokens int) ([]byte, ir.Dropped, error) {
	return encodeRequest(r, maxTokens)
}

// Decoder 把 Anthropic 流事件解成中间格式事件（见 streamDecoder）。
type Decoder = streamDecoder

// NewDecoder 建一个解码器。r 是发给上游的中间值（事件的 Model 写它的模型）。
func NewDecoder(r *ir.Request) *Decoder { return decodeStream(r) }

// Watcher 是回复直通时看流用的（见 watcher）：零值可用。
type Watcher = watcher

// Done 说见过 message_stop，或认出了整包回复。
func (w *watcher) Done() bool { return w.done }

// Failure 是见过的 error 事件或整包的错误体；没有时为 nil。
func (w *watcher) Failure() *ir.Failure { return w.fail }

// ParseError 把上游的错误回复读成中间格式的错误（见 parseError）。
func ParseError(status int, body []byte) ir.ErrorInfo { return parseError(status, body) }

// ErrorFields 取错误体 {"type":"error","error":{"type":"rate_limit_error","message":"…"}} 里的 error.type、error.message；
// 不是字符串时是空串。
func ErrorFields(body []byte) (typ, msg string) {
	n, err := jsonv.Parse(body)
	if err != nil || n.Kind() != jsonv.KindObject {
		return "", ""
	}
	e := n.Get("error")
	str := func(k string) string {
		if t := e.Get(k); t != nil && t.Kind() == jsonv.KindString {
			return t.Str()
		}
		return ""
	}
	return str("type"), str("message")
}

// Wire 是 claude 格式上游的路径和补的值：路径、没写 max_tokens 时补的值。插件 anthropic 的选项也嵌它。
type Wire struct {
	// MessagesPath 是发对话的路径（含查询串）。Anthropic 官方是 /v1/messages?beta=true（官方 SDK 的 beta 接口），
	// 别家的 Anthropic 地址是 /v1/messages。
	MessagesPath string `yaml:"messages_path" jsonschema:"title=对话路径,description=发送对话的路径,section=connection,order=20"`
	// CountPath 是数 token 的路径（含查询串）。
	CountPath string `yaml:"count_tokens_path" jsonschema:"title=计数路径,description=Token 计数的路径,section=connection,order=22"`
	// MaxTokens 是转换来的请求没有 max_tokens 时写的值（Anthropic 要求必填）。sub2api 写 8192
	// （apicompat/responses_to_anthropic_request.go 第 33 到 40 行）；我们照 Claude Code 自己默认发的 32000：编程客户端一轮常要
	// 写整个文件，8192 容易截断。
	MaxTokens int `yaml:"default_max_tokens" jsonschema:"title=默认输出上限,description=请求未写 max_tokens 时使用,minimum=1,section=body,order=12"`
}

// Check 查 Wire 的值。
func (w *Wire) Check() error {
	var errs []error
	if !strings.HasPrefix(w.MessagesPath, "/") {
		errs = append(errs, errors.New("messages_path 要以 / 开头"))
	}
	if !strings.HasPrefix(w.CountPath, "/") {
		errs = append(errs, errors.New("count_tokens_path 要以 / 开头"))
	}
	if w.MaxTokens < 1 {
		errs = append(errs, errors.New("default_max_tokens 要大于 0"))
	}
	return errors.Join(errs...)
}

// KeyWire 是 API key 号的默认身份、压缩（插件 anthropic 的 anthropic-key 也嵌它）。官方 API 的常量，不随 Claude Code 版本变。
type KeyWire struct {
	// APIVersion 是默认身份里的 anthropic-version。不跟最新的 2026-10-21 走：那一版发 temperature、top_p、top_k 任何一个
	// 都回 400（plan-features.md 3.6 注意）。
	APIVersion string `yaml:"api_version" jsonschema:"title=API 版本,description=anthropic-version 头,section=header,order=60"`
	// AcceptEncoding 是请求头里没有 Accept-Encoding 时补的值。补 gzip 照以前 Go 标准库的连接的做法（没写时它补 gzip、自己解压）：
	// 带 TLS 档案时核心自己写头块、不补头，由转换器写明；回复的 gzip 由核心解。
	AcceptEncoding string `yaml:"accept_encoding" jsonschema:"title=压缩方式,description=客户端未指定时使用,section=header,order=62"`
}

// DefaultKeyWire 是 KeyWire 的标准值。
func DefaultKeyWire() KeyWire { return KeyWire{APIVersion: "2023-06-01", AcceptEncoding: "gzip"} }

// Identity 是默认身份：anthropic-version（选项 api_version）。headers 选项能改。
func (w *KeyWire) Identity() plugin.Header {
	return plugin.Header{{Name: "Anthropic-Version", Value: w.APIVersion}}
}

// AddFixed 加上固定头 Content-Type、Accept（官方 SDK 流式也发 application/json），没写 Accept-Encoding 时补选项 accept_encoding。
func (w *KeyWire) AddFixed(h plugin.Header) plugin.Header {
	h = append(h, plugin.Field{Name: "Content-Type", Value: "application/json"}, plugin.Field{Name: "Accept", Value: "application/json"})
	if !h.Has("Accept-Encoding") && w.AcceptEncoding != "" {
		h = append(h, plugin.Field{Name: "Accept-Encoding", Value: w.AcceptEncoding})
	}
	return h
}

// Fixed 是 claude 格式上游自己写的固定头：headers、pass_headers 选项里写了就报错（登记时写进 reg.Upstream.Fixed）。
var Fixed = []string{"X-Api-Key", "Authorization", "Content-Type", "Accept"}

// Options 是 Upstream 的选项。插件的选项结构嵌它（yaml:",inline"），可以再加自己的项（例 conv/deepseek 加余额查询）；
// Upstream 经 ClaudeOptions 取它。
type Options struct {
	llm.Common `yaml:",inline"`
	opt.Base   `yaml:",inline"`
	Wire       `yaml:",inline"`
	KeyWire    `yaml:",inline"`
}

// ClaudeOptions 返回 o 自己：嵌了 Options 的插件选项结构经它交给 Upstream。
func (o *Options) ClaudeOptions() *Options { return o }

// DefaultOptions 是别家 Anthropic 地址的标准值：路径不带 ?beta=true，没写 max_tokens 时补 32000（见 Wire）。
// 插件的默认值没给（Attempt.Opts 为空）时用。
func DefaultOptions() Options {
	return Options{Wire: Wire{MessagesPath: "/v1/messages", CountPath: "/v1/messages/count_tokens", MaxTokens: 32000}, KeyWire: DefaultKeyWire()}
}

// presets 是错误表许用的信号预设。credential_invalid 也许用：api key 不刷新，凭据回“不刷新”，核心摘除这个号、换号。
var presets = llm.Presets(llm.PresetUsageLimit, llm.PresetUsageWindow, llm.PresetRetryAfter, llm.PresetRetryOther,
	llm.PresetCredentialInvalid, llm.PresetStripThinking, llm.PresetReturn, llm.PresetCooldown, llm.PresetDisable)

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
	return errors.Join(append(errs, o.Wire.Check())...)
}

// optionsOf 是这次尝试的选项：Attempt.Opts 嵌了 Options 时取它，否则用标准值。
func optionsOf(a *plugin.Attempt) *Options {
	if x, ok := a.Opts.(interface{ ClaudeOptions() *Options }); ok {
		return x.ClaudeOptions()
	}
	d := DefaultOptions()
	return &d
}

// Upstream 是 claude 格式的上游转换器，实现 plugin.Upstream[ir.Request, ir.Event]。零值可用。
type Upstream struct{}

var _ plugin.Upstream[ir.Request, ir.Event] = Upstream{}

// Format 返回 claude。
func (Upstream) Format() string { return string(llm.FormatClaude) }

// Mode 见 plugin.Upstream：数 token 直通且不重试、不换号；Claude 入口两头直通；别的入口转换。
func (Upstream) Mode(op, entry string, _ bool) plugin.Mode {
	if op == llm.OpCountTokens {
		return plugin.Mode{RawRequest: true, RawReply: true, Once: true}
	}
	if entry == string(llm.FormatClaude) {
		return plugin.Mode{RawRequest: true, RawReply: true}
	}
	return plugin.Mode{}
}

// Build 见 plugin.Upstream。请求头：默认身份 → pass_headers 挑的客户端头 → headers 选项 → 鉴权槽 → 固定头。
// 直通（对话、数 token）时请求原文只按 model_map 换模型名；转换时复制一份中间值，换模型名、删系统提示的段、
// 按重试标记删思考块，再生成请求体。
func (Upstream) Build(in plugin.Input[ir.Request], a *plugin.Attempt) (*plugin.OutRequest, plugin.UpstreamReader[ir.Event], error) {
	o := optionsOf(a)
	h := o.Pass(o.Profile(o.Identity()), in.Raw.Header)
	h = o.AddFixed(append(o.Apply(h), plugin.Field{Name: "X-Api-Key", Slot: plugin.SlotRequired}))
	out := &plugin.OutRequest{Transport: plugin.TransportHTTP, Method: "POST", Path: o.MessagesPath, Header: h, TLS: o.TLS}
	switch a.Op {
	case "":
	case llm.OpCountTokens:
		out.Path, out.Body = o.CountPath, o.MapBodyModel(in.Raw.Body)
		return out, countReader{}, nil
	default:
		return nil, nil, fmt.Errorf("claude 格式的上游不认识操作 %q", a.Op)
	}
	sig := signal(&o.Common, a)
	if in.Mid == nil {
		out.Body, out.UpstreamStream = o.MapBodyModel(in.Raw.Body), a.ClientStream
		return out, &rawReader{sig: sig}, nil
	}
	r := in.Mid.Clone()
	r.SessionID, r.UpstreamSession, r.Account = a.StickyKey, session.Upstream(session.Key(a.Caller, a.ClientFormat, a.StickyKey), a.Node), a.Node
	r.Model = o.MapModel(r.Model)
	ir.ApplySystem(r, &o.Common)
	if slices.Contains(a.Marks, llm.MarkStripThinking) {
		ir.StripThinking(r)
	}
	body, _, err := encodeRequest(r, o.MaxTokens)
	if err != nil {
		return nil, nil, err
	}
	out.Body, out.UpstreamStream = body, true
	return out, &reader{dec: decodeStream(r), id: a.RequestID, created: a.Start.Unix(), sig: sig}, nil
}

// signaler 按上游的错误算信号：状态码、回复头、错误体。
type signaler func(status int, h plugin.Header, body []byte) plugin.Signal

// signal 按错误表算信号：错误码是错误体里的 error.type；错误信息（error.message）含 disable_messages 的片段时是 disable
// （号被停用）；查不到时回错（Return）。叫等多久读 Retry-After。
func signal(c *llm.Common, a *plugin.Attempt) signaler {
	now, marks := a.Now, a.Marks
	return func(status int, h plugin.Header, body []byte) plugin.Signal {
		typ, msg := ErrorFields(body)
		f := errtab.Facts{Now: now, Wait: Wait(h.Get("Retry-After"), now), Marks: marks}
		r := c.Lookup(status, typ)
		if m, ok := c.Disabled(msg); ok {
			r = errtab.Row{Signal: llm.PresetDisable, Code: m}
		}
		if s, ok := c.Signal(r, f); ok {
			return s
		}
		return plugin.Signal{Then: plugin.Return}
	}
}

// Wait 是 Retry-After 写成错误表事实的等待时长：没写或写错时 -1。
func Wait(v string, now time.Time) time.Duration {
	if d, ok := llm.RetryAfter(v, now); ok {
		return d
	}
	return -1
}

// framerOf 按回复头选分帧：SSE 按 SSE 切，否则整个报文体算一个事件（非流式的整包回复）。
func framerOf(h plugin.Header) plugin.Framer {
	if strings.HasPrefix(h.Get("Content-Type"), "text/event-stream") {
		return sse.Framer
	}
	return plugin.WholeBody
}

// rawReader 是回复直通时的读者：事件原样写给客户端，这里只看开没开内容块、结束没有、失败没有。回复头全转。
type rawReader struct {
	watch watcher
	hdr   plugin.Header
	sig   signaler
}

// ReadHead 见 plugin.UpstreamReader。
func (r *rawReader) ReadHead(_ int, h plugin.Header) plugin.Head {
	r.hdr = h
	return plugin.Head{Framer: framerOf(h)}
}

// Feed 见 plugin.UpstreamReader。
func (r *rawReader) Feed(ev plugin.RawEvent, out *plugin.Step[ir.Event]) {
	out.Raw = append(out.Raw, ev)
	evs := r.watch.Feed(sse.Of(ev))
	out.Events = append(out.Events, evs...)
	out.Flush = ir.HasContent(evs)
	out.Meter = ir.UsageMeters(out.Meter, evs)
	if fl := r.watch.fail; fl != nil {
		// 上游的错误事件原样当错误体：还没写内容时按推断的状态码回给客户端；写过内容时它已经在流里原样写出了。
		out.Failure = &plugin.Failure{Status: fl.Status, Header: plugin.Header{{Name: "Content-Type", Value: "application/json"}}, Body: fl.Body}
		out.Signal = r.sig(fl.Status, r.hdr, fl.Body)
	}
}

// Finish 见 plugin.UpstreamReader。
func (r *rawReader) Finish(*plugin.Step[ir.Event]) bool { return r.watch.done }

// Classify 见 plugin.UpstreamReader：上游的错误回复照原状态、原文回。
func (r *rawReader) Classify(e *plugin.ErrReply) plugin.Verdict {
	return plugin.Verdict{Signal: r.sig(e.Status, e.Header, e.Body), Failure: plugin.Failure{Status: e.Status, Header: e.Header, Body: e.Body}}
}

// countReader 是数 token（操作 count_tokens）的读者：上游的回复整个原样回。不重试、不换节点、不查错误表。
type countReader struct{}

// ReadHead 见 plugin.UpstreamReader：整个报文体算一个事件。
func (countReader) ReadHead(int, plugin.Header) plugin.Head {
	return plugin.Head{Framer: plugin.WholeBody}
}

// Feed 见 plugin.UpstreamReader：报文体就是回复，马上可写出。
func (countReader) Feed(ev plugin.RawEvent, out *plugin.Step[ir.Event]) {
	out.Raw, out.Flush = append(out.Raw, ev), true
}

// Finish 见 plugin.UpstreamReader。
func (countReader) Finish(*plugin.Step[ir.Event]) bool { return true }

// Classify 见 plugin.UpstreamReader：照原状态、原文回，不重试。
func (countReader) Classify(e *plugin.ErrReply) plugin.Verdict {
	return plugin.Verdict{Signal: plugin.Signal{Then: plugin.Return}, Failure: plugin.Failure{Status: e.Status, Header: e.Header, Body: e.Body}}
}

// reader 是转换时的读者：回复一律按 SSE 切（请求总是 stream: true）。坏的事件跳过。
type reader struct {
	dec     *streamDecoder
	id      string // 上游没给回复编号时用请求编号
	created int64  // 上游没给创建时刻时用收到请求的时刻
	hdr     plugin.Header
	sig     signaler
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
