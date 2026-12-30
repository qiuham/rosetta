// Package reg 是平台、上游转换器、客户端的静态登记约定。三样都编进程序，没有运行时安装。
//
//   - 平台（reg.Platform）：上游服务商，例 anthropic、openai、google、deepseek。账号属于一个平台。
//   - 上游转换器（reg.Upstream）：平台的一种连法。同一个平台按认证方式和格式分几条，例 anthropic-sub（oauth）、
//     anthropic-key（apikey）；deepseek-claude、deepseek-chat、deepseek-responses（号上选格式）。
//   - 客户端（reg.Client）：一种 CLI 的接法，例 claude_code、codex_cli、antigravity_cli。登记名就是客户端 ID，请求记录、配置段都用它。
//
// 登记写成 conv/* 包里导出的包级变量，值是字面量：
//
//	var OpenAI = reg.Platform{Name: "openai", Title: "OpenAI", Client: "codex_cli", Order: -20, Icon: …, Color: "#10b981"}
//
//	var Codex = reg.Upstream[Options]{
//		Name:      Name,        // 实现名（快照里节点的 Converter），全程序不许重复
//		Converter: Converter{}, // 实现 convert.Upstream[ir.Request, ir.Event]
//		Defaults:  Defaults,    // 第 1 层默认值：func() 选项结构
//		Platform:  "openai",    // 属于哪个平台
//		Executor:  "openai",    // 号的凭据、模型清单归哪种执行器；同一个平台的要相同
//		Auth:      reg.OAuth,
//		Fixed:     fixed,       // 它自己写的固定头：配置的 headers、pass_headers、账号的头里写了就报错
//		BaseURL:   "https://chatgpt.com/backend-api/codex", // 号和平台设置都没写地址时用的地址
//		Probe:     []string{llm.ClassCardQuery, llm.ClassQuotaQuery}, // “查询额度”按先后发的请求类别
//		ResetCard: true,        // 能用重置卡（llm.ClassCardUse）
//	}
//
// 平台收哪些认证方式、格式、默认地址不另写，从它的转换器汇总；上游格式取 Converter.Format()；模拟的客户端版本号就是
// Defaults 里的 client_version。协议通用的转换器在 rosetta/sdk/format/*，平台登记它们、只写自己的默认值。
//
// 登记表在编译前生成，不用 init() 注册：go run ./cmd/convgen 扫 conv/*，查约定（必填项、常量名、重名、转换器的平台登记了没有），
// 写 app/registry_gen.go。类型对不对由编译器查。
package reg

import (
	"encoding/json"

	"rosetta/sdk/convert"
	"rosetta/sdk/cred"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/opt"
)

// 认证方式（值就是 cred.Auth 的）。
const (
	OAuth  = string(cred.AuthOAuth)  // 登录得到的令牌，会过期、要刷新
	APIKey = string(cred.AuthAPIKey) // 固定的 api key，不刷新
)

// Upstream 是一个上游转换器的登记。O 是它的选项结构。必填 Name、Converter、Defaults、Platform、Executor、Auth。
type Upstream[O any] struct {
	Name      string
	Converter convert.Upstream[ir.Request, ir.Event]
	Defaults  func() O
	Platform  string
	Executor  string
	Auth      string
	Fixed     []string
	HTTP1     bool   // 只用 HTTP/1.1 连上游（TLS 握手也只声明 http/1.1）
	BaseURL   string // 号和平台设置都没写地址时用的地址；同一个平台不同格式的可以不同（例 DeepSeek 的 Anthropic 地址带 /anthropic）
	// Probe 是“查询额度”要发的请求类别（llm.ClassPlanQuery、ClassCardQuery、ClassQuotaQuery），按先后；空表示没有查额度的请求。
	// API key 号的余额不走转换器，见 cred.BalanceReader。
	Probe []string
	// ResetCard 表示这种号有重置卡，转换器接请求类别 llm.ClassCardUse。
	ResetCard bool
}

// 凭据槽位的能力名。槽位声明的是“这个入口下这份凭据能做什么”，实际能力还要看凭据是否就绪。
const (
	CapInference         = "inference"          // 调用模型
	CapModels            = "models"             // 拉模型清单
	CapQuota             = "quota"              // 查额度窗口
	CapBalance           = "balance"            // 查账户余额
	CapPlan              = "plan"               // 查订阅套餐名
	CapSubscriptionUntil = "subscription_until" // 查订阅到期时刻
)

// 槽位 ID、授权方式和能力。
const (
	SlotAPIKey = "api_key" // 单 API Key 推理槽位的约定 ID
	SlotOAuth  = "oauth"   // 单 OAuth 推理槽位的约定 ID
	// Flow 是槽位凭据的取得方式：用户填 key、平台网页登录、额度源回调 OAuth、额度源设备码 OAuth。
	FlowAPIKey   = "apikey"
	FlowLogin    = "login"
	FlowRedirect = "redirect"
	FlowDevice   = "device"
)

