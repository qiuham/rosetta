package anthropic

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"rosetta/sdk/convert"
	"rosetta/sdk/jsonv"
	"rosetta/sdk/jsonw"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/session"
	"rosetta/sdk/opt"
)

// anthropic-sub 照官方 Claude Code 2.1.358 组装（设计稿 7.1、第十一节第 2 步；11-24 用户定）。
//
// Claude Code 指向 rosetta（本机地址）时把自己当第三方端点（capture-real-report 第二节“指向本机地址”）：
// 去掉 6 个头、6 个 beta、thread、diagnostics、billing 块里的 5 项、system 缓存的 scope: global、advisor 工具，
// 工具也不带 eager_input_streaming。rosetta 收到的是这种“本机形状”，这里组装回 Claude Code 直连官方时的样子：
//
//   - 请求头：顺序、大小写照官方（officialHeaders）；客户端送来的值照用，网关补回第一方才有的 6 个头。
//   - anthropic-beta：客户端的照用，按官方顺序补回第一方才有的 beta（选项 claude_code.first_party_betas）。
//   - billing 块（system[0]）：cc_version、cc_entrypoint、cc_workload、cc_is_subagent 照客户端；补 cch（请求体写好后算）、
//     cc_prev_req、cc_prompt_id、cc_turn_origin、cc_prompt_index、cc_turn_index（JS 源码 eta()）。
//   - system：客户端合成一块的 Claude Code 提示按“共享 / 会话”两段拆开，共享段带 scope: global（源码 VWi()）。
//   - 工具：自定义工具加 eager_input_streaming: true；最后加 advisor 服务端工具（选项 claude_code.advisor）。
//   - thread、diagnostics：照官方的“接着上一条”（tether）规则，靠核心的会话状态（convert.Session，thread.go）。
//
// 形状跟着客户端的模式（11-24 用户定）：billing 块里的 cc_entrypoint 是 cli 就是交互式，sdk-cli 就是 claude -p。
// 两种形状的差别大多由客户端自己带来（User-Agent、thinking.display、工具、safeguards），网关只按模式定 cc_turn_origin、
// cc_prompt_index。别的入口（Responses）和不是 Claude Code 的客户端先“装成”claude -p 的本机形状（cloak），再走同一条路。

