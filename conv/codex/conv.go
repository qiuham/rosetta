package codex

import (
	_ "embed"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"rosetta/sdk/convert"
	"rosetta/sdk/format/responses"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/llm/reg"
	"rosetta/sdk/llm/reg/icon"
	"rosetta/sdk/llm/session"
	"rosetta/sdk/opt"
	"rosetta/sdk/sse"
)

// Name 是这个上游转换器的实现名（快照里节点的 Converter）。
const Name = "codex"

// Options 是 Codex 转换器的选项。默认值在 official.yaml（随官方版本变的值，含错误表）。
type Options struct {
	llm.Common `yaml:",inline"`
	opt.Base   `yaml:",inline"`

	Platform   string `yaml:"platform" jsonschema:"title=平台,description=User-Agent 括号里的值,section=identity,order=20"` // User-Agent 括号里的系统和架构，例："Ubuntu 22.4.0; x86_64"
	Terminal   string `yaml:"terminal" jsonschema:"title=终端,description=User-Agent 里的终端,section=identity,order=22"`  // User-Agent 里的终端，例："xterm-256color"
	Originator string `yaml:"originator" jsonschema:"title=来源标识,description=originator 头,section=identity,order=30"` // originator 头，也是 User-Agent 的开头，例："codex_exec"
	// TUIOriginator 是交互式 Codex 的 originator（客户端是交互式时用它代替 Originator，见 tui.go），例："codex-tui"。
	// Responses 入口的客户端发来的 originator 头是这个值时也认作交互式。
	TUIOriginator string `yaml:"tui_originator" jsonschema:"title=交互式标识,description=交互式时的 originator,section=identity,order=32"`
	// BetaFeatures 是 x-codex-beta-features 头的值（官方按版本开的测试功能，逗号分隔）；空表示不写这个头。
	BetaFeatures string `yaml:"beta_features" jsonschema:"title=测试功能,description=测试功能头的值,section=body,order=20"`
	// Transport 是发上游的方式（11-24 用户定，名字暂定）：auto（默认）按节点地址选——地址的主机是 chatgpt.com 时
	// 照官方内置 provider 走 WebSocket（shapeWS），别的地址照官方自定义 provider 走 HTTP（shapeHTTP）；
	// websocket、http 强制用这一种（连同它的请求形状）。
	Transport string `yaml:"transport" jsonschema:"title=发送方式,description=自动则按地址选择,enum=auto:自动,enum=websocket:WebSocket,enum=http:HTTP,section=connection,order=30"`

	Wire       `yaml:",inline"`
	AccountAPI `yaml:",inline"` // 替号发的请求（登录、刷新、拉模型清单）用的值（account.go）
	// Plans 是套餐名表（v4-plans）：上游的套餐编号 → 显示名（plan.go）。
	Plans map[string]string `yaml:"plans" jsonschema:"title=套餐名称,keytitle=套餐编号,valuetitle=显示名,section=quota,order=40"`
}

