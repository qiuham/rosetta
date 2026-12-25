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

// EncodeOptions 是 Claude 请求编码选项。
type EncodeOptions struct {
	// MaxTokens 是请求没写 max_tokens 时补的值。
	MaxTokens int
}

// PassOptions 是同格式报文直通/轻改选项；不配置时 PassRequest 恒等返回原字节。
type PassOptions struct {
	ModelMap      map[string]string
	SystemPrompt  llm.SystemPrompt
	StripThinking bool
}

// EncodeRequest 从中间格式生成 claude 请求体。
func (Codec) EncodeRequest(r *ir.Request, opts EncodeOptions) ([]byte, ir.Dropped, error) {
	return encodeRequest(r, opts.MaxTokens)
}

// PassRequest 把一条 Claude 请求原文按同格式直通处理：model_map、system_prompt、strip_thinking；无配置时零解析返回原字节。
func (Codec) PassRequest(raw []byte, opts PassOptions) ([]byte, ir.Dropped, error) {
	body := raw
	if len(opts.ModelMap) > 0 {
		body = (&llm.Common{ModelMap: opts.ModelMap}).MapBodyModel(body)
	}
	sp := opts.SystemPrompt
	if sp.Replace == "" && len(sp.Remove) == 0 && len(sp.Prepend) == 0 && !opts.StripThinking {
		return body, nil, nil
	}
	n, err := jsonv.Parse(body)
	if err != nil || n.Kind() != jsonv.KindObject {
		return body, nil, nil
	}
	changed := string(body) != string(raw)
	if sp.Replace != "" || len(sp.Remove) > 0 || len(sp.Prepend) > 0 {
		n, changed = applySystemRaw(n, sp, changed)
	}
	if opts.StripThinking {
		var did bool
		if n, did = stripThinkingRaw(n); did {
			changed = true
		}
	}
	if !changed {
		return body, nil, nil
	}
	return n.Encode(nil), nil, nil
}

// applySystemRaw 在 Claude 请求原文上应用 system_prompt（保持未改块的原样，只改 system）。
func applySystemRaw(n *jsonv.Node, sp llm.SystemPrompt, changed bool) (*jsonv.Node, bool) {
	sys := n.Get("system")
	var blocks []*jsonv.Node
	var wasString bool
	if sys != nil && sys.Kind() == jsonv.KindString {
		wasString = true
		if sys.Str() != "" {
			blocks = append(blocks, jsonv.NewObject([]string{"type", "text"}, []*jsonv.Node{jsonv.NewString("text"), jsonv.NewString(sys.Str())}))
		}
	} else if sys != nil && sys.Kind() == jsonv.KindArray {
		for i := range sys.Len() {
			blocks = append(blocks, sys.Index(i))
		}
	}
	sysChanged := false
	if sp.Replace != "" {
		blocks = []*jsonv.Node{textBlock(sp.Replace)}
		sysChanged = true
	} else if len(sp.Remove) > 0 {
		kept := make([]*jsonv.Node, 0, len(blocks))
		for _, b := range blocks {
			if b.Kind() == jsonv.KindObject {
				typ, text := strField(b, "type"), strField(b, "text")
				if (typ == "" || typ == "text") && text != "" {
					out, ok := ir.FilterSystemText(text, sp.Remove)
					if !ok {
						sysChanged = true
						continue
					}
					if out != text {
						b = b.SetKey("text", jsonv.NewString(out))
						sysChanged = true
					}
				}
			}
			kept = append(kept, b)
		}
		blocks = kept
	}
	if len(sp.Prepend) > 0 {
		head := make([]*jsonv.Node, 0, len(sp.Prepend)+len(blocks))
		for _, t := range sp.Prepend {
			head = append(head, textBlock(t))
		}
		blocks = append(head, blocks...)
		sysChanged = true
	}
	if !sysChanged {
		return n, changed
	}
	if wasString && len(blocks) == 1 && strField(blocks[0], "type") == "text" && blocks[0].Len() == 2 {
		return n.SetKey("system", jsonv.NewString(strField(blocks[0], "text"))), true
	}
	return n.SetKey("system", jsonv.NewArray(blocks)), true
}

func textBlock(text string) *jsonv.Node {
	return jsonv.NewObject([]string{"type", "text"}, []*jsonv.Node{jsonv.NewString("text"), jsonv.NewString(text)})
}

func strField(n *jsonv.Node, k string) string {
	if v := n.Get(k); v != nil && v.Kind() == jsonv.KindString {
		return v.Str()
	}
	return ""
}