// CCValues 是照 Claude Code 组装用的、随官方版本变的值（official.yaml 的 claude_code；设计稿 6.6：值在 YAML）。
type CCValues struct {
	// DispatchID 是 anthropic-dispatch-id 的值（官方按服务端开关给，2.1.358 仍是 v2d；只在流式请求上有）。空表示不写这个头。
	DispatchID string `yaml:"dispatch_id" jsonschema:"title=调度编号,description=留空则不发送,section=header,order=74"`
	// BetaOrder 是官方 anthropic-beta 里各值的先后（补回的 beta 按它找位置）。
	BetaOrder []string `yaml:"beta_order" jsonschema:"title=beta 顺序,description=anthropic-beta 的顺序,section=body,order=22,ordered"`
	// FirstPartyBetas 是官方 Claude Code（订阅登录、直连官方）发、指向本机或用 key 登录时不发的 beta：网关补回（补给谁见 firstPartyBetas）。
	FirstPartyBetas []string `yaml:"first_party_betas" jsonschema:"title=官方 beta,description=仅直连官方时发送,section=body,order=24"`
	// ThreadTTL 是网关当服务端会话（thread）还在的时长，秒：上一个请求结束后超过它就新开。官方默认 300 秒（服务端开关
	// tengu_jaunty_charm）；默认值留 10 秒余量（290），见 official.yaml。
	ThreadTTL int `yaml:"thread_ttl" jsonschema:"title=会话保留,description=超时则新开会话,unit=秒,section=identity,order=50"`
	// SystemSplit 是各 cc_entrypoint 的 Claude Code 系统提示里第一段“会话”段开头 32 字节的 sha256（十六进制）：本机形状把
	// 共享段和会话段用空行接成一块，网关在这里拆开。不写原文（官方提示原文不进仓库）。没有这个入口的哈希时不拆。
	SystemSplit map[string]string `yaml:"system_split" jsonschema:"title=提示拆分点,description=各入口会话段开头的 sha256,keytitle=入口,valuetitle=sha256,section=prompt,order=30"`
	// AcceptEncoding 是 Accept-Encoding 的值（官方是 "gzip, deflate, br, zstd"）。报的编码核心都要能解（br、deflate、gzip 核心自带，
	// zstd 由业务包接上）。
	AcceptEncoding string `yaml:"accept_encoding" jsonschema:"title=压缩方式,description=Accept-Encoding 头,section=header,order=62"`
	// Advisor 为真时给主请求加 advisor 服务端工具（官方第一方端点加；工具在服务端执行，客户端只显示结果）。
	Advisor bool `yaml:"advisor" jsonschema:"title=advisor 工具,description=主请求添加 advisor 工具,section=body,order=40"`
	// QuotaModel、TitleModel 是额度探测、起标题两种辅助请求在直连官方时用的模型（样本 tui-unset：Haiku 4.5、Haiku 5.5）。
	// 指向本机时 Claude Code 改用主模型（样本 tui-local/startup/L001、turn1/L002），网关照官方换回来。空表示不换。
	QuotaModel string `yaml:"quota_model" jsonschema:"title=额度查询模型,description=留空则不替换,section=quota,order=12"`
	TitleModel string `yaml:"title_model" jsonschema:"title=标题生成模型,description=留空则不替换,section=model,order=50"`
	// QuotaBetas 是额度探测的 anthropic-beta（官方那一串，样本 tui-unset/two-turn/009）：额度探测照它写，不看客户端的。
	QuotaBetas []string `yaml:"quota_betas" jsonschema:"title=额度查询 beta,description=查询额度时发送,section=quota,order=14"`
	// SubscriberExtras 是资源名（暂定）：订阅登录的 Claude Code 才发的工具和 userEmail 块，网关给用 key 登录的 Claude Code 的请求
	// 补上。原文是官方提示，不进仓库，由运维放进配置目录的 resources/ 下（格式、怎么生成见 extras.go）；加载配置时读，缺了报错。
	SubscriberExtras string  `yaml:"subscriber_extras" jsonschema:"title=订阅附加,description=资源名，补充订阅账号的块,section=prompt,order=32"`
	extras           *extras // 资源解析好的（SetResources 填）
	// 下面三样空着用资源 subscriber_extras 里的原文，写了就用写的（extras.go）。
	ExtraToolsCLI  string  `yaml:"extra_tools_cli" jsonschema:"title=交互式补充工具,description=工具定义的 JSON 数组,original,section=body,order=90"`
	ExtraToolsSDK  string  `yaml:"extra_tools_sdk" jsonschema:"title=-p 补充工具,description=工具定义的 JSON 数组,original,section=body,order=91"`
	UserEmailBlock string  `yaml:"user_email_block" jsonschema:"title=邮箱提示块,description={email} 换成账号邮箱,original,section=prompt,order=34"`
	own            *extras // 上面三样解析好的（Validate 填）
	// AutoProbeAfter 是自动补发额度探测的间隔。0 表示关闭；默认值由 official.yaml 提供。
	AutoProbeAfter int `yaml:"auto_probe_after" jsonschema:"title=自动查询额度,description=查询间隔，0 表示关闭,unit=秒,section=quota,order=10"` // 秒
	// 下面是装成 claude -p 时用的值（客户端不是 Claude Code 时；是 Claude Code 时照客户端送来的）。
	Betas          []string `yaml:"betas" jsonschema:"title=beta 头,description=模拟 claude -p 时发送,section=body,order=20"`              // claude -p 指向本机时发的 anthropic-beta（主请求再补 first_party_betas）
	Identity       string   `yaml:"identity" jsonschema:"title=身份句,description=模拟 claude -p 时使用,section=identity,order=40"`          // system[1] 的身份句
	OS             string   `yaml:"os" jsonschema:"title=系统,description=X-Stainless-OS 头,section=header,order=54"`                   // X-Stainless-OS
	Arch           string   `yaml:"arch" jsonschema:"title=架构,description=X-Stainless-Arch 头,section=header,order=55"`               // X-Stainless-Arch
	RuntimeVersion string   `yaml:"runtime_version" jsonschema:"title=运行时版本,description=X-Stainless 的运行时版本,section=header,order=56"` // X-Stainless-Runtime-Version
	PackageVersion string   `yaml:"package_version" jsonschema:"title=SDK 版本,description=X-Stainless 的包版本,section=header,order=57"`  // X-Stainless-Package-Version
	// UserAgent 是装成 claude -p 时的 User-Agent，{version} 换成 client_version（样本 p-unset）。
	UserAgent string `yaml:"user_agent" jsonschema:"title=UA 模板,description=模拟 claude -p 时使用,section=header,order=40"`
	// CLIUserAgent 是交互式 Claude Code 的 User-Agent：装成交互式发的额度探测、查额度、用卡用它（样本 tui-unset/two-turn/009）。
	CLIUserAgent string `yaml:"cli_user_agent" jsonschema:"title=交互式 UA,description=额度和重置卡请求使用,section=header,order=42"`
	// StainlessTimeout 是装成 claude -p 时 X-Stainless-Timeout 的值（数 token 不发）。
	StainlessTimeout string `yaml:"stainless_timeout" jsonschema:"title=超时头,description=超时头的值,section=header,order=52"`
	// SynthHeaders 是装成 claude -p 时不随版本变的头（样本 p-unset 的头）：头名 → 值。位置照 header_order。
	SynthHeaders map[string]string `yaml:"synth_headers" jsonschema:"title=模拟固定头,description=模拟 claude -p 时发送,keytitle=名称,valuetitle=值,section=header,order=50"`
	// CountBetas 是装成 claude -p 时数 token 的 anthropic-beta（样本 tui-unset/two-turn/029）。
	CountBetas []string `yaml:"count_betas" jsonschema:"title=计数 beta,description=模拟时 Token 计数发送,section=body,order=26"`
	// HeaderOrder 是 Claude Code 发 /v1/messages 的头，照官方的顺序和大小写（样本 p-unset/plain/027 的 .req.headers、
	// conn.json 的 h1_blocks）。数 token 是同一套的子集（样本 tui-unset/two-turn/029）。
	HeaderOrder []string `yaml:"header_order" jsonschema:"title=请求头顺序,description=按此顺序发送请求头,section=header,order=30,ordered"`
	// RequestClass、FirstPartyClass 是各种请求 x-claude-code-request-class、x-claude-1p-request-class 的值（源码 M1l、L1l）：
	// 种类 → 值。种类（main、subagent、summary、quota、title、followup）是网关自己分的，键不能改。
	RequestClass    map[string]string `yaml:"request_class" jsonschema:"title=请求类别,description=各类请求的类别头,keytitle=种类,valuetitle=值,section=header,order=70"`
	FirstPartyClass map[string]string `yaml:"first_party_class" jsonschema:"title=1P 请求类别,description=各类请求的 1P 类别头,keytitle=种类,valuetitle=值,section=header,order=72"`
	// BillingPrefix 是 system[0] 计费块的开头（认 Claude Code 的请求、写计费块都用它）。
	BillingPrefix string `yaml:"billing_prefix" jsonschema:"title=计费块开头,description=system 第一块的前缀,section=body,order=30"`
	// CCHSeed 是 cch 散列（xxHash64）的种子，16 位十六进制（cch.go）。
	CCHSeed string `yaml:"cch_seed" jsonschema:"title=cch 种子,description=16 位十六进制,section=body,order=32"`
	// AdvisorType 是 advisor 服务端工具的 type。
	AdvisorType string `yaml:"advisor_type" jsonschema:"title=advisor 类型,description=advisor 工具的 type,section=body,order=42"`
	// AdvisorModel 是 advisor 服务端工具的 model 字段（空时用请求的模型）。
	AdvisorModel string `yaml:"advisor_model" jsonschema:"title=advisor 模型,description=advisor 工具的 model,section=body,order=43"`
	// OAuthBeta 是订阅号的 anthropic-beta 一定带的值；ClaudeCodeBeta 是它通常跟在后面的值（补 OAuthBeta 时插在它后面；换了模型的
	// 辅助请求去掉它）。
	OAuthBeta      string `yaml:"oauth_beta" jsonschema:"title=授权 beta,description=订阅账号必带的 beta,section=body,order=28"`
	ClaudeCodeBeta string `yaml:"claude_code_beta" jsonschema:"title=CC beta,description=授权 beta 排在它后面,section=body,order=29"`
	// CLIPrefix 是认出 Claude Code 的 User-Agent 前缀（数 token 没有计费块，按头认）。
	CLIPrefix string `yaml:"cli_ua_prefix" jsonschema:"title=识别 UA 前缀,description=按此前缀识别 Claude Code,section=header,order=44"`
	// 查额度、用卡（credits.go）：路径接在地址后面，reset_path 的 {org} 换成组织编号；两个请求的头照 axios。
	UsagePath       string `yaml:"usage_path" jsonschema:"title=额度路径,description=查询额度的路径,section=quota,order=20"`
	ResetPath       string `yaml:"reset_path" jsonschema:"title=重置路径,description=使用重置卡的路径,section=quota,order=22"`
	CardProgram     string `yaml:"card_program" jsonschema:"title=重置卡计划,description=请求体的 program,section=quota,order=24"`
	AccountAccept   string `yaml:"account_accept" jsonschema:"title=额度请求 Accept,description=查额度和用卡的 Accept,section=quota,order=26"`
	AccountEncoding string `yaml:"account_accept_encoding" jsonschema:"title=额度请求压缩,description=查额度和用卡时的压缩方式,section=quota,order=28"`
}