// Wire 是照官方 Codex 组装请求用的值（official.yaml；结构在 Go：头有哪几个、请求体的键）。名字暂定。
type Wire struct {
	// WSHost 是 transport 为 auto 时走 WebSocket 的主机（官方内置 provider 的主机）。
	WSHost string `yaml:"ws_host" jsonschema:"title=长连接主机,description=自动时按此主机用 WebSocket,section=connection,order=32"`
	// WSFallbackCooldown 是临时回退到 HTTP 的冷却秒数（Codex 0.180.0 WEBSOCKET_FALLBACK_COOLDOWN=5 分钟）。
	WSFallbackCooldown int `yaml:"ws_fallback_cooldown" jsonschema:"title=长连接回退冷却,description=临时改走 HTTP 的秒数,unit=秒,section=connection,order=34"`
	// Exclude 是 HTTP 和 WS 握手都发的 x-codex-exclude 头（Codex 0.180.0 build_responses_headers；默认
	// UsageAttributionPolicy::Exclude 的 tools,usage.attribution，改成 tools 相当于 Retain）；空串不写。
	Exclude string `yaml:"exclude" jsonschema:"title=响应排除,description=排除头，空串不写,section=header,order=24"`
	// ExcludeStreamFields 是 x-codex-exclude-stream-fields 头的值（Codex 0.180.0 with_default_stream_exclusions）；
	// 空串不写。
	ExcludeStreamFields string `yaml:"exclude_stream_fields" jsonschema:"title=排除流字段,description=排除流字段头，空串不写,section=header,order=26"`
	// UserAgent 是 User-Agent 的模板（官方 get_codex_user_agent）：{originator}、{version}、{platform}、{terminal} 换成对应的值。
	UserAgent string `yaml:"user_agent" jsonschema:"title=UA 模板,description=可用 {version} 等占位,section=header,order=40"`
	// WSHeaderOrder、HTTPHeaderOrder 是两种请求头的先后（头名，不分大小写）。没列的头排在最后，按组装的先后。
	WSHeaderOrder   []string `yaml:"ws_header_order" jsonschema:"title=长连接头顺序,description=WebSocket 握手头的先后,section=header,order=32,ordered"`
	HTTPHeaderOrder []string `yaml:"http_header_order" jsonschema:"title=HTTP 头顺序,description=HTTP 请求头的先后,section=header,order=30,ordered"`
	OpenAIBeta      string   `yaml:"openai_beta" jsonschema:"title=beta 头,description=长连接的 beta 头,section=body,order=22"`
	WSExtensions    string   `yaml:"ws_extensions" jsonschema:"title=长连接扩展,description=长连接的扩展头,section=header,order=76"`
	// ResponsesLite 是 x-openai-internal-codex-responses-lite 头（HTTP）和 client_metadata 里同名项（WebSocket）的值。
	ResponsesLite  string `yaml:"responses_lite" jsonschema:"title=精简回复,description=responses-lite 头的值,section=header,order=78"`
	Accept         string `yaml:"accept" jsonschema:"title=接受类型,description=HTTP 对话的 accept 头,section=header,order=60"`
	AcceptEncoding string `yaml:"accept_encoding" jsonschema:"title=压缩方式,description=accept-encoding 头,section=header,order=62"`
	// 路径：对话接在节点地址后面；查额度、查卡接在去掉 /codex 的节点地址后面（用卡是查卡路径加 /consume）。
	ResponsesPath string `yaml:"responses_path" jsonschema:"title=对话路径,description=接在地址后面,section=connection,order=20"`
	QuotaPath     string `yaml:"quota_path" jsonschema:"title=额度路径,description=查询额度的路径,section=quota,order=20"`
	CreditsPath   string `yaml:"credits_path" jsonschema:"title=重置卡路径,description=查询重置卡的路径,section=quota,order=22"`
	// 请求体里的值。
	ReasoningContext string `yaml:"reasoning_context" jsonschema:"title=思考上下文,description=reasoning.context 的值,section=body,order=70"`
	Verbosity        string `yaml:"verbosity" jsonschema:"title=详略,description=客户端没给时的 verbosity,section=body,order=72"`
	// AccessPrograms 是正式请求（WebSocket）最后的 access_programs（按键名排序写）；空表示不写。
	AccessPrograms map[string]string `yaml:"access_programs" jsonschema:"title=访问计划,description=access_programs 的内容,section=body,order=80"`
	// ServiceTiers 是客户端的 service_tier → 发出的值（例 fast → priority）；不在表里的不发。
	ServiceTiers     map[string]string `yaml:"service_tiers" jsonschema:"title=服务档位,description=客户端档位对应发出的值,keytitle=客户端,valuetitle=发出,section=body,order=74"`
	OutputSchemaName string            `yaml:"output_schema_name" jsonschema:"title=输出格式名,description=结构化输出没给名字时用,section=body,order=76"`
	GuardianCredits  string            `yaml:"guardian_credits" jsonschema:"title=守护点数,description=client_metadata 里的值,section=body,order=79"`
	// TUIReasoningSummary 是交互式 Codex 没带 reasoning.summary 时的默认值（样本 tui-unset：auto）。
	TUIReasoningSummary string `yaml:"tui_reasoning_summary" jsonschema:"title=交互式思考摘要,description=默认值，空串不写,section=body,order=80"`
	// TUIReasoningSummaryDelivery 是交互式 Codex 的 stream_options.reasoning_summary_delivery（样本 tui-unset：sequential_cutoff）；空串不发 stream_options。
	TUIReasoningSummaryDelivery string   `yaml:"tui_reasoning_summary_delivery" jsonschema:"title=交互式摘要投递,description=默认投递值，空串不发,section=body,order=81"`
	TurnMetadata                TurnMeta `yaml:"turn_metadata" jsonschema:"title=回合元数据,description=回合元数据头的环境值,section=identity,order=60"`
}

// TurnMeta 是 x-codex-turn-metadata 里描述客户端环境的值（样本 exec-unset）。
type TurnMeta struct {
	AgentName                  string `yaml:"agent_name" jsonschema:"title=代理名"`
	Sandbox                    string `yaml:"sandbox" jsonschema:"title=沙箱"`
	SandboxMode                string `yaml:"sandbox_mode" jsonschema:"title=沙箱模式"`
	AutoReviewEnabled          bool   `yaml:"auto_review_enabled" jsonschema:"title=自动审查"`
	NodeReplAutoReviewRequired bool   `yaml:"node_repl_auto_review_required" jsonschema:"title=REPL 需审查"`
	NodeReplDisabled           bool   `yaml:"node_repl_disabled" jsonschema:"title=关闭 REPL"`
	AnalyticsEnabled           bool   `yaml:"analytics_enabled" jsonschema:"title=统计"`
	WorkspaceKind              string `yaml:"workspace_kind" jsonschema:"title=工作区种类,description=工作区种类值，空串不写"`
}