// stripThinkingRaw 删掉消息内容里的 thinking/redacted_thinking 块；返回是否改动。
func stripThinkingRaw(n *jsonv.Node) (*jsonv.Node, bool) {
	msgs := n.Get("messages")
	if msgs == nil || msgs.Kind() != jsonv.KindArray {
		return n, false
	}
	changed := false
	for i := range msgs.Len() {
		m := msgs.Index(i)
		if m.Kind() != jsonv.KindObject {
			continue
		}
		c := m.Get("content")
		if c == nil || c.Kind() != jsonv.KindArray {
			continue
		}
		kept := make([]*jsonv.Node, 0, c.Len())
		for j := range c.Len() {
			b := c.Index(j)
			t := ""
			if b.Kind() == jsonv.KindObject {
				t = strField(b, "type")
			}
			if t == "thinking" || t == "redacted_thinking" {
				changed = true
				continue
			}
			kept = append(kept, b)
		}
		if len(kept) != c.Len() {
			_ = kept
			msgs = msgs.SetIndex(i, m.SetKey("content", jsonv.NewArray(kept)))
		}
	}
	if changed {
		n = n.SetKey("messages", msgs)
	}
	return n, changed
}

// Decoder 把 Anthropic 流事件解成中间格式事件（见 streamDecoder）。
type Decoder = streamDecoder

// DecodeStream 建一个协议解码器。r 是发给上游的中间值（事件的 Model 写它的模型）。
func (Codec) DecodeStream(r *ir.Request) *Decoder { return decodeStream(r) }

// EncodeStream 按客户端回复参数建客户端写者。
func (Codec) EncodeStream(ins plugin.Inspect) plugin.ClientWriter[ir.Event] {
	w := &writer{}
	w.enc = Codec{}.encodeStream(&w.s, ins.ClientStream)
	return w
}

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

// Upstream 是 claude 格式的上游转换器，实现 plugin.Upstream[ir.Request, ir.Event]。零值可用。
// 它也是 Steps 的标准做法：插件嵌它、改写其中几步，再在自己的 Build 里调 BuildWith（docs/sdk.md 2.1“继承再改写”）。例：
//
//	type Key struct{ claude.Upstream }
//	func (k Key) Build(in plugin.Input[ir.Request], a *plugin.Attempt) (*plugin.OutRequest, plugin.UpstreamReader[ir.Event], error) {
//		return claude.BuildWith(k, in, a)
//	}
//	func (Key) Signal(o *claude.Options, a *plugin.Attempt) claude.Signaler { … } // 只改报错的判法
type Upstream struct{}

var _ plugin.Upstream[ir.Request, ir.Event] = Upstream{}

// Steps 是 BuildWith 分开的几步。Go 的嵌入没有虚函数：嵌了 Upstream 的插件改写某一步以后，要把自己交给 BuildWith，
// 改写的那一步才会被调到。
type Steps interface {
	// Options 是这次尝试的选项。标准做法：Attempt.Opts 嵌了 Options 时取它（ClaudeOptions），否则用 DefaultOptions。
	Options(a *plugin.Attempt) *Options
	// Headers 是请求头。标准做法：默认身份 → pass_headers 挑的客户端头 → headers 选项 → 鉴权槽 X-Api-Key → 固定头。
	Headers(o *Options, in plugin.Input[ir.Request], a *plugin.Attempt) plugin.Header
	// Signal 是这次尝试的报错判法。标准做法见 Signal（包级函数）。
	Signal(o *Options, a *plugin.Attempt) Signaler
	// Head 修饰读者交给核心的回复头说明（plugin.Head），例：加用量（Meter）、回复直通时只转哪些回复头（Keep）。
	// 标准做法原样返回。h 是上游的回复头。
	Head(o *Options, a *plugin.Attempt, h plugin.Header, head plugin.Head) plugin.Head
}

var _ Steps = Upstream{}

// Format 返回 claude。
func (Upstream) Format() string { return string(llm.FormatClaude) }

// Once 见 plugin.Once：数 token 只试一次、不重试、不换号、不摘除。
func (Upstream) Once(op, _ string) bool { return op == llm.OpCountTokens }

// Options 见 Steps：Attempt.Opts 嵌了 Options 时取它，否则用标准值。
func (Upstream) Options(a *plugin.Attempt) *Options {
	if x, ok := a.Opts.(interface{ ClaudeOptions() *Options }); ok {
		return x.ClaudeOptions()
	}
	d := DefaultOptions()
	return &d
}

// Headers 见 Steps。
func (Upstream) Headers(o *Options, in plugin.Input[ir.Request], _ *plugin.Attempt) plugin.Header {
	h := o.Pass(o.Profile(o.Identity()), clientHeader(in))
	return o.AddFixed(append(o.Apply(h), plugin.Field{Name: "X-Api-Key", Slot: plugin.SlotRequired}))
}

// Signal 见 Steps：包级的 Signal。
func (Upstream) Signal(o *Options, a *plugin.Attempt) Signaler { return Signal(&o.Common, a) }

