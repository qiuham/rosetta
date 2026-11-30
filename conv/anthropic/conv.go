// Package anthropic 是插件 anthropic 的 Claude 格式（Anthropic Messages）上游转换器（设计稿 plan-core-sdk.md 5.3、第十一节 1B）。
// 两个转换器共用这个包的代码：
//
//	anthropic-key      Anthropic 官方 API key。POST {地址}/v1/messages?beta=true，鉴权头 X-Api-Key，默认身份只有 anthropic-version
//	anthropic-sub      Claude 订阅号（Pro、Max）。同一个地址，鉴权头 Authorization: Bearer；照官方 Claude Code 2.1.331 组装
//	                   （official.go、assemble.go、thread.go），anthropic-beta 一定带 oauth-2025-04-20
//
// Claude 入口来的请求两头直通：请求体从原文改（anthropic-sub 照官方组装；anthropic-key 原样发），回复原样写回
// （anthropic-sub、anthropic-key 的回复头只留 replyHeaders，去掉上游的身份头）。
// 别的入口（Responses）走中间格式：请求由 claude.EncodeRequest 生成，回复由 claude.Decoder 读（claude 格式的编解码在 SDK 的
// rosetta/sdk/format/claude，v5-deepseek 从本包搬去）。
// 数 token（操作 count_tokens）也直通，路径换成 count_tokens，上游的回复整个原样回（回复头同上）。
//
// 代码从 executor/anthropic、codec/claude 搬来，发出的字节和以前相同。
package anthropic

import (
	_ "embed"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"rosetta/sdk/errtab"
	"rosetta/sdk/format/claude"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/llm/reg"
	"rosetta/sdk/llm/session"
	"rosetta/sdk/opt"
	"rosetta/sdk/plugin"
	"rosetta/sdk/sse"
)

// 两个转换器的实现名（快照里节点的 Converter）。
const (
	NameKey = "anthropic-key"
	NameSub = "anthropic-sub"
)

// fixedHeaders 是转换器自己写的固定头：headers、pass_headers 选项里写了就报错（同 claude 格式的上游，claude.Fixed）。
var fixedHeaders = claude.Fixed

// KeyOptions 是 anthropic-key 的选项。
type KeyOptions struct {
	llm.Common     `yaml:",inline"`
	opt.Base       `yaml:",inline"`
	claude.Wire    `yaml:",inline"`
	claude.KeyWire `yaml:",inline"`
	Relay          `yaml:",inline"`
}

// SubOptions 是 anthropic-sub 的选项。client_version 是 Claude Code 的版本号（装成 claude -p 时拼 User-Agent、cc_version）；
// claude_code 是照官方组装用的值（CCValues）。
type SubOptions struct {
	llm.Common  `yaml:",inline"`
	opt.Base    `yaml:",inline"`
	ClaudeCode  CCValues `yaml:"claude_code" jsonschema:"title=Claude Code,description=按官方客户端组装"`
	claude.Wire `yaml:",inline"`
	Relay       `yaml:",inline"`
	AccountAPI  `yaml:",inline"` // 替号发的请求（登录、刷新、取资料、拉模型清单）用的值（account.go）
	// Plans 是套餐名表（v4-plans）：套餐编号 → 显示名（plan.go）。
	Plans map[string]string `yaml:"plans" jsonschema:"title=套餐名称,keytitle=套餐编号,valuetitle=显示名,section=quota,order=40"`
}

//go:embed official.yaml
var officialYAML []byte

// subDefaults 是 official.yaml 加载出的 anthropic-sub 第 1 层默认值（校验过）。只读（分层加载时 opt.Load 先拷一份）。
var subDefaults = func() *SubOptions {
	_ = presets // 先初始化 presets：Validate 编错误表要用（经接口调用，Go 的初始化顺序看不出这层依赖）
	o, err := opt.Load(SubOptions{}, officialYAML)
	if err != nil {
		panic(err) // 默认值写错了，编不进程序
	}
	return o
}()