// 选项 transport 的值。
const (
	TransportAuto      = "auto"
	TransportWebSocket = "websocket"
	TransportHTTP      = "http"
)

//go:embed official.yaml
var officialYAML []byte

// Defaults 是第 1 层默认值：错误表（Go）加上 official.yaml。
func Defaults() Options {
	o := *defaultOptions
	o.Plans = maps.Clone(o.Plans) // 分层加载时往里解，不改 defaultOptions
	return o
}

// defaultOptions 是校验过（错误表编好了）的默认值：节点没给选项时、重放时用。
var defaultOptions = func() *Options {
	_ = Presets // Validate 要用；写在这里让 Presets 先初始化
	o, err := opt.Load(Options{}, officialYAML)
	if err != nil {
		panic(err) // 默认值写错了，编不进程序
	}
	return o
}()

// fixed 是转换器自己写的头，选项改不了：凭据槽，按这次请求算出来的头（会话号、轮次、请求体的写法、粘性路由），
// 和 WebSocket 握手的头。
var fixed = []string{"authorization", "chatgpt-account-id", "content-type", "accept", "accept-encoding", "session-id", "thread-id",
	"x-client-request-id", "x-codex-window-id", "x-codex-turn-metadata", "x-codex-turn-state", "openai-beta",
	"sec-websocket-key", "sec-websocket-version", "sec-websocket-extensions"}

// Validate 查选项。
func (o *Options) Validate() error {
	var errs []error
	if err := o.Base.Validate(); err != nil {
		errs = append(errs, err)
	}
	if err := o.Common.Validate(Presets); err != nil {
		errs = append(errs, err)
	}
	if err := o.ValidateParams(nil); err != nil { // Codex 后端不收这几个参数（effort.go 的 dropUnsent）
		errs = append(errs, err)
	}
	if err := o.CheckFixed(fixed); err != nil {
		errs = append(errs, err)
	}
	switch o.Transport {
	case TransportAuto, TransportWebSocket, TransportHTTP:
	default:
		errs = append(errs, fmt.Errorf("transport 只能是 auto、websocket、http：%q", o.Transport))
	}
	if o.WSFallbackCooldown <= 0 {
		errs = append(errs, errors.New("ws_fallback_cooldown 要大于 0"))
	}
	for _, p := range [][2]string{{"responses_path", o.ResponsesPath}, {"quota_path", o.QuotaPath}, {"credits_path", o.CreditsPath}} {
		if !strings.HasPrefix(p[1], "/") {
			errs = append(errs, fmt.Errorf("%s 要以 / 开头：%q", p[0], p[1]))
		}
	}
	return errors.Join(errs...)
}

// shapeOf 按选项 transport 和节点地址选形状（见 Options.Transport）。
func (o *Options) shapeOf(baseURL string) shape {
	switch o.Transport {
	case TransportWebSocket:
		return shapeWS
	case TransportHTTP:
		return shapeHTTP
	}
	if o.WSHost != "" && strings.EqualFold(hostOf(baseURL), o.WSHost) {
		return shapeWS
	}
	return shapeHTTP
}

// httpRequest 是走 HTTP 的上游请求和读者。本该走 WebSocket、这次改走了 HTTP 时（shapeFor），
// 请求带 KeepSession；ownsState 时包一层读者，用动态 tracker 管回退/禁用和 turn-state，成功读完后交合并状态。
func (o *Options) httpRequest(h convert.Header, body []byte, a *convert.Attempt, rd codexReader, ownsState bool, tracker *turnTracker) (*convert.OutRequest, convert.UpstreamReader[ir.Event], error) {
	out := &convert.OutRequest{Transport: convert.TransportHTTP, Method: "POST", Path: o.ResponsesPath, Header: h, Body: body, UpstreamStream: true, TLS: o.TLS}
	if o.shapeOf(a.BaseURL) == shapeWS { // 本该走 WebSocket、这次回退到 HTTP
		out.KeepSession = true // 回退再失败也保留会话里的回退/禁用状态
		if !ownsState || tracker == nil {
			return out, rd, nil
		}
		switch {
		case slices.Contains(a.Marks, MarkWSDisable) || tracker.base.WSDisabled:
			tracker.setDisabled()
		case tracker.base.HTTPUntilMS > 0 && a.Start.UnixMilli() < tracker.base.HTTPUntilMS:
			// 后续回退请求保留原截止时刻，不滑动延长
		case slices.Contains(a.Marks, MarkWSFallback):
			tracker.setTempFallback(a.Now, fallbackCooldown(o))
		}
		return out, &httpFallback{codexReader: rd, tracker: tracker}, nil
	}
	if !ownsState {
		out.KeepSession = true // TUI 附带请求失败不抹主会话状态（保留的是主会话已有状态，不代表附带请求能更新它）
	}
	return out, rd, nil
}