// Head 见 Steps：原样返回。
func (Upstream) Head(_ *Options, _ *plugin.Attempt, _ plugin.Header, head plugin.Head) plugin.Head {
	return head
}

// Build 见 plugin.Upstream：BuildWith(Upstream{}, …)。
func (u Upstream) Build(in plugin.Input[ir.Request], a *plugin.Attempt) (*plugin.OutRequest, plugin.UpstreamReader[ir.Event], error) {
	return BuildWith(u, in, a)
}

// clientHeader 是客户端请求的头；没有客户端请求（业务包自己发的）时是空的。
func clientHeader(in plugin.Input[ir.Request]) plugin.Header {
	if in.Raw == nil {
		return nil
	}
	return in.Raw.Header
}

// BuildWith 按 s 的几步生成上游请求和读者：选项、请求头（Steps）。直通（对话、数 token）时请求原文只按 model_map 换模型名；
// 转换时 Prepare（复制一份中间值，换模型名、删系统提示的段、按重试标记删思考块），再生成请求体。读者的报错判法、回复头说明照 s。
func BuildWith(s Steps, in plugin.Input[ir.Request], a *plugin.Attempt) (*plugin.OutRequest, plugin.UpstreamReader[ir.Event], error) {
	o := s.Options(a)
	out := &plugin.OutRequest{Transport: plugin.TransportHTTP, Method: "POST", Path: o.MessagesPath, Header: s.Headers(o, in, a), TLS: o.TLS}
	head := func(h plugin.Header, x plugin.Head) plugin.Head { return s.Head(o, a, h, x) }
	switch a.Op {
	case "":
	case llm.OpCountTokens:
		if in.Raw == nil {
			return nil, nil, fmt.Errorf("claude 格式的数 token 缺少原文")
		}
		body, _, err := Codec{}.PassRequest(in.Raw.Body, PassOptions{ModelMap: o.ModelMap, SystemPrompt: o.SystemPrompt,
			StripThinking: slices.Contains(a.Marks, llm.MarkStripThinking)})
		if err != nil {
			return nil, nil, err
		}
		out.Path, out.Body = o.CountPath, body
		return out, &CountReader{HeadHook: head}, nil
	default:
		return nil, nil, fmt.Errorf("claude 格式的上游不认识操作 %q", a.Op)
	}
	sig := s.Signal(o, a)
	if rawRequest(in, a) {
		body, _, err := Codec{}.PassRequest(in.Raw.Body, PassOptions{ModelMap: o.ModelMap, SystemPrompt: o.SystemPrompt,
			StripThinking: slices.Contains(a.Marks, llm.MarkStripThinking)})
		if err != nil {
			return nil, nil, err
		}
		out.Body, out.UpstreamStream = body, a.ClientStream
		return out, &RawReader{Sig: sig, HeadHook: head}, nil
	}
	mid, err := in.Request()
	if err != nil {
		return nil, nil, err
	}
	r := ir.Prepare(mid, &o.Common, a)
	body, _, err := Codec{}.EncodeRequest(r, EncodeOptions{MaxTokens: o.MaxTokens})
	if err != nil {
		return nil, nil, err
	}
	out.Body, out.UpstreamStream = body, true
	return out, &Reader{Dec: Codec{}.DecodeStream(r), ID: a.RequestID, Created: a.Start.Unix(), Sig: sig, HeadHook: head}, nil
}

// rawRequest 报告这次请求按原文直通：正常 Claude 客户端请求（业务旁路没有原文体）。
func rawRequest(in plugin.Input[ir.Request], a *plugin.Attempt) bool {
	return in.Raw != nil && len(in.Raw.Body) > 0 && a.ClientFormat == string(llm.FormatClaude)
}

// Signaler 按上游的错误算信号：状态码、回复头、错误体。
type Signaler func(status int, h plugin.Header, body []byte) plugin.Signal

// Signal 是标准的报错判法：按错误表算信号，错误码是错误体里的 error.type；错误信息（error.message）含 disable_messages 的片段时
// 是 disable（号被停用）；查不到时回错（Return）。叫等多久读 Retry-After。
// 插件要多看几样（例 anthropic 先看额度窗口的回复头）时改写 Steps.Signal，用 SignalWith 给出多的错误码和事实。
func Signal(c *llm.Common, a *plugin.Attempt) Signaler {
	return SignalWith(c, a, nil)
}

