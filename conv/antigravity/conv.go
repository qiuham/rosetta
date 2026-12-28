package antigravity

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/llm/reg"
	"rosetta/sdk/llm/session"
	"rosetta/sdk/opt"
	"rosetta/sdk/plugin"
	"rosetta/sdk/sse"
)

// Name 是这个上游转换器的实现名（快照里节点的 Converter）。
const Name = "antigravity"

// AttrProject 是节点属性里项目编号的名字。业务包的凭据给（plugin.Credential.Attrs），第一次用这个号时开通得到
// （loadCodeAssist 的 cloudaicompanionProject；agy 样本里订阅号是 aicode-consumers）。
const AttrProject = "project"

// tuiOriginator 是交互式 Codex 的 originator（Codex 0.180.0 样本；同 conv/codex 的选项 tui_originator 的默认值）：
// Responses 入口的客户端带这个头才算交互式（ir.Interactive）。
const tuiOriginator = "codex-tui"

// Options 是 Antigravity 转换器的选项。
type Options struct {
	llm.Common `yaml:",inline"`
	opt.Base   `yaml:",inline"`
	// Agy 是照官方 agy 组装用的值（agy.go；名字暂定）。
	Agy        Agy              `yaml:"agy" jsonschema:"title=agy,description=按官方 agy 组装"`
	AccountAPI `yaml:",inline"` // 替号发的请求（登录、刷新、开通、拉模型清单）用的值（account.go）
	// Plans 是套餐名表（v4-plans）：套餐编号 → 显示名（plan.go）。
	Plans map[string]string `yaml:"plans" jsonschema:"title=套餐名称,keytitle=套餐编号,valuetitle=显示名,section=quota,order=40"`
}

//go:embed official.yaml
var officialYAML []byte

// defaults 是 official.yaml 加载出的第 1 层默认值（校验过，没有资源）。只读：Defaults 给一份新的映射。
var defaults = func() *Options {
	_ = Presets // Validate 经接口调到，初始化顺序要写明：先有 Presets
	o, err := opt.Load(Options{}, officialYAML)
	if err != nil {
		panic(err) // 默认值写错了，编不进程序
	}
	return o
}()

// Defaults 是第 1 层默认值：official.yaml（照 agy 1.5.18：版本号、模型名映射、模型目录、User-Agent 的值、官方原文的资源名、
// 删 Claude Code 计费头、401 刷新、TLS 档案）。映射是新的一份：分层加载时往里解，不改 defaults。
func Defaults() Options {
	o := *defaults
	o.ModelMap = maps.Clone(o.ModelMap)
	o.Agy.Models = maps.Clone(o.Agy.Models)
	o.Agy.Labels = maps.Clone(o.Agy.Labels)
	o.Plans = maps.Clone(o.Plans)
	return o
}

var _ opt.Originals = (*Options)(nil)

// fixed 是转换器自己写的头，选项改不了（以前执行器的固定头）。
var fixed = []string{"Authorization", "Content-Type"}