// classKinds 是网关分的请求种类（reqClass.kind）：request_class、first_party_class 要每种都写。
var classKinds = []string{"main", "subagent", "summary", "quota", "title", "followup"}

// 号自己的身份（业务包放进凭据的 Attrs，转换器在 Attempt.NodeAttrs 里看到；11-24 用户定）：metadata.user_id 里的这两项
// 换成上游号的，不用客户端送来的。没有时照客户端的。
const (
	AttrDeviceID    = "device_id"    // 64 位十六进制
	AttrAccountUUID = "account_uuid" // 账号编号（UUID）
	AttrEmail       = "email"        // 账号的邮箱：给 key 登录的客户端补 userEmail 块（extras.go）
)

// 第一方才有、指向本机时 Claude Code 不发的头：网关按请求算。
const (
	hDispatch  = "anthropic-dispatch-id"
	h1PClass   = "x-claude-1p-request-class"
	hToolTime  = "x-claude-code-prev-tool-durations"
	hPromptID  = "x-claude-code-prompt-id"
	hClass     = "x-claude-code-request-class"
	hToolsUsed = "x-claude-code-sandy-plover"
	hClientReq = "x-client-request-id"
)

// 请求的种类：两个头（x-claude-code-request-class、x-claude-1p-request-class）的值在选项 claude_code.request_class、
// first_party_class（源码 M1l、L1l）。本机形状里没有这两个头，应用层认出类别交给转换器（classOf）。
// 两种头的值相同的也分开（例：额度探测、起标题都是 auxiliary/summary-extraction）。
type reqClass struct {
	kind string
}

var (
	classMain     = reqClass{"main"}
	classSubagent = reqClass{"subagent"} // 推断：子代理（billing 有 cc_is_subagent）。没有样本
	classSummary  = reqClass{"summary"}
	classQuota    = reqClass{"quota"}
	classTitle    = reqClass{"title"}
	classFollowup = reqClass{"followup"}
)