// CredentialSlot 是产品预设下的一份凭据槽位。一个账号可以有多份凭据（例百炼：推理 API Key + 查询用阿里云 OAuth；
// MiniMax：推理 API Key + 查询套餐用 MiniMax OAuth），每份凭据归自己的槽位、有自己的能力边界。
// 槽位是静态声明（编进程序）；账号有没有授权、令牌是否有效是运行时事实（存在 account_credentials）。
type CredentialSlot struct {
	ID             string   // 平台内预设里唯一，用语义名（例 api_key、oauth、aliyun_oauth）
	Title          string   // 显示名，例“API Key”“阿里云 OAuth”
	Kind           string   // APIKey 或 OAuth
	Flow           string   // 凭据的取得方式：FlowAPIKey、FlowLogin、FlowRedirect、FlowDevice
	Required       bool     // 建号时必须提供（目前只有带 CapInference 的唯一推理槽位）
	Capabilities   []string // Cap* 能力名
	DefaultWindows []int    // 查到额度前网页画占位窗口用的分钟数；空表示不画
	Purpose        string   // 这份凭据干什么用，给人看的一句话
}

// APIKeySlot 是 API Key 推理槽位（slot ID api_key）。
func APIKeySlot(windows []int, caps ...string) CredentialSlot {
	return CredentialSlot{ID: SlotAPIKey, Title: "API Key", Kind: APIKey, Flow: FlowAPIKey, Required: true,
		Capabilities: caps, DefaultWindows: windows, Purpose: "模型调用和模型清单"}
}

// OAuthSlot 是平台网页登录的 OAuth 推理槽位（slot ID oauth）。
func OAuthSlot(windows []int, caps ...string) CredentialSlot {
	return CredentialSlot{ID: SlotOAuth, Title: "OAuth", Kind: OAuth, Flow: FlowLogin, Required: true,
		Capabilities: caps, DefaultWindows: windows, Purpose: "账号登录、模型调用和模型清单"}
}

// UpstreamConv 是登记表里的一项上游转换器：Upstream 去掉选项类型以后的样子，业务包只认它。
type UpstreamConv struct {
	Name      string
	Converter convert.Upstream[ir.Request, ir.Event]
	Format    llm.Format // 上游格式：Converter.Format()
	Platform  string
	Executor  string
	Auth      string
	Fixed     []string
	HTTP1     bool
	BaseURL   string
	Probe     []string
	ResetCard bool
	Version   string // 第 1 层默认值的 client_version；空表示不带版本号

	// Load 按层加载选项（opt.Load），返回选项结构的指针。
	Load func(layers ...[]byte) (any, error)
	// Schema 是选项的 JSON Schema（opt.Schema，默认值写在每个字段的 default 里）。
	Schema func() ([]byte, error)
	// Defaults 是第 1 层默认值，写成 JSON（字段名同 yaml 标签）。
	Defaults func() ([]byte, error)
}

// OfUpstream 把 Upstream 换成 UpstreamConv。生成的登记表调它。
func OfUpstream[O any](d Upstream[O]) UpstreamConv {
	e := UpstreamConv{Name: d.Name, Converter: d.Converter, Format: llm.Format(d.Converter.Format()), Platform: d.Platform, Executor: d.Executor, Auth: d.Auth,
		Fixed: d.Fixed, HTTP1: d.HTTP1, BaseURL: d.BaseURL, Probe: d.Probe, ResetCard: d.ResetCard,
		Load:     func(layers ...[]byte) (any, error) { return opt.Load(d.Defaults(), layers...) },
		Schema:   func() ([]byte, error) { return schemaOf(d.Defaults) },
		Defaults: func() ([]byte, error) { return opt.JSON(d.Defaults()) }}
	o := d.Defaults()
	if c, ok := any(&o).(interface{ CommonOptions() *llm.Common }); ok {
		e.Version = c.CommonOptions().ClientVersion
	}
	return e
}

// schemaOf 是选项的 JSON Schema（opt.Schema）；嵌了 llm.Common 的再写上错误表许用的处理方式（llm.Common.SchemaErrors）。
func schemaOf[O any](defaults func() O) ([]byte, error) {
	b, err := opt.Schema(defaults())
	if err != nil {
		return nil, err
	}
	o, err := opt.Load(defaults())
	if err != nil {
		return nil, err
	}
	c, ok := any(o).(interface{ CommonOptions() *llm.Common })
	if !ok {
		return b, nil
	}
	var s map[string]any
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, err
	}
	c.CommonOptions().SchemaErrors(s)
	return json.MarshalIndent(s, "", "  ")
}