// shapeFor 是这次尝试的形状：同 shapeOf；本该走 WebSocket 时，这几种情况改走 HTTP：
//   - 上一次 WebSocket 临时失败（重试标记 MarkWSFallback）或握手 426（MarkWSDisable）；
//   - 这个节点上的会话正处在临时回退期（a.Start 早于 http_until_ms）或 426 整会话禁用（ws_disabled）。
//
// 冷却在请求开始时看 a.Start（同一请求内后续尝试不弹回 WebSocket）；到 a.Start == deadline 恢复 WebSocket。
func (o *Options) shapeFor(a *convert.Attempt) shape {
	sh := o.shapeOf(a.BaseURL)
	if sh != shapeWS {
		return sh
	}
	if slices.Contains(a.Marks, MarkWSFallback) || slices.Contains(a.Marks, MarkWSDisable) ||
		decodeState(a.Session).fallbackActive(a.Start) {
		return shapeHTTP
	}
	return sh
}

// officialOAuthHost 报告地址是不是官方 OAuth 目标（Codex 0.180.0 is_openai_api_url 的 trusted 条件：
// https、默认端口 443、无用户名密码、无 fragment，host 为官方 API/ChatGPT 允许列表）。官方只对这类目标发
// x-codex-installation-id 头。
func officialOAuthHost(baseURL string) bool {
	if strings.Contains(baseURL, "#") {
		return false
	}
	scheme, rest, ok := strings.Cut(baseURL, "://")
	if !ok || !strings.EqualFold(scheme, "https") {
		return false
	}
	if i := strings.IndexAny(rest, "/?"); i >= 0 {
		rest = rest[:i]
	}
	if rest == "" || strings.Contains(rest, "@") {
		return false
	}
	if i := strings.LastIndexByte(rest, ':'); i >= 0 {
		if rest[i+1:] != "443" {
			return false
		}
		rest = rest[:i]
	}
	host := strings.ToLower(rest)
	host = strings.TrimSuffix(host, ".")
	switch host {
	case "chatgpt.com", "chat.openai.com", "chatgpt-staging.com",
		"api.openai.com", "gov.api.openai.com", "us.api.openai.com", "eu.api.openai.com",
		"au.api.openai.com", "ca.api.openai.com", "jp.api.openai.com", "in.api.openai.com",
		"sg.api.openai.com", "kr.api.openai.com", "gb.api.openai.com", "ae.api.openai.com",
		"mtls.api.openai.com", "mtls-us.api.openai.com", "mtls-eu.api.openai.com",
		"api.openai.org", "api.openai-staging.com":
		return true
	}
	return strings.HasSuffix(host, ".chatgpt.com") || strings.HasSuffix(host, ".chatgpt-staging.com")
}

// hostOf 取地址里的主机名（不带端口），例："https://chatgpt.com/backend-api/codex" → "chatgpt.com"。
// 转换器不导入 net/url（标准库白名单），自己切。
func hostOf(u string) string {
	_, rest, ok := strings.Cut(u, "://")
	if !ok {
		return ""
	}
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		rest = rest[:i]
	}
	if i := strings.LastIndexByte(rest, '@'); i >= 0 {
		rest = rest[i+1:]
	}
	if strings.HasPrefix(rest, "[") {
		if i := strings.IndexByte(rest, ']'); i >= 0 {
			return rest[1:i]
		}
	}
	if i := strings.LastIndexByte(rest, ':'); i >= 0 {
		rest = rest[:i]
	}
	return rest
}

// Presets 是 Codex 错误表许用的信号预设。
var Presets = llm.Presets(llm.PresetUsageLimit, llm.PresetUsageWindow, llm.PresetRetryAfter, llm.PresetRetryOther,
	llm.PresetCredentialInvalid, llm.PresetStripThinking, llm.PresetReturn, llm.PresetCooldown, llm.PresetCooldownBackoff,
	llm.PresetModelMissing, llm.PresetDisable)

// Converter 是 Codex 上游转换器，实现 convert.Upstream[ir.Request, ir.Event]。零值可用。
type Converter struct{}

// PlatformName 是 codex 转换器所属的平台名。
const PlatformName = "openai"

// Platform 是平台的登记（约定见 rosetta/sdk/llm/reg）。颜色照 sub2api（frontend/src/components/admin/channel/types.ts 的 emerald）。
var Platform = reg.Platform{Name: PlatformName, Title: "OpenAI", Client: "codex_cli", Order: -20, Icon: icon.OpenAI, IconDark: icon.OpenAIDark,
	Color: "#10b981",
	Presets: []reg.Preset{
		{ID: "chatgpt_codex", Title: "ChatGPT / Codex", Description: "ChatGPT / Codex 订阅号（OAuth）",
			Modes:    []reg.PresetMode{{Auth: reg.OAuth, Billing: llm.BillingSubscription}},
			BaseURLs: map[string]string{"responses": "https://chatgpt.com/backend-api/codex"},
			Slots: []reg.CredentialSlot{reg.PrimarySlotOf(reg.OAuth, []int{llm.MinutesFiveHour, llm.MinutesWeek},
				reg.CapInference, reg.CapModels, reg.CapQuota, reg.CapPlan, reg.CapSubscriptionUntil)}},
	},
}

