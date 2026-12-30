// Package anthropic 是平台 anthropic 的 Claude 格式（Anthropic Messages）上游转换器（设计稿 plan-core-sdk.md 5.3、第十一节 1B）。
// 两个转换器共用这个包的代码：
//
//	anthropic-key      Anthropic 官方 API key。POST {地址}/v1/messages?beta=true，鉴权头 X-Api-Key，默认身份只有 anthropic-version
//	anthropic-sub      Claude 订阅号（Pro、Max）。同一个地址，鉴权头 Authorization: Bearer；照官方 Claude Code 2.1.358 组装
//	                   （official.go、assemble.go、thread.go），anthropic-beta 一定带 oauth-2025-04-20
//
// Claude 入口来的请求两头直通：请求体从原文改（anthropic-sub 照官方组装；anthropic-key 原样发），回复原样写回
// （anthropic-sub、anthropic-key 的回复头只留 replyHeaders，去掉上游的身份头）。
// 别的入口（Responses）走中间格式：请求由 claude.Codec.EncodeRequest 生成，回复由 claude.Decoder 读（claude 格式的编解码在 SDK 的
// rosetta/sdk/format/claude，v5-deepseek 从本包搬去）。
// 数 token（操作 count_tokens）也直通，路径换成 count_tokens，上游的回复整个原样回（回复头同上）。
//
// 代码从 executor/anthropic、codec/claude 搬来，发出的字节和以前相同。
package anthropic

import (
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"rosetta/sdk/convert"
	"rosetta/sdk/errtab"
	"rosetta/sdk/format/claude"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/llm/reg"
	"rosetta/sdk/llm/reg/icon"
	"rosetta/sdk/opt"
)

// 两个转换器的实现名（快照里节点的 Converter）。
const (
	NameKey = "anthropic-key"
	NameSub = "anthropic-sub"
)

// fixedHeaders 是转换器自己写的固定头：headers、pass_headers 选项里写了就报错（同 claude 格式的上游，claude.Fixed）。
var fixedHeaders = claude.Fixed

// KeyOptions 是 anthropic-key 的选项：claude 格式上游的选项（claude.Options，经 ClaudeOptions 交给 SDK）加转发客户端头（Relay）。
type KeyOptions struct {
	claude.Options `yaml:",inline"`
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
	return KeyOptions{Options: claude.Options{Base: opt.Base{TLS: subDefaults.TLS.Clone()}, Wire: subDefaults.Wire, KeyWire: claude.DefaultKeyWire(),
		Common: llm.Common{Errors: subDefaults.Errors, DisableMessages: subDefaults.DisableMessages}},
		Relay: Relay{ForwardPrefixes: slices.Clone(subDefaults.ForwardPrefixes), ForwardHeaders: slices.Clone(subDefaults.ForwardHeaders),
			ReplyHeaders: slices.Clone(subDefaults.ReplyHeaders)}}
}

// SubDefaults 是 anthropic-sub 第 1 层默认值：official.yaml（版本号、照官方组装的值、TLS 档案）。
// 映射给新的一份：分层加载按键盖映射，会改到 YAML 解进去的那个映射。
func SubDefaults() SubOptions {
	o := *subDefaults
	o.TLS = subDefaults.TLS.Clone()
	o.ModelMap = maps.Clone(o.ModelMap)
	o.Params = maps.Clone(o.Params)
	o.ClaudeCode.SynthHeaders = maps.Clone(o.ClaudeCode.SynthHeaders)
	o.ClaudeCode.SystemSplit = maps.Clone(o.ClaudeCode.SystemSplit)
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
	llm.PresetCredentialInvalid, llm.PresetStripThinking, llm.PresetReturn, llm.PresetCooldown, llm.PresetCooldownBackoff,
	llm.PresetModelMissing, llm.PresetDisable)

// Validate 查选项：claude 格式上游的检查（claude.Options.Validate；许用的信号预设同 SDK）。
func (o *KeyOptions) Validate() error { return o.Options.Validate() }

