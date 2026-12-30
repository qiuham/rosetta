package app

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"

	"rosetta/account"
	"rosetta/admin"
	"rosetta/config"
	"rosetta/core"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/llm/reg"
	"rosetta/sdk/opt"
)

// 业务包只通过登记表 registry、platformRegistry（registry_gen.go，convgen 生成）认识平台和转换器：按名字找、按平台汇总，不按名字写分支。

// convByName 是登记表按实现名查。
var convByName = func() map[string]*reg.UpstreamConv {
	m := make(map[string]*reg.UpstreamConv, len(registry))
	for i := range registry {
		m[registry[i].Name] = &registry[i]
	}
	return m
}()

// platformInfo 是一个平台（照 CPA 的 provider）：元数据加上从它的转换器汇总来的信息。
// 例：anthropic 有 anthropic-sub（oauth）和 anthropic-key（apikey）；deepseek 有 deepseek-claude、deepseek-chat、deepseek-responses
// （号上选格式）。
type platformInfo struct {
	reg.Platform
	executor string                // 号的凭据、模型清单归哪种执行器（anthropic、openai、google、deepseek）
	convs    []*reg.UpstreamConv   // 它的转换器，按名字排序
	formats  []llm.Format          // 转换器吃的上游格式；几种时号上要选
	auths    []account.Auth        // 收哪些认证方式，按 knownAuths 的顺序
	fixed    []string              // 转换器自己写的固定头（并集）：号的请求头里写了就报错
	baseURLs map[llm.Format]string // 默认地址（转换器登记的），按格式；例 deepseek 的 claude 格式带 /anthropic
	http1    bool                  // 只用 HTTP/1.1 连上游：执行器自己的请求（令牌、模型清单）也用 HTTP/1.1 的连接池
}

// baseURL 是平台 p 在格式 f 下的默认地址；f 为空且平台只有一种格式时用它的。没有时是空串。
func (p *platformInfo) baseURL(f string) string {
	if f == "" && len(p.formats) == 1 {
		f = string(p.formats[0])
	}
	return p.baseURLs[llm.Format(f)]
}

// knownAuths 是业务包认识的认证方式，按这个顺序列。
var knownAuths = []account.Auth{account.AuthOAuth, account.AuthAPIKey}