// KeyDefaults 是 anthropic-key 第 1 层默认值：TLS 档案、错误表、disable_messages（official.yaml，和 anthropic-sub 同一套）。
func KeyDefaults() KeyOptions {
	return KeyOptions{Base: opt.Base{TLS: subDefaults.TLS}, Wire: subDefaults.Wire, KeyWire: claude.DefaultKeyWire(),
		Relay: Relay{ForwardPrefixes: slices.Clone(subDefaults.ForwardPrefixes), ForwardHeaders: slices.Clone(subDefaults.ForwardHeaders),
			ReplyHeaders: slices.Clone(subDefaults.ReplyHeaders)},
		Common: llm.Common{Errors: subDefaults.Errors, DisableMessages: subDefaults.DisableMessages}}
}

// SubDefaults 是 anthropic-sub 第 1 层默认值：official.yaml（版本号、照官方组装的值、TLS 档案）。
// 映射给新的一份：分层加载按键盖映射，会改到 YAML 解进去的那个映射。
func SubDefaults() SubOptions {
	o := *subDefaults
	o.ModelMap = maps.Clone(o.ModelMap)
	o.Params = maps.Clone(o.Params)
	o.ClaudeCode.SynthHeaders = maps.Clone(o.ClaudeCode.SynthHeaders)
	o.ClaudeCode.RequestClass = maps.Clone(o.ClaudeCode.RequestClass)
	o.ClaudeCode.FirstPartyClass = maps.Clone(o.ClaudeCode.FirstPartyClass)
	o.APIHeaders = maps.Clone(o.APIHeaders)
	o.Plans = maps.Clone(o.Plans)
	return o
}

// 错误表许用的信号预设。anthropic-sub、anthropic-key 的默认错误表在 official.yaml。
// api key 号也许用 credential_invalid：业务包的凭据回“不刷新”（NoRefresh），核心摘除这个号、换号
// （以前的例子规则 anthropic.401 在 oauth 号、api key 号混放的上游上也这样写）。
var presets = llm.Presets(llm.PresetUsageLimit, llm.PresetUsageWindow, llm.PresetRetryAfter, llm.PresetRetryOther,
	llm.PresetCredentialInvalid, llm.PresetStripThinking, llm.PresetReturn, llm.PresetCooldown, llm.PresetDisable)

// Validate 查选项。
func (o *KeyOptions) Validate() error {
	return errors.Join(validate(&o.Base, &o.Common, presets), o.Wire.Check())
}

// Validate 查选项。
func (o *SubOptions) Validate() error {
	err := validate(&o.Base, &o.Common, presets)
	cc := &o.ClaudeCode
	errs := []error{o.AccountAPI.validate(), o.Wire.Check(), cc.validateValues()}
	if cc.ThreadTTL < 0 {
		errs = append(errs, errors.New("claude_code.thread_ttl 不能是负数"))
	}
	if cc.SystemSplit != "" && len(cc.SystemSplit) != 64 {
		errs = append(errs, errors.New("claude_code.system_split 要是 64 位十六进制（sha256）"))
	}
	for _, b := range cc.FirstPartyBetas {
		if !slices.Contains(cc.BetaOrder, b) {
			errs = append(errs, fmt.Errorf("claude_code.first_party_betas：%s 不在 beta_order 里", b))
		}
	}
	return errors.Join(append([]error{err}, errs...)...)
}

// Resources 见 opt.Resourced：subscriber_extras 的资源名。
func (o *SubOptions) Resources() []string {
	if o.ClaudeCode.SubscriberExtras == "" {
		return nil
	}
	return []string{o.ClaudeCode.SubscriberExtras}
}