// classCount 是数 token 的请求种类（只有 x-claude-code-request-class）。
const classCount = "count"

// ccBuild 是一次组装的状态。
type ccBuild struct {
	o      *SubOptions
	a      *Attempt
	client convert.Header
	body   *jsonv.Node

	billing  billingFields
	cloaked  bool // 客户端不是 Claude Code：装成了 claude -p
	class    reqClass
	stream   bool
	session  string // 会话号（X-Claude-Code-Session-Id，没有时按会话值算）
	promptID string // 主请求才有
	toolsHdr string // x-claude-code-sandy-plover
	cached   bool   // 请求体里有缓存标记（extended-cache-ttl beta 跟着它）
	thread   threadPlan
}

// Attempt 是 convert.Attempt 的别名（本文件少写包名）。
type Attempt = convert.Attempt

// billingFields 是 billing 块里的各项，照源码 eta() 的顺序。
type billingFields struct {
	version, entrypoint, workload string
	subagent                      bool
	rest                          []string // 认不出的项（“k=v”），照原样排在最后
}

// parseBilling 读 billing 块的文字："x-anthropic-billing-header: cc_version=…; cc_entrypoint=…; …"。
func parseBilling(s, head string) (billingFields, bool) {
	if !strings.HasPrefix(s, head) {
		return billingFields{}, false
	}
	var f billingFields
	for _, part := range strings.Split(s[len(head):], ";") {
		part = strings.TrimSpace(part)
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			continue
		}
		switch k {
		case "cc_version":
			f.version = v
		case "cc_entrypoint":
			f.entrypoint = v
		case "cc_workload":
			f.workload = v
		case "cc_is_subagent":
			f.subagent = v == "true"
		case "cch", "cc_prev_req", "cc_prompt_id", "cc_turn_origin", "cc_prompt_index", "cc_turn_index":
			// 第一方才有的项：网关自己算（客户端指向本机时本来就不发）
		default:
			f.rest = append(f.rest, part)
		}
	}
	return f, f.version != ""
}

// interactive 报告客户端是交互式 Claude Code（cc_entrypoint=cli）。
func (f billingFields) interactive() bool { return f.entrypoint == "cli" }

// turnOrigin 是 cc_turn_origin：交互式 human，别的（sdk-cli、sdk-ts 等）sdk。
// 官方还有 task_notification、scheduled、peer 等来源（源码 turnOrigin===…），本机形状里看不出，按模式取（推断）。
func (f billingFields) turnOrigin() string {
	if f.interactive() {
		return "human"
	}
	return "sdk"
}

// text 写 billing 块（源码 eta() 的顺序）。cch 先写 00000，请求体写好后 signCCH 换成散列。
func (f billingFields) text(b *ccBuild, prevReq string, turn turnPos) string {
	var s strings.Builder
	s.WriteString(b.o.ClaudeCode.BillingPrefix + " cc_version=" + f.version + "; cc_entrypoint=" + f.entrypoint + "; cch=00000;")
	if f.workload != "" {
		s.WriteString(" cc_workload=" + f.workload + ";")
	}
	if f.subagent {
		s.WriteString(" cc_is_subagent=true;")
	}
	if prevReq != "" {
		s.WriteString(" cc_prev_req=" + prevReq + ";")
	}
	if b.promptID != "" {
		s.WriteString(" cc_prompt_id=" + b.promptID + "; cc_turn_origin=" + f.turnOrigin() + ";")
		if turn.ok {
			s.WriteString(" cc_prompt_index=" + strconv.Itoa(turn.prompt) + "; cc_turn_index=" + strconv.Itoa(turn.turn) + ";")
		}
	}
	for _, r := range f.rest {
		s.WriteString(" " + r + ";")
	}
	return s.String()
}

// turnPos 是 cc_prompt_index、cc_turn_index（源码 jSo()）：turn 是这是第几个用户回合（从 1 起，工具结果不算新回合），
// prompt 是其中人发起的有几个（交互式每个回合都是 human，等于 turn；claude -p 是 sdk，一直是 0）。
// 网关不记会话也能从完整历史数出来。
type turnPos struct {
	prompt, turn int
	ok           bool
}

// countTurns 数历史里的用户回合：内容不全是工具结果的 user 消息。
func countTurns(msgs *jsonv.Node, interactive bool) turnPos {
	n := 0
	for i := range msgs.Len() {
		m := msgs.Index(i)
		if str(m.Get("role")) == "user" && !onlyToolResults(m.Get("content")) {
			n++
		}
	}
	if n == 0 {
		return turnPos{}
	}
	p := 0
	if interactive {
		p = n
	}
	return turnPos{prompt: p, turn: n, ok: true}
}

func onlyToolResults(c *jsonv.Node) bool {
	if c == nil || c.Kind() != jsonv.KindArray || c.Len() == 0 {
		return false
	}
	for i := range c.Len() {
		if str(c.Index(i).Get("type")) != "tool_result" {
			return false
		}
	}
	return true
}

func str(n *jsonv.Node) string {
	if n == nil || n.Kind() != jsonv.KindString {
		return ""
	}
	return n.Str()
}