// Codex 是 codex 转换器的登记（约定见 rosetta/sdk/llm/reg）。连接照官方 Codex 0.180.0 的档案建（conn.go）。
var Codex = reg.Upstream[Options]{Name: Name, Converter: Converter{}, Defaults: Defaults, Platform: PlatformName, Executor: "openai", Auth: reg.OAuth,
	Fixed: fixed, BaseURL: "https://chatgpt.com/backend-api/codex",
	Probe: []string{llm.ClassCardQuery, llm.ClassQuotaQuery}, ResetCard: true}

var _ convert.Upstream[ir.Request, ir.Event] = Converter{}

// Format 返回 responses。
func (Converter) Format() string { return string(llm.FormatResponses) }

func rawReply(entryFormat string, clientStream bool) bool {
	return entryFormat == string(llm.FormatResponses) && clientStream
}

// Build 见 convert.Upstream。每次尝试从只读的中间值重新生成：复制一份再改。查额度（类别 quota_query）另组装（quota.go），查卡、用卡（credit_query、card_use）也是（credits.go）。
func (Converter) Build(in convert.Input[ir.Request], a *convert.Attempt) (*convert.OutRequest, convert.UpstreamReader[ir.Event], error) {
	o := opt.Of[Options](a)
	if o == nil {
		o = defaultOptions
	}
	if out, rd, ok, err := sideRequest(o, a, in.Raw); ok {
		return out, rd, err
	}
	sess := session.Upstream(session.Key(a.Caller, a.ClientFormat, a.StickyKey), a.Node)
	seed := sess
	if seed == "" {
		seed = "req:" + a.RequestID // 没有会话标识：每个请求一个会话
	}
	raw := rawReply(a.ClientFormat, a.ClientStream)
	mid, err := in.Request()
	if err != nil {
		return nil, nil, err
	}
	r := mid.Clone()
	r.SessionID, r.UpstreamSession, r.Account = a.StickyKey, sess, a.Node
	r.Model = llm.UpstreamModel(a, &o.Common, r.Model)
	ir.ApplySystem(r, &o.Common)
	for _, m := range a.Marks {
		if m == MarkStripThinking {
			ir.StripThinking(r)
		}
	}
	tui := interactive(mid, a, o)
	ownsState := !tui || mainClass(a.Class)
	x := newIDs(seed, a.Node, a.Start, a.Now)
	turn := turnOf(r, x)
	if a.RequestID != "" {
		x.sampling = uuidOf(4, "sampling", a.RequestID, a.Node)
		if ownsState && turn != "" {
			if prev := decodeState(a.Session); prev.Resp != "" && prev.RespTurn == turn {
				x.predecessors = []string{prev.Resp}
			}
		}
	}
	tracker := newTurnTracker(a, turn, ownsState)
	token := turnStateOf(a.Marks)
	if tracker != nil {
		token = tracker.token
	}
	sh := o.shapeFor(a)
	h := headers{o: o, x: x, orig: o.Originator, trigger: triggerExec, warm: true, state: token, turn: turn,
		installation: officialOAuthHost(a.BaseURL)}
	if tui {
		h.orig, h.trigger = o.TUIOriginator, triggerUser
	}
	body, _, err := officialRequest(o, r, x, raw, sh, h.trigger, h.orig, token)
	if err != nil {
		return nil, nil, err
	}
	var client convert.Header
	if in.Raw != nil {
		client = in.Raw.Header
	}
	h.model, h.eff = r.Model, body.effort
	mk := func(req *ir.Request, tr *turnTracker) codexReader {
		if raw {
			return &rawReader{watch: responses.Watcher{Decoder: (responses.Codec{}).DecodeStream(req)}, now: a.Now, marks: a.Marks, errs: &o.Common, turnState: token, tracker: tr}
		}
		return &reader{dec: (responses.Codec{}).DecodeStream(req), id: a.RequestID, created: a.Start.Unix(), now: a.Now, marks: a.Marks, errs: &o.Common, turnState: token, tracker: tr}
	}
	if sh == shapeHTTP {
		var tr *turnTracker
		if ownsState && o.shapeOf(a.BaseURL) != shapeWS { // 普通 HTTP 请求由 reader 自己管状态；WS 回退由 httpFallback 管
			tr = tracker
		}
		rd := mk(r, tr)
		if raw {
			rd = mk(&ir.Request{}, tr)
		}
		return o.httpRequest(h.http(client), body.body, a, rd, ownsState, tracker)
	}
	main := mk(r, nil)
	if raw {
		main = mk(&ir.Request{}, nil)
	}
	wr := &wsReader{warm: mk(&ir.Request{}, nil), main: main, body: body, raw: raw, now: a.Now, cooldown: fallbackCooldown(o), ownsState: ownsState, marks: a.Marks, turnState: token, tracker: tracker}
	out := &convert.OutRequest{Transport: convert.TransportWebSocket, Path: o.ResponsesPath, TLS: o.TLS}
	if !ownsState {
		out.KeepSession = true // TUI 附带请求失败不抹主会话状态（保留的是主会话已有状态，不代表附带请求能更新它）
	}
	if !tui || !mainClass(a.Class) {
		out.Header, out.Body = h.ws(client), body.prewarm
		return out, wr, nil
	}
	tuiWS(out, wr, h, client, a.Session, body)
	return out, wr, nil
}

