// Package reg 是转换器的登记约定（设计稿 plan-core-sdk.md 第十一节 1C；客户端插件见 docs/plan-inbound.md）。
//
// 插件分两种，两边对称：
//   - 上游插件：一种上游号的连法（Anthropic、OpenAI、DeepSeek…），登记上游转换器 reg.Upstream；
//   - 客户端插件：一种客户端的接法（Claude Code、Codex…），登记客户端转换器 reg.Client（见 Client）。
//
// 约定：转换器包（仓库里的 conv/*，编译工作区里源码目录的 conv/*）在包级用一个导出的变量登记每个转换器，
// 上游转换器写成 reg.Upstream 的字面量：
//
//	var Codex = reg.Upstream[Options]{
//		Name:      Name,        // 实现名（快照里节点的 Converter），字符串常量；全程序不许重复
//		Converter: Converter{}, // 实现 plugin.Upstream[ir.Request, ir.Event]
//		Defaults:  Defaults,    // 第 1 层默认值：func() 选项结构
//		Plugin:    "openai",    // 它属于哪个插件（号的插件写这个名字）；插件的元数据另用 reg.Plugin 登记
//		Executor:  "openai",    // 号的凭据、模型清单归哪种执行器（业务包现有 4 种：anthropic、openai、google、deepseek）
//		Auth:      reg.OAuth,   // 它接的认证方式
//		Fixed:     fixed,       // 它自己写的固定头：配置的 headers、pass_headers、账号的头里写了就报错
//		BaseURL:   "https://chatgpt.com/backend-api/codex", // 号和插件设置都没写地址时用的地址（这个格式的）
//	}
//
// 上游插件是号的类型：同一个插件的转换器按认证方式和格式分。例：插件 anthropic 有 anthropic-sub（oauth）和 anthropic-key（apikey）；
// 插件 deepseek 有 deepseek-claude、deepseek-chat、deepseek-responses（号上选格式）。格式通用的转换器（claude、chat、responses 格式的
// Upstream）在 SDK 的 rosetta/sdk/format/*，插件登记它们、自己只写选项默认值。
// 每个插件在某个转换器包里用 reg.Plugin 字面量登记一次元数据（显示名、适用平台）：
//
//	var AnthropicPlugin = reg.Plugin{Name: "anthropic", Title: "Anthropic", Platforms: []string{"anthropic"}}
//
// 收哪些认证方式、默认地址、格式不另写，从这个插件的转换器汇总。
//
// 一个包可以登记几个转换器（共用代码只能放同一个包，例：conv/anthropic 有三个）。没登记的包（例：只有入口的 sdk/format/claude）不进登记表。
//
// 同一个插件的转换器 Executor 要相同。
//
// 必填：reg.Upstream 必填 Name、Converter、Defaults、Plugin、Executor、Auth；reg.Client 必填 Name、Client、Defaults、Plugin；reg.Plugin 必填 Name、Title、Version、Platforms。上游格式不另写，取 Converter.Format()。
// 版本号来源也不另写：Defaults 里的 client_version 就是照的官方客户端版本（选项能盖）；空的不带版本号。业务包不另查、不另写版本号（11-25）。
//
// 登记表在编译时生成，不用 init() 注册：生成器 convgen（go run ./cmd/convgen）扫 conv/*，按上面的约定检查
// （缺必填项、Name 不是字符串常量、名字重复、变量没导出、一个插件两种转换器都登记了都报错，报出哪个包哪个变量），写 app/registry_gen.go。
// 类型对不对（例：Converter 没实现 plugin.Upstream、Defaults 不是函数）由编译器查这个字面量。
package reg

import (
	"encoding/json"

	"rosetta/sdk/cred"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/opt"
	"rosetta/sdk/plugin"
)

// 认证方式（值就是 cred.Auth 的；登记表 convgen 按这两个名字认，暂时留着，以后 Upstream.Auth 改成 cred.Auth）。
const (
	OAuth  = string(cred.AuthOAuth)  // 登录得到的令牌，会过期、要刷新
	APIKey = string(cred.AuthAPIKey) // 固定的 api key，不刷新
)