// classOf 是应用层认的类别（convert.Attempt.Class，llm.Class*；规则在 llm.Classify）的官方写法。空串、认不出的按主请求。
// 转换器只管按类别组装，不自己认（11-24 用户定）。
func classOf(c string) reqClass {
	switch c {
	case llm.ClassQuotaProbe:
		return classQuota
	case llm.ClassTitle:
		return classTitle
	case llm.ClassSummary:
		return classSummary
	case llm.ClassFollowup:
		return classFollowup
	case llm.ClassSubagent:
		return classSubagent
	}
	return classMain
}

// toolsUsed 是 x-claude-code-sandy-plover：这段对话里用过的工具名，按第一次用的先后，JSON 数组 [{"name":"Bash"}]
// （源码 OEs()；官方记在会话里，网关从历史里的 tool_use 数）。mcp__ 开头的加 "mcp":true（源码 h===!0&&{mcp:h}，推断）。
// 官方还把几种内置工具排到最后、有 64 个和 7168 字节的上限，这里只照上限截（排序没核实，样本里只有一个工具）。
func toolsUsed(msgs *jsonv.Node) string {
	seen := map[string]bool{}
	var b []byte
	b = append(b, '[')
	n := 0
	for i := range msgs.Len() {
		m := msgs.Index(i)
		if str(m.Get("role")) != "assistant" {
			continue
		}
		c := m.Get("content")
		if c == nil || c.Kind() != jsonv.KindArray {
			continue
		}
		for j := range c.Len() {
			blk := c.Index(j)
			name := str(blk.Get("name"))
			if str(blk.Get("type")) != "tool_use" || name == "" || seen[name] || len(name) > 256 {
				continue
			}
			seen[name] = true
			item := jsonw.AppendQuoted([]byte(`{"name":`), name)
			if strings.HasPrefix(name, "mcp__") {
				item = append(item, `,"mcp":true`...)
			}
			item = append(item, '}')
			if n == 64 || len(b)+len(item)+2 > 7168 {
				break
			}
			if n > 0 {
				b = append(b, ',')
			}
			b = append(b, item...)
			n++
		}
	}
	return string(append(b, ']'))
}

// uuidV4 按 parts 的 sha256 算一个 UUIDv4 形状的值（官方是随机的；转换器不取随机数，按会话值和请求编号算）。
func uuidV4(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	var b [16]byte
	copy(b[:], h.Sum(nil))
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	x := hex.EncodeToString(b[:])
	return x[0:8] + "-" + x[8:12] + "-" + x[12:16] + "-" + x[16:20] + "-" + x[20:]
}

// sessionOf 是会话号：客户端的 X-Claude-Code-Session-Id；没有时按会话值（粘性键 + 节点）算一个 UUID 形状的值。
func sessionOf(client convert.Header, a *Attempt) string {
	if v := client.Get("X-Claude-Code-Session-Id"); v != "" {
		return v
	}
	key := session.Upstream(session.Key(a.Caller, a.ClientFormat, a.StickyKey), a.Node)
	if key == "" {
		key = a.RequestID
	}
	return uuidV4("session", key)
}

// firstPartyBetas 是这个请求要补回的第一方 beta（FirstPartyBetas 里的哪几个）。按样本推的规则（推断，源码里每个 beta 有自己的条件）：
//   - prompt-caching-scope-2026-01-05：对话请求都有（tui-unset/two-turn/009 的 Haiku 4.5 摘要也有）；
//   - mid-conversation-system-clear-at-2026-08-21、cache-diagnosis-2026-04-07：有系统提示的（022 有，009 没有）；
//   - thinking-binding-controls-2026-08-01：有思考参数的（主请求、下一句建议有，Haiku 摘要没有）；
//   - message-threads-2026-08-12：主请求、下一句建议（2.1.358 实测直连官方的主请求发这个版本；子代理推断同主请求）；
//   - claude-code-side-query-2026-09-29：起标题（tui-unset/two-turn/022 有，本机 L002 没有）；
//   - server-side-fallback-2026-07-01：下一句建议（tui-unset/tool/025 有，本机 L006 没有；fallback-credit 本机也有）；
//   - inline-tools-2026-09-15、advisor-tool-2026-03-01：额度探测以外都有（指向本机不发；用 key 登录的客户端也不发，样本
//     p-local-key、tui-local-key）；
//   - tool-provenance-2026-10-26：claude -p（sdk-cli）有（p-unset 样本），交互式（cli）不发（tui-unset 样本）；指向本机、
//     用 key 登录也不发；
//   - extended-cache-ttl-2025-04-11：请求体有缓存标记的（官方样本有标记的都有、标记都写 ttl 1h；起标题、额度探测没有标记也没有它）。
//
// 数 token 一个都不补（样本 029–043 没有）。不认识的第一方 beta 补给主请求、子代理、下一句建议。
func (b *ccBuild) firstPartyBetas(count bool) []string {
	if count {
		return nil
	}
	var out []string
	for _, x := range b.o.ClaudeCode.FirstPartyBetas {
		var ok bool
		switch {
		case strings.HasPrefix(x, "prompt-caching-scope-"):
			ok = true
		case strings.HasPrefix(x, "mid-conversation-system-clear-at-"), strings.HasPrefix(x, "cache-diagnosis-"):
			ok = b.body != nil && b.body.Get("system") != nil
		case strings.HasPrefix(x, "thinking-binding-controls-"):
			ok = b.body != nil && b.body.Get("thinking") != nil
		case strings.HasPrefix(x, "claude-code-side-query-"):
			ok = b.class == classTitle
		case strings.HasPrefix(x, "server-side-fallback-"):
			ok = b.class == classFollowup
		case strings.HasPrefix(x, "tool-provenance-"):
			ok = b.class != classQuota && b.billing.entrypoint == epSDK
		case strings.HasPrefix(x, "inline-tools-"), strings.HasPrefix(x, "advisor-tool-"):
			ok = b.class != classQuota
		case strings.HasPrefix(x, "extended-cache-ttl-"):
			ok = b.cached
		default:
			ok = b.class == classMain || b.class == classSubagent || b.class == classFollowup
		}
		if ok {
			out = append(out, x)
		}
	}
	return out
}