// tuiWS 填交互式主请求的 WebSocket 请求：同一会话一条连接一直开着，接得上就只发增量（规则见 tui.go）。
func tuiWS(out *convert.OutRequest, wr *wsReader, h headers, client convert.Header, s *convert.Session, body *officialBody) {
	p := planWS(s, body)
	wr.plan, wr.track, out.Keep = &p, newReplyTracker(), true
	switch {
	case p.reuse && p.prev != "":
		out.Reuse, out.Body, wr.sent, wr.cont, wr.reused = true, body.delta(p.prev, p.from), true, true, true
	case p.reuse:
		out.Reuse, out.Body, wr.sent, wr.reused = true, body.full(), true, true
	case p.prewarm:
		out.Header, out.Body = h.ws(client), body.prewarm
	default:
		h.warm = false
		out.Header, out.Body, wr.sent = h.ws(client), body.full(), true
	}
}

// turnOf 是这次请求所在轮次的轮次号。
func turnOf(r *ir.Request, x *ids) string { return x.turnID(turns(r) - 1) }

// headers 是生成请求头要的东西。
type headers struct {
	o                *Options
	x                *ids
	turn, model, eff string
	state            string // 生效的 x-codex-turn-state（HTTP 请求头；WS 写进 client_metadata）；空表示不写
	orig             string // originator：codex exec 的或交互式的（tui.go）
	trigger          string // turn_trigger
	warm             bool   // WebSocket 握手的 x-codex-turn-metadata 是预热的（新连接先预热时）；否则是这一轮的
	installation     bool   // 官方 OAuth 目标：握手/HTTP 请求带 x-codex-installation-id 头
}

func field(name, value string) convert.Field { return convert.Field{Name: name, Value: value} }

// userAgent 按选项 user_agent 的模板拼（默认照官方 get_codex_user_agent：originator/版本 (平台) 终端 (originator; 版本)）。
func (h headers) userAgent() string {
	o := h.o
	return strings.NewReplacer("{originator}", h.orig, "{version}", o.ClientVersion, "{platform}", o.Platform,
		"{terminal}", o.Terminal).Replace(o.UserAgent)
}

// reorder 把头按 order 的先后排（头名不分大小写）；order 里没有的头按原来的先后排在最后。
func reorder(h convert.Header, order []string) convert.Header {
	if len(order) == 0 {
		return h
	}
	out := make(convert.Header, 0, len(h))
	used := make([]bool, len(h))
	for _, name := range order {
		for i, f := range h {
			if !used[i] && strings.EqualFold(f.Name, name) {
				out, used[i] = append(out, f), true
			}
		}
	}
	for i, f := range h {
		if !used[i] {
			out = append(out, f)
		}
	}
	return out
}

// ws 是 WebSocket 握手的头，照官方 0.180.0 的顺序（样本 exec-unset 的 GET /backend-api/codex/responses，头名除 WebSocket
// 的几个外全小写）：Host、Connection、Upgrade、Sec-WebSocket-Version、Sec-WebSocket-Key（传输填）、[cookie]、chatgpt-account-id、
// authorization、user-agent、originator、version、x-codex-beta-features、x-client-request-id、session-id、thread-id、
// x-codex-window-id、x-codex-turn-metadata（预热的）、x-codex-routing-hint、openai-beta、sec-websocket-extensions。
// cookie 不写（官方的 cookie 是附带请求里服务端设的，网关不发附带请求；见报告）。x-codex-turn-state 不写握手头，
// 放 WS 请求体 client_metadata（照官方 0.180.0）。
// x-codex-exclude-stream-fields 和 x-codex-exclude 默认非空时生成、不受 replace_headers 影响（Wire 留空则不写，
// 通用 headers 选项仍可显式添加）；replace_headers 时不写身份头（user-agent、originator、version、x-codex-beta-features、x-codex-routing-hint）。
// 客户端转来的头（pass_headers）和 headers 选项改同名的值，新加的排在最后。
func (h headers) ws(client convert.Header) convert.Header {
	o, x := h.o, h.x
	ident := !o.ReplaceHeaders
	t := func(name string) convert.Field { return convert.Field{Name: name, Slot: convert.SlotTransport} }
	out := make(convert.Header, 0, 24)
	out = append(out, t("Host"), t("Connection"), t("Upgrade"), t("Sec-WebSocket-Version"), t("Sec-WebSocket-Key"),
		convert.Field{Name: "chatgpt-account-id", Slot: convert.SlotOptional}, convert.Field{Name: "authorization", Slot: convert.SlotRequired})
	if o.ExcludeStreamFields != "" {
		out = append(out, field("x-codex-exclude-stream-fields", o.ExcludeStreamFields))
	}
	if o.Exclude != "" {
		out = append(out, field("x-codex-exclude", o.Exclude))
	}
	if ident {
		out = append(out, field("user-agent", h.userAgent()), field("originator", h.orig))
		if h.installation {
			out = append(out, field("x-codex-installation-id", x.install))
		}
		out = append(out, field("version", o.ClientVersion))
		if o.BetaFeatures != "" {
			out = append(out, field("x-codex-beta-features", o.BetaFeatures))
		}
	}
	out = append(out, field("x-client-request-id", x.thread), field("session-id", x.thread), field("thread-id", x.thread),
		field("x-codex-window-id", x.thread+":0"), field("x-codex-turn-metadata", turnMetadata(&o.TurnMetadata, x, h.turn, h.model, h.eff, h.eff != "", h.warm, h.trigger, "")))
	if ident {
		out = append(out, field("x-codex-routing-hint", "model="+h.model))
	}
	out = append(out, field("openai-beta", o.OpenAIBeta), field("sec-websocket-extensions", o.WSExtensions))
	return o.Apply(o.Pass(reorder(out, o.WSHeaderOrder), client))
}