// Platform 是一个平台的登记：网页怎么显示它，和加号时的推荐值。必填 Name、Title。
type Platform struct {
	Name  string // 平台名，号、配置段、请求记录记它；全程序不重复。小写字母开头，只用小写字母、数字、下划线
	Title string // 显示名，例 "DeepSeek"（一个短品牌名，不写 A / B）
	Order int    // 网页上的先后：数小的在前，一样的按名字
	// Icon 是图标，SVG 原文；空时网页显示显示名的第一个字。IconDark 是深色主题用的，空时也用 Icon。
	Icon     string
	IconDark string
	Color    string // 主色，#rrggbb
	// Client 是平台的转换器模拟的客户端 ID，例 "claude_code"；不模拟的（例 deepseek）不写。
	// 网页写成对应的显示名加选项 client_version 的值，例 "Claude Code 2.1.358"。
	Client string
	// UsageScope 是这个平台有多组额度时网页优先显示的那一组（例 Google 的 "Gemini Models"）；空表示显示整个号的用量。
	UsageScope string
	// StartMap 是推荐模型名映射的起点（可以不写）：加号时还没拉到模型清单，网页先按它预填（客户端发的名字 → 发给上游的名字）。
	// 拉到清单以后按清单算（catalog.Suggest）。
	StartMap map[string]string
	// Presets 是这个平台下的产品/接入入口预设（静态元数据，不是运行时第三个实体）。
	Presets []Preset
	// Quota 是订阅 API key 号的额度查询能力（可选；平台适配器实现，业务层调用）。
	Quota llm.QuotaSource
}

// Preset 是平台下的一个产品/接入入口：同一平台可能有独立的 Key、域名、账本和额度查询方式。
type Preset struct {
	ID          string            // 平台内唯一，例 "bailian_token_plan"
	Title       string            // 显示名，例 "百炼 Token Plan"
	Description string            // 一句话说明
	Modes       []PresetMode      // 允许的 (认证方式, 计费方式) 组合；第一项是默认值
	BaseURLs    map[string]string // 格式 → 默认地址（建号时写进账号，可覆盖）
	KeyPrefix   string            // 可选：UI 提示用的 Key 前缀，不做硬拦截
	Slots       []CredentialSlot  // 凭据槽位：所有槽位同构；恰好一个带 inference 能力的必需槽位
}

// PresetMode 是产品预设允许的一种认证 + 计费组合。
type PresetMode struct {
	Auth    string
	Billing llm.Billing
}

// Client 是一个客户端的登记。O 是它的选项结构，要嵌 llm.ClientCommon（地址 paths、密钥位置 key_from、模型列表地址 models_paths，
// 网关按它们拼入口）。从哪个入口进来就是哪个客户端，所以客户端之间的地址不能冲突。必填 Name、Title、Client、Defaults。
type Client[O any] struct {
	Name          string // 客户端 ID，例 "claude_code"；写法同 Platform.Name
	Title         string // 显示名，例 "Claude Code"
	Order         int    // Order、Icon、IconDark、Color 同 Platform
	Icon          string
	IconDark      string
	Color         string
	DefaultModels bool // 共享模型列表地址未识别出客户端时用这个格式
	Client        convert.Client[ir.Request, ir.Event]
	Defaults      func() O
}

// ClientConv 是登记表里的一项客户端：Client 去掉选项类型以后的样子，业务包只认它。
type ClientConv struct {
	Name          string
	Title         string
	Order         int
	Icon          string
	IconDark      string
	Color         string
	DefaultModels bool // 共享模型列表地址未识别出客户端时用这个格式
	Client        convert.Client[ir.Request, ir.Event]
	Format        llm.Format // 客户端格式：Client.Format()
	// Load 按层加载选项（opt.Load），返回选项结构的指针（ClientOptions() 取到里面的 llm.ClientCommon）。
	Load func(layers ...[]byte) (any, error)
	// Schema 是选项的 JSON Schema；Defaults 是第 1 层默认值，写成 JSON。
	Schema   func() ([]byte, error)
	Defaults func() ([]byte, error)
}

// OfClient 把 Client 换成 ClientConv。生成的登记表调它。
func OfClient[O any](d Client[O]) ClientConv {
	return ClientConv{Name: d.Name, Title: d.Title, Order: d.Order, Icon: d.Icon, IconDark: d.IconDark, Color: d.Color,
		DefaultModels: d.DefaultModels, Client: d.Client, Format: llm.Format(d.Client.Format()),
		Load:     func(layers ...[]byte) (any, error) { return opt.Load(d.Defaults(), layers...) },
		Schema:   func() ([]byte, error) { return opt.Schema(d.Defaults()) },
		Defaults: func() ([]byte, error) { return opt.JSON(d.Defaults()) }}
}