var platforms, registryErr = func() (map[string]*platformInfo, error) {
	m := map[string]*platformInfo{}
	for _, p := range platformRegistry {
		m[p.Name] = &platformInfo{Platform: p}
	}
	var errs []error
	for i := range registry {
		e := &registry[i]
		p, ok := m[e.Platform]
		switch {
		case !ok:
			errs = append(errs, fmt.Errorf("转换器 %s 的平台 %s 没有登记元数据（reg.Platform）", e.Name, e.Platform))
			continue
		case p.executor != "" && p.executor != e.Executor:
			errs = append(errs, fmt.Errorf("平台 %s 的转换器执行器不一致：%s 和 %s", e.Platform, p.executor, e.Executor))
		case slices.Contains(p.formats, e.Format) && p.baseURLs[e.Format] != e.BaseURL:
			errs = append(errs, fmt.Errorf("平台 %s 的 %s 格式转换器默认地址不一致：%q 和 %q", e.Platform, e.Format, p.baseURLs[e.Format], e.BaseURL))
		}
		if p.baseURLs == nil {
			p.baseURLs = map[llm.Format]string{}
		}
		p.executor, p.baseURLs[e.Format] = e.Executor, e.BaseURL
		p.convs = append(p.convs, e)
		if !slices.Contains(p.formats, e.Format) {
			p.formats = append(p.formats, e.Format)
		}
		for _, f := range e.Fixed {
			if !slices.Contains(p.fixed, f) {
				p.fixed = append(p.fixed, f)
			}
		}
		p.http1 = p.http1 || e.HTTP1
	}
	for name, p := range m {
		if len(p.convs) == 0 {
			errs = append(errs, fmt.Errorf("平台 %s 没有转换器", name))
		}
		for _, a := range knownAuths {
			if slices.ContainsFunc(p.convs, func(e *reg.UpstreamConv) bool { return e.Auth == string(a) }) {
				p.auths = append(p.auths, a)
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(m)) {
		p := m[name]
		for _, pr := range p.Presets {
			if err := validatePresetSlots(pr); err != nil {
				errs = append(errs, fmt.Errorf("平台 %s 的预设 %s：%w", name, pr.ID, err))
			}
		}
	}
	return m, errors.Join(errs...)
}()

// validatePresetSlots 查产品预设的凭据槽位声明：槽位同构，恰好一个带 inference 能力的必需槽位；
// 槽位 ID 不重复，能力名、授权方式和 kind 匹配。
func validatePresetSlots(pr reg.Preset) error {
	if len(pr.Slots) == 0 {
		return errors.New("没有声明凭据槽位")
	}
	seen := map[string]bool{}
	quotaOwners := map[string]string{}
	inference, oauthAux := 0, 0
	validCaps := map[string]bool{reg.CapInference: true, reg.CapModels: true, reg.CapQuota: true, reg.CapBalance: true,
		reg.CapPlan: true, reg.CapSubscriptionUntil: true}
	for _, sl := range pr.Slots {
		if sl.ID == "" {
			return errors.New("有槽位没有 ID")
		}
		if seen[sl.ID] {
			return fmt.Errorf("槽位 %s 重复", sl.ID)
		}
		seen[sl.ID] = true
		isInference := slices.Contains(sl.Capabilities, reg.CapInference)
		if isInference {
			inference++
			if !sl.Required {
				return fmt.Errorf("推理槽位 %s 必须 required", sl.ID)
			}
			for _, m := range pr.Modes {
				if m.Auth != sl.Kind {
					return fmt.Errorf("推理槽位 %s 的 kind %q 和预设认证方式 %q 对不上", sl.ID, sl.Kind, m.Auth)
				}
			}
			if (sl.Kind == reg.OAuth && sl.Flow != reg.FlowLogin) || (sl.Kind == reg.APIKey && sl.Flow != reg.FlowAPIKey) {
				return fmt.Errorf("推理槽位 %s 的 flow %q 不对", sl.ID, sl.Flow)
			}
		} else if sl.Required {
			return fmt.Errorf("非推理槽位 %s 不能 required（建号时只写推理槽位凭据）", sl.ID)
		}
		if sl.Kind != reg.OAuth && sl.Kind != reg.APIKey {
			return fmt.Errorf("槽位 %s 的 kind %q 不认识", sl.ID, sl.Kind)
		}
		switch sl.Flow {
		case reg.FlowAPIKey:
			if sl.Kind != reg.APIKey || !isInference {
				return fmt.Errorf("槽位 %s 的 flow %q 只能用于 API Key 推理槽位", sl.ID, sl.Flow)
			}
		case reg.FlowLogin:
			if sl.Kind != reg.OAuth || !isInference {
				return fmt.Errorf("槽位 %s 的 flow %q 只能用于 OAuth 推理槽位", sl.ID, sl.Flow)
			}
		case reg.FlowRedirect, reg.FlowDevice:
			if sl.Kind != reg.OAuth {
				return fmt.Errorf("槽位 %s 的 flow %q 和 kind %q 不匹配", sl.ID, sl.Flow, sl.Kind)
			}
			oauthAux++
		default:
			return fmt.Errorf("槽位 %s 的 flow %q 不认识", sl.ID, sl.Flow)
		}
		seenCap := map[string]bool{}
		for _, c := range sl.Capabilities {
			if !validCaps[c] {
				return fmt.Errorf("槽位 %s 的能力 %q 不认识", sl.ID, c)
			}
			if seenCap[c] {
				return fmt.Errorf("槽位 %s 的能力 %s 重复", sl.ID, c)
			}
			seenCap[c] = true
			if c == reg.CapQuota || c == reg.CapPlan || c == reg.CapSubscriptionUntil {
				if prev, ok := quotaOwners[c]; ok {
					return fmt.Errorf("能力 %s 同时由槽位 %s 和 %s 声明；一份能力只能归一个槽位", c, prev, sl.ID)
				}
				quotaOwners[c] = sl.ID
			}
		}
		for _, w := range sl.DefaultWindows {
			if w <= 0 {
				return fmt.Errorf("槽位 %s 的默认窗口 %d 不对", sl.ID, w)
			}
		}
	}
	if inference != 1 {
		return fmt.Errorf("要有 1 个带 inference 能力的推理槽位，实际 %d 个", inference)
	}
	if oauthAux > 1 {
		return fmt.Errorf("额度适配器一次只接一份非推理 OAuth 凭据，预设最多声明 1 个 redirect/device 槽位，实际 %d 个", oauthAux)
	}
	return nil
}

func platformNames() []string {
	return slices.SortedFunc(maps.Keys(platforms), func(a, b string) int {
		return cmp.Or(cmp.Compare(platforms[a].Order, platforms[b].Order), cmp.Compare(a, b))
	})
}
func unknownPlatform(name string) error {
	return config.Unknown("平台", name, platformNames())
}

// Wiring 由静态登记表生成，供配置加载和局部写回校验。
var Wiring = func() config.Wiring {
	w := config.Wiring{Platforms: map[string][]llm.Format{}, Clients: map[string]bool{}}
	for name, p := range platforms {
		w.Platforms[name] = p.formats
	}
	for _, e := range clientRegistry {
		w.Clients[e.Name] = true
	}
	return w
}()

// upstreams 是交给核心的上游转换器：实现名 → 实现。
func upstreams() map[string]core.Upstream[ir.Request, ir.Event] {
	out := make(map[string]core.Upstream[ir.Request, ir.Event], len(registry))
	for _, e := range registry {
		out[e.Name] = e.Converter
	}
	return out
}

// converterOf 是号 a 用的转换器：平台、认证方式对得上，平台有几种格式时格式也对得上。没有时返回错误（说给人听）。
// 例子：平台 anthropic 的 apikey 号用 anthropic-key，oauth 号用 anthropic-sub；deepseek 的 claude 格式号用 deepseek-claude。
func converterOf(a account.Account) (*reg.UpstreamConv, error) {
	p, ok := platforms[a.Platform]
	if !ok {
		return nil, unknownPlatform(a.Platform)
	}
	for _, e := range p.convs {
		if e.Auth == string(a.Auth) && (len(p.formats) == 1 || string(e.Format) == a.Format) {
			return e, nil
		}
	}
	if !slices.Contains(p.auths, a.Auth) {
		return nil, fmt.Errorf("平台 %s 不支持 %s 账号，支持：%v", p.Title, a.Auth, p.auths)
	}
	return nil, fmt.Errorf("平台 %s 的接口格式须为 %s，不能是 %q", p.Title, formatList(p.formats), a.Format)
}

func formatList(fs []llm.Format) string {
	ss := make([]string, len(fs))
	for i, f := range fs {
		ss[i] = string(f)
	}
	return strings.Join(ss, " 或 ")
}

// presetOf 找平台下的产品预设。
func presetOf(platform, id string) (reg.Preset, bool) {
	if id == "" {
		return reg.Preset{}, false
	}
	p, ok := platforms[platform]
	if !ok {
		return reg.Preset{}, false
	}
	for _, pr := range p.Presets {
		if pr.ID == id {
			return pr, true
		}
	}
	return reg.Preset{}, false
}

// presetFormatBase 是预设在格式 f 下的默认地址。
func presetFormatBase(pr reg.Preset, f string) string {
	if len(pr.BaseURLs) == 0 {
		return ""
	}
	if f == "" {
		if len(pr.BaseURLs) == 1 {
			for _, v := range pr.BaseURLs {
				return v
			}
		}
		return ""
	}
	return pr.BaseURLs[f]
}

// normalizeAccount 补齐并检查账号的计费方式、认证方式和产品预设。
// inferPreset 为真且号没写预设时，按认证方式、计费方式和地址匹配平台的默认预设；显式写了空串“不使用预设”时调用方传 false。
// 返回的问题用管理接口字段名（preset、auth、billing）。
func normalizeAccount(a *account.Account, inferPreset bool) []admin.Problem {
	p, ok := platforms[a.Platform]
	if !ok {
		return nil
	}
	var ps []admin.Problem
	add := func(field, msg string) { ps = append(ps, admin.Problem{Field: field, Message: msg}) }
	// 认证方式：沿用旧行为，空串当 oauth；平台只收 apikey 时不能默认 oauth。
	if a.Auth == "" {
		if len(p.presetsAuths()) > 0 && !slices.Contains(p.presetsAuths(), account.AuthOAuth) {
			a.Auth = account.AuthAPIKey
		} else {
			a.Auth = account.AuthOAuth
		}
	}
	if a.Preset != "" {
		pr, ok := presetOf(a.Platform, a.Preset)
		if !ok {
			add("preset", fmt.Sprintf("平台 %s 没有产品预设 %q", p.Title, a.Preset))
			return ps
		}
		if a.Billing == "" {
			if len(pr.Modes) > 0 {
				for _, m := range pr.Modes {
					if m.Auth == string(a.Auth) {
						a.Billing = m.Billing
						break
					}
				}
				if a.Billing == "" {
					a.Billing = pr.Modes[0].Billing
				}
			}
		}
		if len(pr.Modes) > 0 && a.Billing != "" {
			okMode := false
			for _, m := range pr.Modes {
				if m.Auth == string(a.Auth) && m.Billing == a.Billing {
					okMode = true
					break
				}
			}
			if !okMode {
				add("billing", fmt.Sprintf("产品预设 %s 不支持 %s + %s", pr.Title, a.Auth, a.Billing))
			}
		}
	} else if inferPreset {
		// 没有显式预设时按认证+计费+地址匹配平台预设的第一项；自定义地址认不出时不猜预设。
		format := a.Format
		if format == "" && len(p.formats) == 1 {
			format = string(p.formats[0])
		}
		base := strings.TrimRight(a.BaseURL, "/")
		if base == "" {
			// 号上没写地址等于用平台这个格式的默认地址；拿它和预设地址比，不能当成“所有预设都匹配”。
			base = strings.TrimRight(p.baseURL(format), "/")
		}
		baseMatches := func(pr reg.Preset) bool {
			if base == "" {
				return false
			}
			if u := strings.TrimRight(presetFormatBase(pr, format), "/"); u != "" {
				return u == base
			}
			for _, u := range pr.BaseURLs {
				if strings.TrimRight(u, "/") == base {
					return true
				}
			}
			return false
		}
		var cands []reg.Preset
		for _, pr := range p.Presets {
			match := false
			for _, m := range pr.Modes {
				if m.Auth == string(a.Auth) && (a.Billing == "" || m.Billing == a.Billing) {
					match = true
					break
				}
			}
			if match && baseMatches(pr) {
				cands = append(cands, pr)
			}
		}
		if len(cands) > 1 && a.Billing == "" {
			// 同一地址对应多个预设（例 MiniMax Token Plan 和按量 API 默认地址一样）：不按登记顺序猜订阅，保守选按量。
			if i := slices.IndexFunc(cands, func(pr reg.Preset) bool {
				for _, m := range pr.Modes {
					if m.Auth == string(a.Auth) && m.Billing == llm.BillingMetered {
						return true
					}
				}
				return false
			}); i >= 0 {
				cands = []reg.Preset{cands[i]}
			}
		}
		if len(cands) > 0 {
			pr := cands[0]
			a.Preset = pr.ID
			if a.Billing == "" {
				for _, m := range pr.Modes {
					if m.Auth == string(a.Auth) {
						a.Billing = m.Billing
						break
					}
				}
			}
		}
	}
	if a.Billing == "" {
		if a.Auth == account.AuthOAuth {
			a.Billing = account.BillingSubscription
		} else {
			a.Billing = account.BillingMetered
		}
	}
	if err := llm.CheckBilling(a.Billing); err != nil {
		add("billing", err.Error())
	} else if a.Auth == account.AuthOAuth && a.Billing != account.BillingSubscription {
		add("billing", "OAuth 账号只能是订阅套餐")
	} else if a.Auth == account.AuthAPIKey && a.Billing == account.BillingSubscription && a.Preset == "" {
		add("billing", "没有选择产品预设时 API Key 账号只能按量计费，订阅套餐要选支持订阅的预设")
	}
	if inf, ok := inferenceSlotFor(slotsOf(*a)); !ok {
		add("preset", "这个入口没有声明推理槽位")
	} else {
		a.InferenceSlot = inf.ID
		if string(a.Auth) != inf.Kind {
			add("preset", fmt.Sprintf("推理槽位 %s 的凭据类型是 %s，和认证方式 %s 对不上", inf.ID, inf.Kind, a.Auth))
		}
	}
	return ps
}

// presetsAuths 是平台预设里用到的认证方式（按排布顺序去重）。
func (p *platformInfo) presetsAuths() []account.Auth {
	var out []account.Auth
	for _, pr := range p.Presets {
		for _, m := range pr.Modes {
			a := account.Auth(m.Auth)
			if !slices.Contains(out, a) {
				out = append(out, a)
			}
		}
	}
	return out
}

// resolved 是号 a 补上生效的地址：号写了用号的，否则平台设置的，否则平台这个格式的默认地址（转换器登记的，设计稿第零节的 3 层）。
// 例：DeepSeek 号、格式 claude、没写地址 → https://api.deepseek.com/anthropic。
func resolved(cfg *config.Config, a account.Account) account.Account {
	ps := cfg.Platforms[a.Platform]
	format := a.Format
	if p, ok := platforms[a.Platform]; ok && format == "" && len(p.formats) == 1 {
		format = string(p.formats[0])
	}
	if a.BaseURL == "" {
		a.BaseURL = cmp.Or(ps.BaseURLFor(format), ps.BaseURL)
	}
	if a.BaseURL == "" {
		if pr, ok := presetOf(a.Platform, a.Preset); ok {
			a.BaseURL = presetFormatBase(pr, format)
		}
	}
	if p, ok := platforms[a.Platform]; ok && a.BaseURL == "" {
		a.BaseURL = p.baseURL(format)
	}
	a.BaseURL = strings.TrimRight(a.BaseURL, "/")
	return a
}

// checkProxy 查代理的写法：http、https、socks5、socks5h，要有主机。空串表示不走代理。
func checkProxy(p string) error {
	if p == "" {
		return nil
	}
	u, err := url.Parse(p)
	if err != nil || u.Host == "" || !slices.Contains([]string{"http", "https", "socks5", "socks5h"}, u.Scheme) {
		return fmt.Errorf("代理 %q 格式错误：支持 http://、https://、socks5://、socks5h://", p)
	}
	return nil
}

func converterDocs(cfg *config.Config) ([]admin.Converter, error) {
	out := make([]admin.Converter, 0, len(registry))
	for _, e := range registry {
		s, err := e.Schema()
		if err != nil {
			return nil, fmt.Errorf("转换器 %s 的选项生成不了 Schema：%w", e.Name, err)
		}
		d, err := e.Defaults()
		if err != nil {
			return nil, fmt.Errorf("转换器 %s 的默认值写不成 JSON：%w", e.Name, err)
		}
		out = append(out, admin.Converter{Name: e.Name, Platform: e.Platform, Auth: account.Auth(e.Auth), Format: string(e.Format), Schema: s, Defaults: d,
			Originals: originalsOf(cfg, &e)})
	}
	for _, e := range clientRegistry {
		s, err := e.Schema()
		if err != nil {
			return nil, fmt.Errorf("客户端转换器 %s 的选项生成不了 Schema：%w", e.Name, err)
		}
		d, err := e.Defaults()
		if err != nil {
			return nil, fmt.Errorf("客户端转换器 %s 的默认值写不成 JSON：%w", e.Name, err)
		}
		out = append(out, admin.Converter{Name: e.Name, Client: e.Name, Format: string(e.Format), Schema: s, Defaults: d})
	}
	return out, nil
}

// originalsOf 是转换器 e 的 original 字段的原文（opt.Originals）：按平台设置合好的选项读资源（加载配置时读好的）。
func originalsOf(cfg *config.Config, e *reg.UpstreamConv) json.RawMessage {
	o, err := options(cfg, e, account.Account{Platform: e.Platform}, resourcesOf(cfg))
	if err != nil {
		return nil
	}
	x, ok := o.(opt.Originals)
	if !ok {
		return nil
	}
	m := x.Originals()
	if len(m) == 0 {
		return nil
	}
	b, err := json.Marshal(m)
	if err != nil {
		return nil
	}
	return b
}

// ClientVersion 是 rosetta 照的官方客户端 client 的版本：模拟它的平台（reg.Platform.Client）的转换器第 1 层默认值的
// client_version（official.yaml 写的）。没有平台模拟它时是空串。命令行（rosetta official check）用它。
// 例：ClientVersion("claude_code") = "2.1.358"。
func ClientVersion(client string) string {
	for _, e := range registry {
		if p := platforms[e.Platform]; p != nil && p.Client == client && e.Version != "" {
			return e.Version
		}
	}
	return ""
}

// typeDocs 只从静态声明和当前入口快照构造目录，不从客户端名反推平台。
func (g *Gateway) typeDocs() []admin.TypeDoc {
	out := make([]admin.TypeDoc, 0, len(platforms)+len(clientRegistry))
	for _, name := range platformNames() {
		p := platforms[name]
		d := admin.TypeDoc{Kind: admin.KindPlatform, Name: name, Title: p.Title, Icon: p.Icon, IconDark: p.IconDark, Color: p.Color, Auths: p.auths, BaseURLs: map[string]string{}, Simulates: p.Client, UsageScope: p.UsageScope, Presets: []admin.PresetDoc{}}
		for _, pr := range p.Presets {
			doc := admin.PresetDoc{ID: pr.ID, Title: pr.Title, Description: pr.Description, BaseURLs: map[string]string{}, KeyPrefix: pr.KeyPrefix}
			for f, u := range pr.BaseURLs {
				doc.BaseURLs[f] = u
			}
			for _, m := range pr.Modes {
				doc.Modes = append(doc.Modes, admin.PresetModeDoc{Auth: m.Auth, Billing: m.Billing})
			}
			for _, sl := range pr.Slots {
				doc.Slots = append(doc.Slots, admin.CredentialSlotDoc{ID: sl.ID, Title: sl.Title, Kind: sl.Kind, Flow: sl.Flow,
					Required: sl.Required, Capabilities: append([]string{}, sl.Capabilities...), DefaultWindows: append([]int{}, sl.DefaultWindows...), Purpose: sl.Purpose})
			}
			d.Presets = append(d.Presets, doc)
		}
		for _, f := range p.formats {
			d.Formats = append(d.Formats, string(f))
			d.BaseURLs[string(f)] = p.baseURLs[f]
		}
		out = append(out, d)
	}
	paths := g.ClientPaths()
	for _, c := range orderedClients() {
		out = append(out, admin.TypeDoc{Kind: admin.KindClient, Name: c.Name, Title: c.Title, Icon: c.Icon, IconDark: c.IconDark, Color: c.Color, Formats: []string{string(c.Format)}, Paths: paths[c.Name]})
	}
	return out
}