// http 是 HTTP POST 的头，照官方 0.180.0 自定义 provider 的顺序（样本 exec-custom，HTTP/2，头名全小写）：
// [x-codex-exclude-stream-fields]、[x-codex-exclude]、x-codex-beta-features、x-codex-window-id、x-codex-turn-metadata、
// [x-codex-turn-state]、x-openai-internal-codex-responses-lite、
// x-client-request-id、session-id、thread-id、accept、content-type、authorization、chatgpt-account-id、originator、user-agent、
// accept-encoding、[cookie]、content-length（HTTP/1.1 时 host、content-length 照占位的位置写；谈成 h2 时头由 x/net/http2 写，顺序不照官方）。
// x-codex-exclude-stream-fields、x-codex-exclude 默认非空时写、不受 replace_headers 影响（位置按源码插入顺序推断）。
// 没有 version、x-codex-routing-hint；请求体不压缩。
// replace_headers 时不写身份头（x-codex-beta-features、x-openai-internal-codex-responses-lite、originator、user-agent）。
func (h headers) http(client convert.Header) convert.Header {
	o, x := h.o, h.x
	ident := !o.ReplaceHeaders
	out := make(convert.Header, 0, 24)
	if o.ExcludeStreamFields != "" {
		out = append(out, field("x-codex-exclude-stream-fields", o.ExcludeStreamFields))
	}
	if o.Exclude != "" {
		out = append(out, field("x-codex-exclude", o.Exclude))
	}
	if ident && o.BetaFeatures != "" {
		out = append(out, field("x-codex-beta-features", o.BetaFeatures))
	}
	out = append(out, field("x-codex-window-id", x.thread+":0"), field("x-codex-turn-metadata", turnMetadata(&o.TurnMetadata, x, h.turn, h.model, h.eff, h.eff != "", false, h.trigger, "")))
	if h.state != "" {
		out = append(out, field("x-codex-turn-state", h.state))
	}
	if ident {
		out = append(out, field("x-openai-internal-codex-responses-lite", o.ResponsesLite))
	}
	out = append(out, field("x-client-request-id", x.thread), field("session-id", x.thread), field("thread-id", x.thread),
		field("accept", o.Accept), field("content-type", "application/json"),
		convert.Field{Name: "authorization", Slot: convert.SlotRequired}, convert.Field{Name: "chatgpt-account-id", Slot: convert.SlotOptional})
	if ident {
		out = append(out, field("originator", h.orig))
		if h.installation {
			out = append(out, field("x-codex-installation-id", x.install))
		}
		out = append(out, field("user-agent", h.userAgent()))
	}
	out = append(out, field("accept-encoding", o.AcceptEncoding), convert.Field{Name: "host", Slot: convert.SlotTransport},
		convert.Field{Name: "content-length", Slot: convert.SlotTransport})
	return o.Apply(o.Pass(reorder(out, o.HTTPHeaderOrder), client))
}

// reader 是转换时一次尝试的读者：带着这次请求的工具名反向表、模型名、账号标记（在 decoder 里）。
type reader struct {
	dec       *responses.Decoder
	id        string // 上游没给回复编号时用请求编号
	created   int64  // 上游没给创建时刻时用收到请求的时刻
	now       time.Time
	marks     []string // 这次尝试带着的重试标记（错误表的预设要看，例：凭据刷新过）
	hdr       convert.Header
	errs      *llm.Common  // 错误表
	turnState string       // 本轮已接受的 x-codex-turn-state（OnceLock）
	tracker   *turnTracker // 拥有状态时：写回 Step.Session / 失败状态；nil 时只本地记重试标记
	resp      string       // 上游回复编号（response.created 的 response.id）
}