// Upstream 是一个上游转换器的登记（上游插件登记它）。O 是它的选项结构。
type Upstream[O any] struct {
	Name      string
	Converter plugin.Upstream[ir.Request, ir.Event]
	Defaults  func() O
	Plugin    string
	Executor  string
	Auth      string
	Fixed     []string
	HTTP1     bool   // 只用 HTTP/1.1 连上游（TLS 握手也只声明 http/1.1）
	BaseURL   string // 号和插件设置都没写地址时用的地址；同一个插件不同格式的转换器可以不同（例 DeepSeek 的 Anthropic 地址带 /anthropic）
}

// UpstreamConv 是登记表里的一项上游转换器：Upstream 去掉选项类型以后的样子，业务包只认它。
type UpstreamConv struct {
	Name      string
	Converter plugin.Upstream[ir.Request, ir.Event]
	Format    llm.Format // 上游格式：Converter.Format()
	Plugin    string
	Executor  string
	Auth      string
	Fixed     []string
	HTTP1     bool
	BaseURL   string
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
	e := UpstreamConv{Name: d.Name, Converter: d.Converter, Format: llm.Format(d.Converter.Format()), Plugin: d.Plugin, Executor: d.Executor, Auth: d.Auth,
		Fixed: d.Fixed, HTTP1: d.HTTP1, BaseURL: d.BaseURL,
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

// Plugin 是一个插件的元数据：网页加号时列出来给人选。
type Plugin struct {
	Name  string // 插件类型，例 "anthropic"：认出是哪个包（升级同一个插件、预置插件装回）；号、设置记的是装上时生成的插件编号
	Title string // 显示名，例 "Anthropic"：插件名称的默认值（用户能在插件页改）
	// Version 是插件自己的版本（暂定写法：语义化版本，例 "1.0.0"），改了插件就加；必填（rosetta plugin pack 查）。
	// 和它模拟的官方客户端的版本（选项 client_version）是两回事。插件目录（state.json）记下装的是哪个版本。
	Version string
	// Client 是插件模拟的官方客户端名，例 "Claude Code"、"Codex"、"agy"；不模拟官方客户端的（例 deepseek）不写。
	// 网页的“模拟客户端”写成 Client 加选项 client_version 的值，例 "Claude Code 2.1.331"。
	Client string
	// StartMap 是推荐模型名映射的起点（可以不写）：加号时号还没拉到模型清单，网页先按这张表预填映射（客户端发的名字 →
	// 发给上游的名字），用户可改可删。拉到清单以后按清单算（catalog.Suggest），不用这张表。
	StartMap map[string]string
	// Order 是插件在网页上的先后（账号页的标签、插件列表、筛选）：数小的在前，一样的按名字；不写是 0。
	// 预置的 anthropic -30、openai -20、google -10、deepseek 10；上传的插件不写就排在中间。
	Order int
	// Platforms 是插件适用的平台（暂定名）：平台目录里的平台名（例 "deepseek"），至少一个。平台目录是框架的一张表
	// （Anthropic、OpenAI、Antigravity、DeepSeek、Kimi、智谱、MiniMax、OpenRouter，用户 11-27 定），插件只引用；
	// 目录里没有的平台写进 NewPlatforms。几个平台时加号要选一个，号记下它。
	Platforms []string
	// NewPlatforms 是插件带来的、平台目录里没有的平台（名称、图标、颜色）：装上以后加进目录（上传的插件用；预置插件不写）。
	// 名字要写进 Platforms 才算适用；和目录里已有的平台重名时报错。
	NewPlatforms []Platform
	// Harnesses 是客户端插件适用的客户端（客户端目录里的名字，例 "cursor"；和上游插件的 Platforms 对称，用户 11-30 定）。
	// 上游插件不写。请求进来时网关按客户端目录里写的 User-Agent 认出是哪个客户端，记进请求记录；只有一个时认不出也记它。
	Harnesses []string
	// NewHarnesses 是客户端插件带来的、客户端目录里没有的客户端：装上以后加进目录（同 NewPlatforms）。
	NewHarnesses []Harness
}

// Platform 是一个平台（暂定名）：只管网页怎么显示（名称、图标、颜色）。默认地址、余额查询这些行为归插件（v5-deepseek 起）。
// 例：{Name: "kimi", Title: "Kimi", Icon: kimiIcon, IconDark: kimiIconDark, Color: "#1783ff"}。
type Platform struct {
	Name  string // 平台名，号记它；全程序不重复。小写字母开头，只用小写字母、数字、下划线
	Title string // 显示名，例 "DeepSeek"
	// Icon 是图标，SVG 原文（可以用 //go:embed 读同目录的 .svg 文件）；空时网页显示显示名的第一个字。
	// IconDark 是深色主题用的图标（例：黑色的字标换成白色的）；空时深色主题也用 Icon。
	Icon     string
	IconDark string
	Color    string // 主色，#rrggbb：选平台的卡片、平台标签用它
}

// Harness 是客户端目录里的一个客户端（harness，例 Claude Code、Codex、Cursor），和平台目录的 Platform 对称。
type Harness struct {
	Name  string // 客户端名，请求记录记它；全程序不重复。小写字母开头，只用小写字母、数字、下划线
	Title string // 显示名，例 "Claude Code"
	// Icon、IconDark 同 Platform：SVG 原文，空时网页显示显示名的第一个字。
	Icon     string
	IconDark string
	Color    string // 主色，#rrggbb
	// UserAgents 是认这个客户端的 User-Agent 前缀（不分大小写），例 "claude-cli/"。空时只能靠插件只适用它一个来认。
	UserAgents []string
}

// Client 是一个客户端转换器的登记（客户端插件登记它），和 Upstream 对称。O 是它的选项结构，要嵌 llm.ClientCommon
// （地址 paths、读密钥的 key_from 等，网关按它们拼入口）。例：
//
//	var Codex = reg.Client[Options]{
//		Name:     "codex_cli",        // 实现名（快照里入口的 Client），全程序的客户端转换器里不许重复
//		Client:   responses.Client{}, // 实现 plugin.Client[ir.Request, ir.Event]
//		Defaults: Defaults,           // 第 1 层默认值：func() 选项结构（official.yaml）
//		Plugin:   "codex",            // 它属于哪个客户端插件；插件的元数据另用 reg.Plugin 登记
//	}
//
// 一个插件要么只登记上游转换器（上游插件），要么只登记客户端转换器（客户端插件），不混着登记（convgen 查）。
type Client[O any] struct {
	Name     string
	Client   plugin.Client[ir.Request, ir.Event]
	Defaults func() O
	Plugin   string
}

// ClientConv 是登记表里的一项客户端转换器：Client 去掉选项类型以后的样子，业务包只认它。
type ClientConv struct {
	Name   string
	Client plugin.Client[ir.Request, ir.Event]
	Format llm.Format // 客户端格式：Client.Format()
	Plugin string
	// Load 按层加载选项（opt.Load），返回选项结构的指针。选项结构嵌 llm.ClientCommon（ClientCommon() 取到它）。
	Load func(layers ...[]byte) (any, error)
	// Schema 是选项的 JSON Schema；Defaults 是第 1 层默认值，写成 JSON。
	Schema   func() ([]byte, error)
	Defaults func() ([]byte, error)
}

// OfClient 把 Client 换成 ClientConv。生成的登记表调它。
func OfClient[O any](d Client[O]) ClientConv {
	return ClientConv{Name: d.Name, Client: d.Client, Format: llm.Format(d.Client.Format()), Plugin: d.Plugin,
		Load:     func(layers ...[]byte) (any, error) { return opt.Load(d.Defaults(), layers...) },
		Schema:   func() ([]byte, error) { return opt.Schema(d.Defaults()) },
		Defaults: func() ([]byte, error) { return opt.JSON(d.Defaults()) }}
}