// Validate 查选项，编好错误表。
func (o *Options) Validate() error {
	var errs []error
	if err := o.Base.Validate(); err != nil {
		errs = append(errs, err)
	}
	if err := o.Common.Validate(Presets); err != nil {
		errs = append(errs, err)
	}
	if err := o.CheckFixed(fixed); err != nil {
		errs = append(errs, err)
	}
	if err := o.Agy.validate(); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// Resources 见 opt.Resourced：agy.prompt 的资源名（官方原文，不进仓库）。
func (o *Options) Resources() []string {
	if o.Agy.Prompt == "" {
		return nil
	}
	return []string{o.Agy.Prompt}
}

// SetResources 见 opt.Resourced：解析 agy.prompt 的资源（agy.go 的 prompt）。
func (o *Options) SetResources(r map[string][]byte) error {
	name := o.Agy.Prompt
	if name == "" {
		return nil
	}
	b, ok := r[name]
	if !ok {
		return fmt.Errorf("agy.prompt：缺资源 %s", name)
	}
	raw, err := readPrompt(b)
	if err != nil {
		return fmt.Errorf("资源 %s：%w", name, err)
	}
	p, err := o.Agy.PromptText.parse(*raw)
	if err != nil {
		return fmt.Errorf("agy.prompt_text：%w", err)
	}
	o.Agy.orig, o.Agy.prompt = raw, p
	return nil
}

// Originals 见 opt.Originals：资源里的原文（agy.prompt_text 各段）。没读资源时是空映射。
func (o *Options) Originals() map[string]any {
	r := o.Agy.orig
	if r == nil {
		return map[string]any{}
	}
	text := map[string]any{}
	for k, v := range r.fields() {
		text[k] = v
	}
	return map[string]any{"agy": map[string]any{"prompt_text": text}}
}

// Presets 是 Antigravity 错误表许用的信号预设。没有重试标记，所以没有 strip_thinking。
var Presets = llm.Presets(llm.PresetUsageLimit, llm.PresetUsageWindow, llm.PresetRetryAfter, llm.PresetRetryOther,
	llm.PresetCredentialInvalid, llm.PresetReturn, llm.PresetCooldown, llm.PresetCooldownBackoff, llm.PresetModelMissing,
	llm.PresetDisable)

// Converter 是 Antigravity 上游转换器，实现 plugin.Upstream[ir.Request, ir.Event]。零值可用。
type Converter struct{}

// Plugin 是 antigravity 转换器所属的插件名。
const Plugin = "google"

// GooglePlugin 是插件 google 的元数据（约定见 rosetta/sdk/llm/reg）：适用平台 Antigravity（平台目录里的）。
var GooglePlugin = reg.Plugin{Name: Plugin, Title: "Google", Version: "1.0.0", Client: "agy", StartMap: startMap, Order: -10,
	Platforms: []string{"antigravity"}}

// startMap 是号还没拉到模型清单时推荐的映射起点（reg.Plugin.StartMap）：照 sub2api 的 DefaultAntigravityModelMapping
// （backend/internal/domain/constants.go 第 112 到 191 行），只取 Claude、Gemini 两部分里真正换名的条目
// （原名对原名的白名单条目不要：rosetta 不写映射就原名发）。gemini-pro-agent 是 sub2api 的 AntigravityGemini31ProAgentModel。
var startMap = map[string]string{
	"claude-opus-5-5":                "claude-opus-5-5-high",
	"claude-sonnet-5-5":              "claude-sonnet-5-5-high",
	"claude-opus-4-6":                "claude-opus-4-6-thinking",
	"claude-opus-4-5-thinking":       "claude-opus-4-6-thinking",
	"claude-sonnet-4-5-thinking":     "claude-sonnet-4-6",
	"claude-opus-4-5-20251101":       "claude-opus-4-6-thinking",
	"claude-sonnet-4-5-20250929":     "claude-sonnet-4-6",
	"claude-haiku-4-5":               "claude-sonnet-4-6",
	"claude-haiku-4-5-20251001":      "claude-sonnet-4-6",
	"gemini-2.5-flash-image-preview": "gemini-2.5-flash-image",
	"gemini-3-flash-preview":         "gemini-3-flash",
	"gemini-3-pro-preview":           "gemini-3-pro-high",
	"gemini-3.1-pro":                 "gemini-pro-agent",
	"gemini-3.1-pro-high":            "gemini-pro-agent",
	"gemini-3.1-pro-preview":         "gemini-pro-agent",
	"gemini-3.1-flash-image-preview": "gemini-3.1-flash-image",
	"gemini-4-argon":                 "gemini-4-argon-high",
	"gemini-3-pro-image":             "gemini-3.1-flash-image",
	"gemini-3-pro-image-preview":     "gemini-3.1-flash-image",
}

// Antigravity 是 antigravity 转换器的登记（约定见 rosetta/sdk/llm/reg）。只用 HTTP/1.1（agy 连 cloudcode-pa 只报 http/1.1）。
// 版本号跟 official.yaml 走（结构和版本号照同一份官方样本）。
var Antigravity = reg.Upstream[Options]{Name: Name, Converter: Converter{}, Defaults: Defaults, Plugin: Plugin, Executor: "google", Auth: reg.OAuth,
	Fixed: fixed, HTTP1: true, BaseURL: "https://daily-cloudcode-pa.googleapis.com"}

var _ plugin.Upstream[ir.Request, ir.Event] = Converter{}

// Format 返回 antigravity。
func (Converter) Format() string { return string(llm.FormatAntigravity) }

// Build 见 plugin.Upstream。照官方 agy 组装（agy.go）：每次尝试从只读的中间值复制一份再改：认形状、按 system_prompt 改系统提示、
// 换模型名，再生成请求体。起标题（请求类别 title）照 agy 的起标题请求组装（encodeCheckpoint）。
// 上游只走流式：POST /v1internal:streamGenerateContent?alt=sse。查额度（类别 quota_query）另组装（quota.go），查套餐（plan_query）也是（plan.go）。
func (Converter) Build(in plugin.Input[ir.Request], a *plugin.Attempt) (*plugin.OutRequest, plugin.UpstreamReader[ir.Event], error) {
	o := opt.Of[Options](a)
	if o == nil {
		return nil, nil, errors.New("antigravity：节点没给选项")
	}
	if a.Class == llm.ClassPlanQuery || a.Class == llm.ClassQuotaQuery {
		return sideRequest(o, in.Raw, a)
	}
	if o.Agy.prompt == nil {
		return nil, nil, fmt.Errorf("antigravity：官方原文的资源 %s 没加载（agy.prompt）", o.Agy.Prompt)
	}
	project := a.NodeAttrs[AttrProject]
	if project == "" {
		return nil, nil, fmt.Errorf("节点 %s 没有项目编号（%s）", a.Node, AttrProject)
	}
	mid, err := in.Request()
	if err != nil {
		return nil, nil, err
	}
	r := mid.Clone()
	var client plugin.Header
	orig := ""
	if in.Raw != nil {
		client = in.Raw.Header
		orig = in.Raw.Header.Get("originator")
	}
	tui := ir.Interactive(r, llm.Format(a.ClientFormat), orig, tuiOriginator)
	r.SessionID = a.StickyKey
	r.UpstreamSession = session.Upstream(session.Key(a.Caller, a.ClientFormat, a.StickyKey), a.Node)
	r.Account = a.Node
	ir.ApplySystem(r, &o.Common)
	seed := r.UpstreamSession
	if seed == "" {
		seed = "first:" + a.Node + "\x00" + firstUserText(r)
	}
	x := &agyCtx{agy: &o.Agy, p: o.Agy.prompt, ids: newIDs(seed), tui: tui, start: a.Start, now: a.Now, attempt: a.N}
	title := a.Class == llm.ClassTitle
	var body []byte
	if title {
		r.Model = o.Agy.TitleModel
		text, media := titleText(r)
		body = encodeCheckpoint(project, r.Model, x, text, media, a.RequestID)
	} else {
		if a.Session != nil {
			x.prev = parseState(a.Session.Data)
		}
		mapped := o.MapModel(r.Model)
		if a.Harness == "agy" { // agy 网关发 base 模型名 + reasoning_effort；别家客户端不改模型名
			mapped = o.Agy.effortModel(r.Model, mapped, r.Thinking, func(m string) bool { return o.serves(m, a) })
		}
		r.Model = mapped
		var err error
		if body, _, err = encodeRequest(r, project, x); err != nil {
			return nil, nil, err
		}
	}
	out := &plugin.OutRequest{Transport: plugin.TransportHTTP, Method: "POST", Path: o.Agy.ChatPath,
		Header: header(o, client), Body: body, Model: r.Model, UpstreamStream: true, TLS: o.TLS}
	rd := &reader{dec: decodeStream(r), o: o, id: a.RequestID, created: a.Start.Unix(), now: a.Now, marks: a.Marks}
	if title {
		rd.dec.titleJSON = len(r.OutputFormat) > 0
	} else if a.StickyKey != "" {
		rd.state, _ = json.Marshal(x.state)
	}
	return out, rd, nil
}

// serves 报告这个号接不接模型 m：写了模型白名单按白名单；没写按号的模型清单（节点属性 AttrModels）；
// 拿不到清单（单测、业务包自己造的请求）时算接。
func (o *Options) serves(m string, a *plugin.Attempt) bool {
	for _, p := range o.ExcludeModels {
		if llm.MatchGlob(p, m) {
			return false
		}
	}
	if len(o.Models) > 0 {
		for _, p := range o.Models {
			if llm.MatchGlob(p, m) {
				return true
			}
		}
		return false
	}
	if listed := a.NodeAttrs[llm.AttrModels]; listed != "" {
		return slices.Contains(strings.Split(listed, ","), m)
	}
	return true
}

// firstUserText 是第一条用户消息的文字（没有粘性键时当会话种子）。
func firstUserText(r *ir.Request) string {
	for _, m := range r.Messages {
		if m.Role != ir.RoleUser {
			continue
		}
		for _, b := range m.Blocks {
			if b.Kind == ir.KindText {
				return b.Text.String()
			}
		}
		return ""
	}
	return ""
}

// header 写请求头，名字、值、先后照选项 agy.headers（默认照 agy 1.5.16：Host、User-Agent、Content-Length、Authorization、
// Content-Type、Accept-Encoding；样本每个对话请求都一样）。Host、Content-Length 由传输写、Authorization 是凭据（只占位置）；
// 值里的 {version} 换成 client_version。replace_headers 时不写 User-Agent；客户端转来的头（pass_headers）和 headers 选项
// 改同名的值，新加的排在最后。
func header(o *Options, client plugin.Header) plugin.Header {
	h := make(plugin.Header, 0, len(o.Agy.Headers)+2)
	for _, f := range o.Agy.Headers {
		switch {
		case strings.EqualFold(f.Name, hdrHost), strings.EqualFold(f.Name, hdrLength):
			h = append(h, plugin.Field{Name: f.Name, Slot: plugin.SlotTransport})
		case strings.EqualFold(f.Name, hdrAuth):
			h = append(h, plugin.Field{Name: f.Name, Slot: plugin.SlotRequired})
		case o.ReplaceHeaders && strings.EqualFold(f.Name, hdrUA):
		default:
			h = append(h, plugin.Field{Name: f.Name, Value: strings.ReplaceAll(f.Value, "{version}", o.ClientVersion)})
		}
	}
	return o.Apply(o.Pass(h, client))
}

// sideRequest 组装查额度（quota.go）、查套餐（plan.go）的请求。raw 是客户端请求（业务包自己发的可以是 nil），只取它的头。
func sideRequest(o *Options, raw *plugin.Req, a *plugin.Attempt) (*plugin.OutRequest, plugin.UpstreamReader[ir.Event], error) {
	var client plugin.Header
	if raw != nil {
		client = raw.Header
	}
	if a.Class == llm.ClassPlanQuery {
		out, rd := planRequest(o, client)
		return out, rd, nil
	}
	project := a.NodeAttrs[AttrProject]
	if project == "" {
		return nil, nil, fmt.Errorf("节点 %s 没有项目编号（%s）", a.Node, AttrProject)
	}
	out, rd := quotaRequest(o, project, client, a.Now)
	return out, rd, nil
}

// reader 是一次尝试的读者：带着这次请求的工具名反向表、模型名、账号标记（在 decoder 里）、签名、finishReason 等流的状态。
type reader struct {
	dec     *decoder
	o       *Options
	id      string // 上游没给回复编号时用请求编号
	created int64  // 上游没给创建时刻时用收到请求的时刻
	now     time.Time
	marks   []string      // 这次尝试带着的重试标记（错误表的预设要看，例：凭据刷新过）
	hdr     plugin.Header // 回复头（流里失败时读 Retry-After）
	state   []byte        // 回复读完时交给核心的会话状态（agyState）；nil 表示不记
}

// ReadHead 见 plugin.UpstreamReader：回复一律按 SSE 切。
func (r *reader) ReadHead(_ int, h plugin.Header) plugin.Head {
	r.hdr = h
	return plugin.Head{Framer: sse.Framer}
}

// Feed 见 plugin.UpstreamReader。坏的事件跳过（以前 pipeline 记一条日志后跳过）。
func (r *reader) Feed(ev plugin.RawEvent, out *plugin.Step[ir.Event]) {
	evs, err := r.dec.Feed(sse.Of(ev))
	if err != nil {
		return
	}
	r.emit(evs, out)
}

// emit 交出事件：消息开始补上游没给的回复编号和创建时刻（以前 pipeline 的 stamp）；流里失败时带上失败和信号。
func (r *reader) emit(evs []ir.Event, out *plugin.Step[ir.Event]) {
	ir.FillMessage(evs, r.id, r.created)
	out.Events = append(out.Events, evs...)
	out.Flush = ir.HasContent(evs)
	out.Content, out.ContentSet = r.dec.Content(), true
	out.Meter = ir.UsageMeters(out.Meter, evs)
	if fl := r.dec.Failure(); fl != nil {
		f := parseError(fl.Status, fl.Body).Failure()
		out.Failure, out.Signal = &f, classify(fl.Status, r.hdr, fl.Body, r.o, r.now, r.marks)
	}
}

// Finish 见 plugin.UpstreamReader：补 message_delta（停止原因、最后一次的用量）和 message_stop；回复完整时交出会话状态。
func (r *reader) Finish(out *plugin.Step[ir.Event]) bool {
	evs, complete := r.dec.Finish()
	r.emit(evs, out)
	if complete && r.state != nil {
		out.Session = r.state
	}
	return complete
}

// Classify 见 plugin.UpstreamReader。
func (r *reader) Classify(e *plugin.ErrReply) plugin.Verdict {
	return plugin.Verdict{Signal: classify(e.Status, e.Header, e.Body, r.o, r.now, r.marks), Failure: parseError(e.Status, e.Body).Failure()}
}