func (r *reader) observeTurn(tok string) {
	if tok == "" {
		return
	}
	if r.tracker != nil {
		if r.tracker.observe(tok) {
			r.turnState = r.tracker.token
		}
	} else if r.turnState == "" {
		r.turnState = tok
	}
}

// ReadHead 见 convert.UpstreamReader：读用量窗口；回复一律按 SSE 切。
func (r *reader) ReadHead(_ int, h convert.Header) convert.Head {
	r.hdr = h
	r.observeTurn(h.Get("x-codex-turn-state"))
	return convert.Head{Framer: sse.Framer, Meter: usageMeters(h)}
}

// Feed 见 convert.UpstreamReader。坏的事件跳过（以前 pipeline 记一条日志后跳过）。
func (r *reader) Feed(ev convert.RawEvent, out *convert.Step[ir.Event]) {
	evs, err := r.dec.Feed(sse.Of(ev))
	if err != nil {
		return
	}
	r.emit(evs, out)
}

func (r *reader) emit(evs []ir.Event, out *convert.Step[ir.Event]) {
	for i := range evs {
		if m := evs[i].Message; evs[i].Kind == ir.EvMessageStart && m != nil {
			if m.ID == "" {
				m.ID = r.id
			} else {
				r.resp = m.ID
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
		sig := withTurnState(carryRetryMarks(classify(r.errs, fl.Status, r.hdr, fl.Body, r.now, r.marks), r.marks), r.turnState)
		info := responses.ParseError(fl.Status, fl.Body)
		if sig.Kind == convert.KindDisabled {
			info = responses.ParseErrorNoContext(fl.Status, fl.Body)
		}
		out.Failure = &convert.Failure{Status: info.Status, Code: string(info.Type), Message: info.Message, Detail: info}
		out.Signal = sig
	}
}

// Finish 见 convert.UpstreamReader。
func (r *reader) Finish(out *convert.Step[ir.Event]) bool {
	evs, complete := r.dec.Finish()
	r.emit(evs, out)
	if complete && out.Failure == nil && r.tracker != nil {
		r.tracker.setResp(r.resp)
		if r.tracker.shouldWriteSuccess() {
			out.Session = r.tracker.bytes()
		}
	}
	return complete
}

// FailureSession 见 convert.FailureState：失败也要写回本轮新拿到的 turn-state 等状态变化。
func (r *reader) FailureSession() []byte { return r.tracker.failureBytes() }

// Classify 见 convert.UpstreamReader。
func (r *reader) Classify(e *convert.ErrReply) convert.Verdict {
	sig := withTurnState(carryRetryMarks(classify(r.errs, e.Status, e.Header, e.Body, r.now, r.marks), r.marks), r.turnState)
	info := responses.ParseError(e.Status, e.Body)
	if sig.Kind == convert.KindDisabled {
		info = responses.ParseErrorNoContext(e.Status, e.Body)
	}
	return convert.Verdict{Signal: sig, Failure: convert.Failure{Status: info.Status, Code: string(info.Type), Message: info.Message, Detail: info}}
}

// ReplayWS 同 Replay，但读 WebSocket 的回复：先读预热的回复，预热结束时发 frame，再读正式请求的回复
// （raw 为真时是回复直通的读者）。给对照测试用：同一条回复流走 WebSocket 时，客户端看到的要和 HTTP 时相同。
func ReplayWS(r *ir.Request, a *convert.Attempt, raw bool, frame []byte) convert.UpstreamReader[ir.Event] {
	var main codexReader = &reader{dec: (responses.Codec{}).DecodeStream(r), id: a.RequestID, created: a.Start.Unix(), now: a.Now, marks: a.Marks, errs: &defaultOptions.Common}
	if raw {
		main = &rawReader{watch: responses.NewWatcher(), now: a.Now, marks: a.Marks, errs: &defaultOptions.Common}
	}
	warm := &rawReader{watch: responses.NewWatcher(), now: a.Now, marks: a.Marks, errs: &defaultOptions.Common}
	return &wsReader{warm: warm, main: main, raw: raw, body: &officialBody{body: frame}}
}

// Replay 返回一个读者，读“已经按 r 生成好的请求”的回复：r 的模型名、账号、工具名反向表都照用。
// 给重放和对照测试用（设计稿 8.4 的 testkit.Stream、rosetta replay）；正常请求走 Build。
func Replay(r *ir.Request, a *convert.Attempt) convert.UpstreamReader[ir.Event] {
	return &reader{dec: (responses.Codec{}).DecodeStream(r), id: a.RequestID, created: a.Start.Unix(), now: a.Now, marks: a.Marks, errs: &defaultOptions.Common}
}