// SetResources 见 opt.Resourced：解析 subscriber_extras 的资源（extras.go）。
func (o *SubOptions) SetResources(r map[string][]byte) error {
	name := o.ClaudeCode.SubscriberExtras
	if name == "" {
		return nil
	}
	b, ok := r[name]
	if !ok {
		return fmt.Errorf("claude_code.subscriber_extras：缺资源 %s", name)
	}
	x, err := parseExtras(b)
	if err != nil {
		return fmt.Errorf("资源 %s：%w", name, err)
	}
	o.ClaudeCode.extras = x
	return nil
}

// Originals 见 opt.Originals：资源 subscriber_extras 里的原文，键是 claude_code 下的字段（extra_tools_cli、extra_tools_sdk、
// user_email_block）。没有资源时是空映射。
func (o *SubOptions) Originals() map[string]any {
	x := o.ClaudeCode.extras
	if x == nil || len(x.raw) == 0 {
		return map[string]any{}
	}
	cc := map[string]any{}
	for k, v := range x.raw {
		cc[k] = v
	}
	return map[string]any{"claude_code": cc}
}

// validate 查通用选项，再查 headers、pass_headers 里有没有固定头（以前 config.checkFixed）。
func validate(b *opt.Base, c *llm.Common, presets map[string]errtab.Preset) error {
	var errs []error
	if err := b.Validate(); err != nil {
		errs = append(errs, err)
	}
	if err := c.Validate(presets); err != nil {
		errs = append(errs, err)
	}
	if err := b.CheckFixed(fixedHeaders); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// Key 是 anthropic-key 转换器，实现 plugin.Upstream[ir.Request, ir.Event]。零值可用。
type Key struct{}

// Sub 是 anthropic-sub 转换器。零值可用。
type Sub struct{}

// baseURL 是 anthropic-key、anthropic-sub 的默认地址。
const baseURL = "https://api.anthropic.com"

// PluginAnthropic 是插件名（订阅号和官方 key）。
const PluginAnthropic = "anthropic"

// AnthropicPlugin 是插件的元数据（约定见 rosetta/sdk/llm/reg）：适用平台 Anthropic（平台目录里的）。
var AnthropicPlugin = reg.Plugin{Name: PluginAnthropic, Title: "Anthropic", Version: "1.0.0", Client: "Claude Code", Order: -30,
	Platforms: []string{"anthropic"}}

// 三个转换器的登记（约定见 rosetta/sdk/llm/reg）。
var (
	AnthropicKey = reg.Upstream[KeyOptions]{Name: NameKey, Converter: Key{}, Defaults: KeyDefaults, Plugin: PluginAnthropic, Executor: "anthropic", Auth: reg.APIKey,
		Fixed: fixedHeaders, BaseURL: baseURL}
	AnthropicSub = reg.Upstream[SubOptions]{Name: NameSub, Converter: Sub{}, Defaults: SubDefaults, Plugin: PluginAnthropic, Executor: "anthropic", Auth: reg.OAuth,
		Fixed: fixedHeaders, BaseURL: baseURL}
)

var (
	_ plugin.Upstream[ir.Request, ir.Event] = Key{}
	_ plugin.Upstream[ir.Request, ir.Event] = Sub{}
)

// Format 返回 claude。
func (Key) Format() string { return string(llm.FormatClaude) }

// Format 返回 claude。
func (Sub) Format() string { return string(llm.FormatClaude) }

// Mode 见 plugin.Upstream：Claude 入口和数 token 两头直通，别的入口转换。
func (Key) Mode(op, entry string, _ bool) plugin.Mode { return mode(op, entry) }

// Mode 见 plugin.Upstream：同 Key。
func (Sub) Mode(op, entry string, _ bool) plugin.Mode { return mode(op, entry) }

func mode(op, entry string) plugin.Mode {
	if op == llm.OpCountTokens {
		return plugin.Mode{RawRequest: true, RawReply: true, Once: true} // 以前转发数 token：不重试、不换号
	}
	if entry == string(llm.FormatClaude) {
		return plugin.Mode{RawRequest: true, RawReply: true}
	}
	return plugin.Mode{}
}

// Build 见 plugin.Upstream。
func (Key) Build(in plugin.Input[ir.Request], a *plugin.Attempt) (*plugin.OutRequest, plugin.UpstreamReader[ir.Event], error) {
	o := opt.Of[KeyOptions](a)
	if o == nil {
		d := KeyDefaults()
		o = &d
	}
	h := o.Profile(o.Identity())
	h = o.forward(o.Pass(h, in.Raw.Header), in.Raw.Header)
	h = append(o.Apply(h), plugin.Field{Name: "X-Api-Key", Slot: plugin.SlotRequired})
	return build(in, a, &o.Wire, o.AddFixed(h), &o.Common, o.TLS, o.ReplyHeaders)
}

// Build 见 plugin.Upstream：照官方 Claude Code 组装（buildSub）。
func (Sub) Build(in plugin.Input[ir.Request], a *plugin.Attempt) (*plugin.OutRequest, plugin.UpstreamReader[ir.Event], error) {
	o := opt.Of[SubOptions](a)
	if o == nil {
		o = subDefaults
	}
	return buildSub(in, a, o)
}

// forward 把客户端请求里该转的头（forwarded）写进 h：同名的整个换成客户端的值（客户端有几个就几个）。
// 客户端的头名是规范写法（标准库收到时已经规范化）。
func (r *Relay) forward(h plugin.Header, client plugin.Header) plugin.Header {
	for i, f := range client {
		if !r.forwarded(f.Name) || client[:i].Has(f.Name) {
			continue
		}
		h = opt.Without(h, f.Name)
		for _, g := range client[i:] {
			if strings.EqualFold(g.Name, f.Name) {
				h = append(h, plugin.Field{Name: g.Name, Value: g.Value})
			}
		}
	}
	return h
}

// withOAuthBeta 保证 anthropic-beta 里有 oauth-2025-04-20：没有就插在 claude-code-20250219 后面，
// 没有 claude-code-20250219 时放第一个。两家都这样做（sub2api gateway_upstream_request.go 第 395 行 getBetaHeader、
// CPA claude_executor_request.go 第 740 行 withClaudeOAuthCredentialBetas）。别的值和顺序不动。
// 它自己不补 extended-cache-ttl-2025-04-11；anthropic-sub 照官方组装时按有没有缓存标记补（official.go firstPartyBetas）。
// 例子：claude-code-20250219,interleaved-thinking-2025-05-14 → claude-code-20250219,oauth-2025-04-20,interleaved-thinking-2025-05-14。
// 两个值是选项 claude_code.oauth_beta、claude_code_beta。
func (cc *CCValues) withOAuthBeta(v string) string {
	betaOAuth, betaClaudeCode := cc.OAuthBeta, cc.ClaudeCodeBeta
	parts := strings.Split(v, ",")
	at := 0
	for i, p := range parts {
		p = strings.TrimSpace(p)
		if p == betaOAuth {
			return v
		}
		if p == betaClaudeCode && at == 0 {
			at = i + 1
		}
	}
	if strings.TrimSpace(v) == "" {
		return betaOAuth
	}
	out := make([]string, 0, len(parts)+1)
	out = append(out, parts[:at]...)
	out = append(out, betaOAuth)
	return strings.Join(append(out, parts[at:]...), ",")
}

// build 生成上游请求和读者。路径是 base（数 token 时换成 base/count_tokens）加 query；tls 是选项里的 TLS 档案（没写时 nil，Go 默认）；
// keep 是回复直通时能转给客户端的上游回复头（plugin.Head.Keep；replyHeaders）。
// 直通（Claude 入口、数 token）：请求体原样；转换：复制一份中间值，换模型名、删系统提示的段、按重试标记删思考块，再生成请求体。
func build(in plugin.Input[ir.Request], a *plugin.Attempt, w *claude.Wire, h plugin.Header, c *llm.Common, tls *plugin.TLSProfile, keep []string) (*plugin.OutRequest, plugin.UpstreamReader[ir.Event], error) {
	out := &plugin.OutRequest{Transport: plugin.TransportHTTP, Method: "POST", Path: w.MessagesPath, Header: h, TLS: tls}
	switch a.Op {
	case "":
	case llm.OpCountTokens:
		out.Path, out.Body = w.CountPath, in.Raw.Body
		return out, countReader{keep: keep}, nil
	default:
		return nil, nil, fmt.Errorf("claude 格式的上游不认识操作 %q", a.Op)
	}
	sig := signal(c, a)
	if in.Mid == nil {
		out.Body = in.Raw.Body
		out.UpstreamStream = a.ClientStream
		return out, &rawReader{sig: sig, keep: keep}, nil
	}
	r := in.Mid.Clone()
	r.SessionID, r.UpstreamSession, r.Account = a.StickyKey, session.Upstream(session.Key(a.Caller, a.ClientFormat, a.StickyKey), a.Node), a.Node
	r.Model = c.MapModel(r.Model)
	ir.ApplySystem(r, c)
	if slices.Contains(a.Marks, llm.MarkStripThinking) {
		ir.StripThinking(r)
	}
	body, _, err := claude.EncodeRequest(r, w.MaxTokens)
	if err != nil {
		return nil, nil, err
	}
	out.Body, out.UpstreamStream = body, true
	return out, &reader{dec: claude.NewDecoder(r), id: a.RequestID, created: a.Start.Unix(), sig: sig}, nil
}

// signal 按错误表算信号：错误码先是回复头给的（headCodes），再是错误体里的 error.type；错误信息（error.message）含 disable_messages 的片段时是 disable
// （号被停用）；查不到时回错（Return）。冷却到哪个时刻按 unifiedReset 读额度窗口的头，叫等多久读 Retry-After。
func signal(c *llm.Common, a *plugin.Attempt) signaler {
	now, marks := a.Now, a.Marks
	return func(status int, h plugin.Header, body []byte) plugin.Signal {
		typ, msg := claude.ErrorFields(body)
		f := errtab.Facts{Now: now, Wait: claude.Wait(h.Get("Retry-After"), now), ResetAt: unifiedReset(h, now), Marks: marks}
		r := c.Lookup(status, append(headCodes(f), typ)...)
		if m, ok := c.Disabled(msg); ok {
			r = errtab.Row{Signal: llm.PresetDisable, Code: m}
		}
		if s, ok := c.Signal(r, f); ok {
			return s
		}
		return plugin.Signal{Then: plugin.Return}
	}
}

// 回复头给的事实写成的错误码（设计稿 6.3 第 6 条：错误码从哪取由转换器定），排在 error.type 前面查表：
//   - window_rejected：额度窗口被拒（unifiedReset 读到了重置时刻）；
//   - has_retry_after：带了 Retry-After。
//
// 例：默认表 {status: 429, code: window_rejected, signal: usage_limit}；不带这两样的 429 查不到写了错误码的行，
// 退到只写状态码的行（默认没有：回错）。
const (
	CodeWindowRejected = "window_rejected"
	CodeHasRetryAfter  = "has_retry_after"
)

// headCodes 是回复头给的错误码，按上面的先后。
func headCodes(f errtab.Facts) []string {
	var out []string
	if !f.ResetAt.IsZero() {
		out = append(out, CodeWindowRejected)
	}
	if f.Wait >= 0 {
		out = append(out, CodeHasRetryAfter)
	}
	return out
}

// unifiedReset 是额度窗口用完时上游给的重置时刻：照 CPA helps/claude_ratelimit.go 235-363，
// 看 anthropic-ratelimit-unified-{5h,7d,7d_oi}-status 是 rejected 的那几个窗口的 -reset，再看整体 -status 是 rejected 时的
// -reset（它等于 overage 的 -reset、而且 representative-claim 含 overage 时是计费周期的边界，不用）；取最晚的。
// 早于现在、晚于 plugin.MaxEject 以后的不要。没有是零值。时刻是 Unix 秒（可带小数）或 RFC 3339。
// 和 CPA 的差异：CPA 再加 1 到 30 秒的随机抖动；转换器不用随机数，不加（推断影响很小）。
func unifiedReset(h plugin.Header, now time.Time) time.Time {
	const p = "Anthropic-Ratelimit-Unified-"
	var at time.Time
	take := func(v string) {
		if t, ok := parseInstant(v); ok && t.After(now) && !t.After(now.Add(plugin.MaxEject)) && t.After(at) {
			at = t
		}
	}
	for _, w := range []string{"5h", "7d", "7d_oi"} {
		if strings.EqualFold(h.Get(p+w+"-Status"), "rejected") {
			take(h.Get(p + w + "-Reset"))
		}
	}
	if strings.EqualFold(h.Get(p+"Status"), "rejected") {
		r := h.Get(p + "Reset")
		if !(r != "" && r == h.Get(p+"Overage-Reset") && strings.Contains(strings.ToLower(h.Get(p+"Representative-Claim")), "overage")) {
			take(r)
		}
	}
	return at
}

// parseInstant 读 Unix 秒（可带小数）或 RFC 3339 的时刻。
func parseInstant(v string) (time.Time, bool) {
	v = strings.TrimSpace(v)
	if v == "" {
		return time.Time{}, false
	}
	if f, err := strconv.ParseFloat(v, 64); err == nil {
		if f <= 0 || f > 1e11 {
			return time.Time{}, false
		}
		sec, frac := math.Modf(f)
		return time.Unix(int64(sec), int64(frac*1e9)), true
	}
	t, err := time.Parse(time.RFC3339, v)
	return t, err == nil
}

// reader 是转换时一次尝试的读者。
type reader struct {
	dec     *claude.Decoder
	id      string // 上游没给回复编号时用请求编号
	created int64  // 上游没给创建时刻时用收到请求的时刻
	hdr     plugin.Header
	sig     signaler
	track   *replyTracker // anthropic-sub：记会话状态（thread.go）；别的转换器是 nil
	plan    *threadPlan
}

// ReadHead 见 plugin.UpstreamReader：回复一律按 SSE 切（请求总是 stream: true）。
func (r *reader) ReadHead(_ int, h plugin.Header) plugin.Head {
	r.hdr = h
	if r.track != nil {
		r.track.head(h)
	}
	return plugin.Head{Framer: sse.Framer, Meter: usageMeters(h)}
}

// Feed 见 plugin.UpstreamReader。坏的事件跳过（以前 pipeline 记一条日志后跳过）。
func (r *reader) Feed(ev plugin.RawEvent, out *plugin.Step[ir.Event]) {
	e := sse.Of(ev)
	if r.track != nil {
		r.track.feed(e)
	}
	evs, err := r.dec.Feed(e)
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
		info := claude.ParseError(fl.Status, fl.Body)
		out.Failure = &plugin.Failure{Status: info.Status, Code: string(info.Type), Message: info.Message, Detail: info}
		out.Signal = r.sig(fl.Status, r.hdr, fl.Body)
	}
}

// Finish 见 plugin.UpstreamReader。
func (r *reader) Finish(out *plugin.Step[ir.Event]) bool {
	evs, complete := r.dec.Finish()
	r.emit(evs, out)
	if complete && out.Failure == nil && r.track != nil {
		out.Session = r.track.state(r.plan)
	}
	return complete
}

// Classify 见 plugin.UpstreamReader。
func (r *reader) Classify(e *plugin.ErrReply) plugin.Verdict {
	info := claude.ParseError(e.Status, e.Body)
	return plugin.Verdict{Signal: threadSignal(r.plan, e.Status, r.sig(e.Status, e.Header, e.Body)),
		Failure: plugin.Failure{Status: info.Status, Code: string(info.Type), Message: info.Message, Detail: info}}
}