// SignalWith 同 Signal，facts 不为 nil 时先按回复头补事实（例：额度窗口的重置时刻 ResetAt）、给出排在 error.type 前面查表的错误码。
func SignalWith(c *llm.Common, a *plugin.Attempt, facts func(h plugin.Header, f *errtab.Facts) []string) Signaler {
	now, marks := a.Now, a.Marks
	return func(status int, h plugin.Header, body []byte) plugin.Signal {
		typ, msg := ErrorFields(body)
		f := errtab.Facts{Now: now, Wait: Wait(h.Get("Retry-After"), now), Marks: marks}
		var codes []string
		if facts != nil {
			codes = facts(h, &f)
		}
		r := c.Lookup(status, append(codes, typ)...)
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

// headHook 是读者交给核心的回复头说明的修饰（Steps.Head）；nil 时原样。
func headHook(f func(plugin.Header, plugin.Head) plugin.Head, h plugin.Header, head plugin.Head) plugin.Head {
	if f == nil {
		return head
	}
	return f(h, head)
}

// RawReader 是回复直通时的读者：事件原样写给客户端，这里只看开没开内容块、结束没有、失败没有。回复头全转（HeadHook 能改）。
// 插件要多看几样（例：会话跟踪）时嵌它、改写方法，在改写的方法里先调它的。
type RawReader struct {
	Watch    Watcher
	Hdr      plugin.Header // ReadHead 收到的回复头
	Sig      Signaler
	HeadHook func(h plugin.Header, head plugin.Head) plugin.Head // Steps.Head；nil 时原样
}

// ReadHead 见 plugin.UpstreamReader。
func (r *RawReader) ReadHead(_ int, h plugin.Header) plugin.Head {
	r.Hdr = h
	return headHook(r.HeadHook, h, plugin.Head{Framer: framerOf(h), Raw: true})
}

// Feed 见 plugin.UpstreamReader。
func (r *RawReader) Feed(ev plugin.RawEvent, out *plugin.Step[ir.Event]) {
	out.Raw = append(out.Raw, ev)
	evs := r.Watch.Feed(sse.Of(ev))
	out.Flush = ir.HasContent(evs)
	out.Meter = ir.UsageMeters(out.Meter, evs)
	if fl := r.Watch.fail; fl != nil {
		// 上游的错误事件原样当错误体：还没写内容时按推断的状态码回给客户端；写过内容时它已经在流里原样写出了。
		out.Failure = &plugin.Failure{Status: fl.Status, Header: plugin.Header{{Name: "Content-Type", Value: "application/json"}}, Body: fl.Body}
		out.Signal = r.Sig(fl.Status, r.Hdr, fl.Body)
	}
}

// Finish 见 plugin.UpstreamReader。
func (r *RawReader) Finish(*plugin.Step[ir.Event]) bool { return r.Watch.done }

// Classify 见 plugin.UpstreamReader：上游的错误回复照原状态、原文回。
func (r *RawReader) Classify(e *plugin.ErrReply) plugin.Verdict {
	return plugin.Verdict{Signal: r.Sig(e.Status, e.Header, e.Body), Failure: plugin.RawFailure(e)}
}

// CountReader 是数 token（操作 count_tokens）的读者：上游的回复整个原样回。不重试、不换节点、不查错误表。
type CountReader struct {
	HeadHook func(h plugin.Header, head plugin.Head) plugin.Head // Steps.Head；nil 时原样
}

// ReadHead 见 plugin.UpstreamReader：整个报文体算一个事件。
func (r *CountReader) ReadHead(_ int, h plugin.Header) plugin.Head {
	return headHook(r.HeadHook, h, plugin.Head{Framer: plugin.WholeBody, Raw: true})
}

// Feed 见 plugin.UpstreamReader：报文体就是回复，马上可写出。
func (*CountReader) Feed(ev plugin.RawEvent, out *plugin.Step[ir.Event]) {
	out.Raw, out.Flush = append(out.Raw, ev), true
}

// Finish 见 plugin.UpstreamReader。
func (*CountReader) Finish(*plugin.Step[ir.Event]) bool { return true }

// Classify 见 plugin.UpstreamReader：照原状态、原文回，不重试。
func (*CountReader) Classify(e *plugin.ErrReply) plugin.Verdict {
	return plugin.Verdict{Signal: plugin.Signal{Then: plugin.Return}, Failure: plugin.RawFailure(e)}
}

// Reader 是转换时的读者：回复一律按 SSE 切（请求总是 stream: true）。坏的事件跳过。
// 插件要多看几样（例：会话跟踪）时嵌它、改写方法，在改写的方法里先调它的。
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
		out.Failure = failureOf(parseError(fl.Status, fl.Body))
		out.Signal = r.Sig(fl.Status, r.Hdr, fl.Body)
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
	return plugin.Verdict{Signal: r.Sig(e.Status, e.Header, e.Body), Failure: *failureOf(parseError(e.Status, e.Body))}
}

// failureOf 把读出的错误写成核心的失败（plugin.Failure，Detail 是 ir.ErrorInfo）。
func failureOf(info ir.ErrorInfo) *plugin.Failure {
	f := info.Failure()
	return &f
}