// betas 是 anthropic-beta：客户端的值照用，补回 add 里缺的第一方 beta，每个补的放在 BetaOrder 里它前面最近的、已有的值后面；
// 前面一个都没有时放最前。
func betas(v string, add []string, cc *CCValues) string {
	if len(add) == 0 {
		return v
	}
	parts := splitBetas(v)
	for _, b := range add {
		if contains(parts, b) {
			continue
		}
		at := 0
		for i, ob := range cc.BetaOrder {
			if ob == b {
				for _, prev := range cc.BetaOrder[:i] {
					if k := index(parts, prev); k >= 0 && k+1 > at {
						at = k + 1
					}
				}
				break
			}
		}
		parts = append(parts[:at], append([]string{b}, parts[at:]...)...)
	}
	return strings.Join(parts, ",")
}

func splitBetas(v string) []string {
	var out []string
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func contains(s []string, v string) bool { return index(s, v) >= 0 }

func index(s []string, v string) int {
	for i, x := range s {
		if x == v {
			return i
		}
	}
	return -1
}

// headers 照 officialHeaders 的顺序写请求头。客户端是 Claude Code 时普通头照它送来的（送了才写）；装成 claude -p 时按选项写。
// count 为真时是数 token（源码同一个客户端：没有 X-Stainless-Timeout 以外照客户端；网关补 x-claude-code-request-class、
// x-client-request-id）。客户端别的要转的头（forwarded）排在 x-client-request-id 后面；headers 选项最后改。
func (b *ccBuild) headers(count bool) convert.Header {
	o := b.o
	out := make(convert.Header, 0, len(o.ClaudeCode.HeaderOrder)+4)
	for _, name := range o.ClaudeCode.HeaderOrder {
		if f, ok := b.fixedField(name); ok {
			out = append(out, f)
			continue
		}
		if v, ok := b.computed(name, count); ok {
			if v != "" {
				out = append(out, convert.Field{Name: name, Value: v})
			}
			if name == hClientReq && !b.cloaked {
				out = b.extras(out)
			}
			continue
		}
		v, ok := b.clientValue(name, count)
		switch {
		case name == "anthropic-beta" && (ok || !o.ReplaceHeaders):
			out = append(out, convert.Field{Name: name, Value: b.betaValue(v, count)})
		case ok && (!o.ReplaceHeaders || !b.cloaked):
			out = append(out, convert.Field{Name: name, Value: v})
		}
	}
	out = o.Apply(o.Pass(out, b.client))
	// 订阅号的 anthropic-beta 一定带 oauth-2025-04-20（两家都这样做；headers 选项删了它也补回，以前的行为）
	return opt.Set(out, "anthropic-beta", o.ClaudeCode.withOAuthBeta(out.Get("anthropic-beta")))
}

// betaValue 是 anthropic-beta：额度探测照 quota_betas；别的是客户端的值（v）补回 oauth 值和第一方的 beta，换了模型的辅助请求
// 去掉 claude-code-20250219。
func (b *ccBuild) betaValue(v string, count bool) string {
	cc := &b.o.ClaudeCode
	if b.class == classQuota && len(cc.QuotaBetas) > 0 {
		return strings.Join(cc.QuotaBetas, ",")
	}
	v = betas(cc.withOAuthBeta(v), b.firstPartyBetas(count), cc)
	if b.auxModel() != "" {
		v = strings.Join(slices.DeleteFunc(splitBetas(v), func(x string) bool { return x == cc.ClaudeCodeBeta }), ",")
	}
	return v
}

// fixedField 是转换器自己写的头：Accept、Content-Type、凭据槽、传输占位、Accept-Encoding。
func (b *ccBuild) fixedField(name string) (convert.Field, bool) {
	switch name {
	case "Accept", "Content-Type":
		return convert.Field{Name: name, Value: "application/json"}, true
	case "Authorization":
		return convert.Field{Name: name, Slot: convert.SlotRequired}, true
	case "Connection", "Host", "Content-Length":
		return convert.Field{Name: name, Slot: convert.SlotTransport}, true
	case "Accept-Encoding":
		return convert.Field{Name: name, Value: b.o.ClaudeCode.AcceptEncoding}, true
	}
	return convert.Field{}, false
}

// computed 是网关按请求算的第一方头（Claude Code 指向本机时不发的）。第二个返回值说 name 是不是这种头；值为空时不写。
func (b *ccBuild) computed(name string, count bool) (string, bool) {
	cc := &b.o.ClaudeCode
	switch name {
	case hDispatch:
		return when(!count && b.stream, cc.DispatchID), true
	case h1PClass:
		return when(!count, cc.FirstPartyClass[b.class.kind]), true
	case hToolTime:
		return when(!count, b.thread.toolTime), true
	case hPromptID:
		return when(!count, b.promptID), true
	case hClass:
		if count {
			return cc.RequestClass[classCount], true
		}
		return cc.RequestClass[b.class.kind], true
	case hToolsUsed:
		return when(!count, b.toolsHdr), true
	case hClientReq:
		return uuidV4("client-request", b.a.RequestID, strconv.Itoa(b.a.N)), true
	}
	return "", false
}

func when(ok bool, v string) string {
	if ok {
		return v
	}
	return ""
}

// clientValue 是客户端的头的值：客户端是 Claude Code 时照它送来的（送了才写）；装成 claude -p 时按选项写（synth）。
func (b *ccBuild) clientValue(name string, count bool) (string, bool) {
	if b.cloaked {
		return b.synth(name, count)
	}
	return b.client.Get(name), b.client.Has(name)
}

// extras 把客户端别的要转的头（forwarded，例：交互式的 anthropic-usage-limit）插进 out。官方的头（Connection 以前的）是按名字的
// 字节序排的（大写开头的在前：Accept … X-Stainless-Timeout，再是小写的 anthropic-beta … x-client-request-id；样本
// tui-unset/tool/023 的 anthropic-usage-limit 就排在 anthropic-dispatch-id 和 anthropic-version 中间），这些头照样写成小写、
// 按字节序插进去。
func (b *ccBuild) extras(out convert.Header) convert.Header {
	for i, f := range b.client {
		if !b.o.forwarded(f.Name) || b.isOfficial(f.Name) || b.client[:i].Has(f.Name) {
			continue
		}
		for _, g := range b.client[i:] {
			if strings.EqualFold(g.Name, f.Name) {
				out = append(out, convert.Field{Name: strings.ToLower(g.Name), Value: g.Value})
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// auxModel 是这个请求要换成的模型（额度探测、起标题，见 CCValues.QuotaModel）；不换时空串。换了模型的请求不带
// claude-code-20250219 beta（样本 tui-unset/*/009、022 没有，本机 L001、L002 有）。
func (b *ccBuild) auxModel() string {
	switch b.class {
	case classQuota:
		return b.o.ClaudeCode.QuotaModel
	case classTitle:
		return b.o.ClaudeCode.TitleModel
	}
	return ""
}

func (b *ccBuild) isOfficial(name string) bool {
	for _, n := range b.o.ClaudeCode.HeaderOrder {
		if strings.EqualFold(n, name) {
			return true
		}
	}
	return false
}

// synth 是装成 claude -p 时各头的值（照样本 p-unset 的头；版本、平台在选项里）。
func (b *ccBuild) synth(name string, count bool) (string, bool) {
	cc := &b.o.ClaudeCode
	switch name {
	case "User-Agent":
		if b.class == classQuota {
			return fillVersion(cc.CLIUserAgent, b.o.ClientVersion), true // 额度探测只有交互式发
		}
		return fillVersion(cc.UserAgent, b.o.ClientVersion), true
	case "X-Claude-Code-Session-Id":
		return b.session, true
	case "X-Stainless-Arch":
		return cc.Arch, true
	case "X-Stainless-OS":
		return cc.OS, true
	case "X-Stainless-Package-Version":
		return cc.PackageVersion, true
	case "X-Stainless-Runtime-Version":
		return cc.RuntimeVersion, true
	case "X-Stainless-Timeout":
		return cc.StainlessTimeout, !count
	case "anthropic-beta":
		return b.synthBetas(count), true
	}
	v, ok := cc.SynthHeaders[name] // 不随版本变的头（样本 p-unset 的头），选项 claude_code.synth_headers
	return v, ok
}

// synthBetas 是装成 claude -p 时的 anthropic-beta：选项 claude_code.betas，客户端要的别的功能（例 context-1m-2025-08-07）
// 排在后面；数 token 照样本 tui-unset/two-turn/029 的那一串。
func (b *ccBuild) synthBetas(count bool) string {
	if count {
		return strings.Join(b.o.ClaudeCode.CountBetas, ",")
	}
	out := append([]string(nil), b.o.ClaudeCode.Betas...)
	for _, x := range splitBetas(b.client.Get("Anthropic-Beta")) {
		if !contains(out, x) {
			out = append(out, x)
		}
	}
	return strings.Join(out, ",")
}

// ---- 请求体 ----

// splitSystem 把本机形状的 system 拆回官方的样子（源码 VWi()）：
// 本机形状是 [billing, 身份句（带 cache_control）, 共享段 + "\n\n" + 会话段（带 cache_control）]；
// 官方是 [billing, 身份句（不带 cache_control）, 共享段（cache_control 加 scope: global）, 会话段（cache_control 照原样）]。
// 拆分点按 billing 的 cc_entrypoint 取；找不到拆分的位置（哈希对不上）时原样返回：官方没有边界标记时也是这个样子
// （源码 tengu_sysprompt_missing_boundary_marker）。
func splitSystem(sys *jsonv.Node, cc *CCValues, entrypoint string) *jsonv.Node {
	if sys == nil || sys.Kind() != jsonv.KindArray || sys.Len() < 3 {
		return sys
	}
	last := sys.Len() - 1
	blk := sys.Index(last)
	text := str(blk.Get("text"))
	at := splitAt(text, cc.SystemSplit[entrypoint])
	if at < 0 && entrypoint == "sdk-cli" {
		// 2.1.358 新模型的 claude -p 会话段开头和交互式共用（同一哈希）；按 sdk-cli 没找到时试 cli 的。
		at = splitAt(text, cc.SystemSplit["cli"])
	}
	if at < 0 || blk.Get("cache_control") == nil {
		return sys
	}
	cache := blk.Get("cache_control")
	global := cache.SetKey("scope", jsonv.NewString("global"))
	first := blk.SetKey("text", jsonv.NewString(text[:at])).SetKey("cache_control", global)
	second := blk.SetKey("text", jsonv.NewString(text[at+2:]))
	vals := make([]*jsonv.Node, 0, sys.Len()+1)
	vals = append(vals, sys.Index(0))
	for i := 1; i < last; i++ {
		vals = append(vals, sys.Index(i).DelKey("cache_control"))
	}
	vals = append(vals, first, second)
	return jsonv.NewArray(vals)
}

// splitAt 找 text 里的空行 "\n\n"，它后面 32 字节的 sha256 是 want：返回空行的位置；没有时 -1。
func splitAt(text, want string) int {
	for i := 0; ; {
		k := strings.Index(text[i:], "\n\n")
		if k < 0 {
			return -1
		}
		at := i + k
		if rest := text[at+2:]; len(rest) >= 32 {
			sum := sha256.Sum256([]byte(rest[:32]))
			if strings.EqualFold(hex.EncodeToString(sum[:]), want) {
				return at
			}
		}
		i = at + 1
	}
}

// eager 给自定义工具（有 input_schema、没有 type、没有 defer_loading）加 eager_input_streaming: true（样本里官方的主请求
// 都这样；源码按模型和提供方定，第一方的新模型都开，推断）；advisor 为真时最后加 advisor 服务端工具
// {"type":<advisor：选项 claude_code.advisor_type，官方 advisor_20260301>,"name":"advisor","model":<advisor_model，没写用请求的模型>,
// "defer_loading":true}（2.1.358 实测主模型 sonnet-5-6、opus-5-6 都写 claude-opus-5-6）。advisor 为空时不加。
func eager(tools *jsonv.Node, model string, advisor string) *jsonv.Node {
	if tools == nil || tools.Kind() != jsonv.KindArray {
		return tools
	}
	vals := make([]*jsonv.Node, 0, tools.Len()+1)
	has := false
	for i := range tools.Len() {
		t := tools.Index(i)
		if str(t.Get("name")) == "advisor" {
			has = true
		}
		if t.Kind() == jsonv.KindObject && t.Get("input_schema") != nil && t.Get("type") == nil && t.Get("defer_loading") == nil &&
			t.Get("eager_input_streaming") == nil {
			t = t.SetKey("eager_input_streaming", jsonv.NewBool(true))
		}
		vals = append(vals, t)
	}
	if advisor != "" && !has && tools.Len() > 0 {
		vals = append(vals, jsonv.NewObject([]string{"type", "name", "model", "defer_loading"},
			[]*jsonv.Node{jsonv.NewString(advisor), jsonv.NewString("advisor"), jsonv.NewString(model), jsonv.NewBool(true)}))
	}
	return jsonv.NewArray(vals)
}

// withKeys 按 body 的键顺序写，set 里的键换成新值（值为 nil 的删掉）；add 里的键插在 before 这个键前面（没有就加在最后），
// 按 add 的顺序。
func withKeys(body *jsonv.Node, set map[string]*jsonv.Node, add []string, addVals map[string]*jsonv.Node, before string) *jsonv.Node {
	keys := make([]string, 0, body.Len()+len(add))
	vals := make([]*jsonv.Node, 0, body.Len()+len(add))
	put := func() {
		for _, k := range add {
			keys, vals = append(keys, k), append(vals, addVals[k])
		}
		add = nil
	}
	for i := range body.Len() {
		k := body.Key(i)
		if k == before {
			put()
		}
		v := body.Index(i)
		if nv, ok := set[k]; ok {
			if nv == nil {
				continue
			}
			v = nv
		}
		keys, vals = append(keys, k), append(vals, v)
	}
	put()
	return jsonv.NewObject(keys, vals)
}

// cchAt 是请求体里 billing 块 "cch=" 后面 5 位的位置（signCCH 用）；没有时 -1。
func cchAt(body []byte, head string) int {
	i := bytes.Index(body, []byte(head))
	if i < 0 {
		return -1
	}
	k := bytes.Index(body[i:min(len(body), i+4096)], []byte(" cch=00000;"))
	if k < 0 {
		return -1
	}
	return i + k + 5
}

// noSpace 去掉空白（官方比回答时把文字里的空白都去掉，源码 hro()）。
func noSpace(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, s)
}