// Validate 查选项。
func (o *SubOptions) Validate() error {
	err := validate(&o.Base, &o.Common, presets)
	cc := &o.ClaudeCode
	errs := []error{o.ValidateParams(llm.StandardParams), o.AccountAPI.validate(), o.Wire.Check(), cc.validateValues()}
	if cc.ThreadTTL < 0 {
		errs = append(errs, errors.New("claude_code.thread_ttl 不能是负数"))
	}
	for ep, h := range cc.SystemSplit {
		b, err := hex.DecodeString(h)
		if strings.TrimSpace(ep) == "" || ep != strings.TrimSpace(ep) || err != nil || len(b) != 32 {
			errs = append(errs, errors.New("claude_code.system_split 的入口名不能为空或带空白、哈希要是 64 位十六进制（sha256）"))
		}
	}
	for _, b := range cc.FirstPartyBetas {
		if !slices.Contains(cc.BetaOrder, b) {
			errs = append(errs, fmt.Errorf("claude_code.first_party_betas：%s 不在 beta_order 里", b))
		}
	}
	return errors.Join(append([]error{err}, errs...)...)
}

// AutoProbeInterval 见 llm.AutoProbe：选项 claude_code.auto_probe_after。
func (o *SubOptions) AutoProbeInterval() time.Duration {
	return time.Duration(o.ClaudeCode.AutoProbeAfter) * time.Second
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

// Key 是 anthropic-key 转换器，实现 convert.Upstream[ir.Request, ir.Event]。零值可用。
// 嵌 SDK 的 claude.Upstream（格式、直通规则、组装都照它），只改写四步（claude.Steps）：选项（默认值照 official.yaml）、
// 请求头（多转发几个客户端头）、报错判法（先看额度窗口的回复头）、回复头说明（用量、直通时只转白名单里的回复头）。
type Key struct{ claude.Upstream }

// Sub 是 anthropic-sub 转换器。零值可用。格式、直通规则照 claude.Upstream；组装照官方 Claude Code（buildSub）。
type Sub struct{ claude.Upstream }

// baseURL 是 anthropic-key、anthropic-sub 的默认地址。
const baseURL = "https://api.anthropic.com"

// PlatformName 是平台名（订阅号和官方 key）。
const PlatformName = "anthropic"

// Platform 是平台的登记（约定见 rosetta/sdk/llm/reg）。颜色照 sub2api（frontend/src/components/admin/channel/types.ts 的 orange）。
var Platform = reg.Platform{Name: PlatformName, Title: "Anthropic", Client: "claude_code", Order: -30, Icon: icon.Claude, Color: "#f97316",
	Presets: []reg.Preset{
		{ID: "claude_sub", Title: "Claude 订阅", Description: "Claude Pro/Max 订阅号（OAuth）",
			Modes:    []reg.PresetMode{{Auth: reg.OAuth, Billing: llm.BillingSubscription}},
			BaseURLs: map[string]string{"claude": baseURL},
			Slots: []reg.CredentialSlot{reg.PrimarySlotOf(reg.OAuth, []int{llm.MinutesFiveHour, llm.MinutesWeek},
				reg.CapInference, reg.CapModels, reg.CapQuota, reg.CapPlan)}},
		{ID: "anthropic_api", Title: "Anthropic API", Description: "Anthropic 官方 API Key，按量计费",
			Modes:    []reg.PresetMode{{Auth: reg.APIKey, Billing: llm.BillingMetered}},
			BaseURLs: map[string]string{"claude": baseURL},
			Slots:    []reg.CredentialSlot{reg.PrimarySlotOf(reg.APIKey, nil, reg.CapInference, reg.CapModels)}},
	},
}

// 两个转换器的登记（约定见 rosetta/sdk/llm/reg）。
var (
	AnthropicKey = reg.Upstream[KeyOptions]{Name: NameKey, Converter: Key{}, Defaults: KeyDefaults, Platform: PlatformName, Executor: "anthropic", Auth: reg.APIKey,
		Fixed: fixedHeaders, BaseURL: baseURL}
	AnthropicSub = reg.Upstream[SubOptions]{Name: NameSub, Converter: Sub{}, Defaults: SubDefaults, Platform: PlatformName, Executor: "anthropic", Auth: reg.OAuth,
		Fixed: fixedHeaders, BaseURL: baseURL,
		Probe: []string{llm.ClassPlanQuery, llm.ClassQuotaQuery}, ResetCard: true}
)

var (
	_ convert.Upstream[ir.Request, ir.Event] = Key{}
	_ convert.Upstream[ir.Request, ir.Event] = Sub{}
	_ claude.Steps                           = Key{}
)

// Build 见 convert.Upstream：照 SDK 组装（claude.BuildWith），用 Key 改写的几步。
func (k Key) Build(in convert.Input[ir.Request], a *convert.Attempt) (*convert.OutRequest, convert.UpstreamReader[ir.Event], error) {
	return claude.BuildWith(k, in, a)
}

// keyOptions 是这次尝试的 anthropic-key 选项；没给时用 KeyDefaults。
func keyOptions(a *convert.Attempt) *KeyOptions {
	if o := opt.Of[KeyOptions](a); o != nil {
		return o
	}
	d := KeyDefaults()
	return &d
}

// Options 见 claude.Steps：没给选项时用 KeyDefaults（official.yaml 的路径、TLS 档案、错误表），不用 SDK 的标准值。
func (Key) Options(a *convert.Attempt) *claude.Options { return &keyOptions(a).Options }

// Headers 见 claude.Steps：同 SDK，pass_headers 以后多转发客户端的几个头（Relay.forward）。
func (Key) Headers(o *claude.Options, in convert.Input[ir.Request], a *convert.Attempt) convert.Header {
	var client convert.Header
	if in.Raw != nil {
		client = in.Raw.Header
	}
	h := keyOptions(a).forward(o.Pass(o.Profile(o.Identity()), client), client)
	return o.AddFixed(append(o.Apply(h), convert.Field{Name: "X-Api-Key", Slot: convert.SlotRequired}))
}

// Signal 见 claude.Steps：先看额度窗口的回复头（signal）。
func (Key) Signal(o *claude.Options, a *convert.Attempt) claude.Signaler { return signal(&o.Common, a) }

// Head 见 claude.Steps：读用量的回复头（usageMeters）；回复直通时只转白名单里的回复头（reply_headers）。
func (Key) Head(_ *claude.Options, a *convert.Attempt, h convert.Header, head convert.Head) convert.Head {
	head.Meter, head.Keep = usageMeters(h), keyOptions(a).ReplyHeaders
	return head
}

// Build 见 convert.Upstream：照官方 Claude Code 组装（buildSub）。
func (Sub) Build(in convert.Input[ir.Request], a *convert.Attempt) (*convert.OutRequest, convert.UpstreamReader[ir.Event], error) {
	o := opt.Of[SubOptions](a)
	if o == nil {
		o = subDefaults
	}
	return buildSub(in, a, o)
}

// forward 把客户端请求里该转的头（forwarded）写进 h：同名的整个换成客户端的值（客户端有几个就几个）。
// 客户端的头名是规范写法（标准库收到时已经规范化）。
func (r *Relay) forward(h convert.Header, client convert.Header) convert.Header {
	for i, f := range client {
		if !r.forwarded(f.Name) || client[:i].Has(f.Name) {
			continue
		}
		h = opt.Without(h, f.Name)
		for _, g := range client[i:] {
			if strings.EqualFold(g.Name, f.Name) {
				h = append(h, convert.Field{Name: g.Name, Value: g.Value})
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

// signal 按错误表算信号（claude.SignalWith）：错误码先是回复头给的（headCodes），再是错误体里的 error.type；错误信息含
// disable_messages 的片段时是 disable（号被停用）；查不到时回错（Return）。冷却到哪个时刻按 unifiedReset 读额度窗口的头，
// 叫等多久读 Retry-After。
func signal(c *llm.Common, a *convert.Attempt) claude.Signaler {
	return claude.SignalWith(c, a, func(h convert.Header, f *errtab.Facts) []string {
		f.ResetAt = unifiedReset(h, f.Now)
		return headCodes(*f)
	})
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
// 早于现在、晚于 convert.MaxEject 以后的不要。没有是零值。时刻是 Unix 秒（可带小数）或 RFC 3339。
// 和 CPA 的差异：CPA 再加 1 到 30 秒的随机抖动；转换器不用随机数，不加（推断影响很小）。
func unifiedReset(h convert.Header, now time.Time) time.Time {
	const p = "Anthropic-Ratelimit-Unified-"
	var at time.Time
	take := func(v string) {
		if t, ok := llm.ParseInstant(v); ok && t.After(now) && !t.After(now.Add(convert.MaxEject)) && t.After(at) {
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
