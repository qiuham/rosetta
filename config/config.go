// Package config 是 rosetta.yaml 里宿主的那部分配置：监听地址、数据库、插件设置、限制、连接池、后台编译。
// 号和客户端 key 不在配置里，在数据库里（store 包，rosetta account、rosetta key 命令，管理网页）。
// Loader 读配置目录里的 rosetta.yaml，交给 Parse，改了就热加载（loader.go）。
// 这里不认识任何格式的细节：插件名、格式名都只当字符串存。
package config

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"rosetta/executor"
	"rosetta/official"
	"rosetta/sdk/llm"
)

// Config 是宿主配置。
type Config struct {
	Listen   string `yaml:"listen"`   // 例如 127.0.0.1:8080；没写时用 DefaultListen；只在启动时读，改了要重启
	Database string `yaml:"database"` // 数据库文件，例如 data/rosetta.db；相对配置目录，解析后是绝对路径；只在启动时读
	// Settings 是插件设置（第 2 层，用户 11-26 定名 plugin_settings）：插件编号 → 用这个插件的号都用的设置。
	// 可以不写，不写的插件用默认值（第 1 层）。键写插件类型（例 openai）也认，加载时换成那个类型的插件的编号（PluginTypes）。
	Settings  map[string]PluginSettings `yaml:"plugin_settings"`
	Limits    Limits                    `yaml:"limits"`
	Transport executor.Transport        `yaml:"transport"` // 执行器连上游的连接池；零值字段用默认值；只在启动时读
	Compile   Compile                   `yaml:"compile"`   // 后台从源码编新程序、换工作进程（见 Compile）
	// ClientUpdates 是“检查更新”去哪查各官方客户端的最新版（名字暂定；official.Source）。不写（nil）用 official.Defaults；
	// 写成空列表就不查。管理网页插件页能改（写回这个键）。
	ClientUpdates []official.Source `yaml:"client_updates"`

	// Dir 是配置目录。Resources 是加载时读好的资源（资源名 → 内容；见 ReadResource），之后不再读文件。
	Dir       string            `yaml:"-"`
	Resources map[string][]byte `yaml:"-"`
	// PluginTypes 是装上的插件：插件编号 → 插件类型（例 p_3f9a2c → openai），加载时从插件目录读（Wiring.IDs）。
	// 插件编号是号、插件设置、请求记录、接口参数认的那个；插件类型只用来认出是哪个包（登记表里的插件名）。
	PluginTypes map[string]string `yaml:"-"`
}

// PluginSettings 是一个插件的插件设置（设计稿 ux-redesign-draft.md 第零节的第 2 层）：用这个插件的号都用的。
// 号自己的设置（第 3 层）在数据库里，盖过这里。按插件名写，选项直接写在下面（和号的设置同一套加载），
// 另有 2 个宿主的键（HostKeys）。例：
//
//	plugin_settings:
//	  antigravity:
//	    model_map: {"claude-opus-*": gemini-4-neon-high}
//	    base_url: https://cloudcode-pa.googleapis.com
type PluginSettings struct {
	HostSettings
	// Options 是别的键（插件的选项）：原样留着，由插件的转换器的选项声明加载和校验（和号的设置同一套）。没有时 Kind 是 0。
	Options yaml.Node
}

// HostSettings 是插件设置里宿主读的键（不是插件的选项）。jsonschema 标签给网页的设置表单（opt.Schema 生成，和插件的选项
// 画在同一张表单里）。
type HostSettings struct {
	// BaseURL 是号没写地址时用的地址；不写用插件的默认地址（测试指向假服务）。
	BaseURL string `yaml:"base_url" jsonschema:"title=地址,description=账号未填地址时使用,section=connection,order=10"`
	// CountTokens 是 POST /v1/messages/count_tokens 怎么答：local（默认，本地估）或 upstream（转给吃 claude 格式的号）。
	CountTokens string `yaml:"count_tokens" jsonschema:"title=Token 计数方式,enum=local:本地估算,enum=upstream:转发,section=other,order=10"`
	// DisableCooling 为真时这个插件的号失败照常换号/重试，但不记冷却。
	DisableCooling bool `yaml:"disable_cooling" jsonschema:"title=关闭冷却,description=失败后照常换号或重试，但不记冷却,section=error,order=30"`
}

// HostKeys 是插件设置里宿主读的键（HostSettings 的 yaml 名）；别的键都是插件的选项。
var HostKeys = func() []string {
	var out []string
	t := reflect.TypeFor[HostSettings]()
	for i := range t.NumField() {
		name, _, _ := strings.Cut(t.Field(i).Tag.Get("yaml"), ",")
		out = append(out, name)
	}
	return out
}()

// UnmarshalYAML 把宿主的键读出来，别的键原样放进 Options。
func (p *PluginSettings) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.MappingNode {
		return fmt.Errorf("第 %d 行：plugin_settings 里每个插件的设置要写成映射（键: 值）", n.Line)
	}
	*p = PluginSettings{}
	rest := yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Line: n.Line, Column: n.Column}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		var dst *string
		switch k.Value {
		case "base_url":
			dst = &p.BaseURL
		case "count_tokens":
			dst = &p.CountTokens
		case "disable_cooling":
			if v.Kind != yaml.ScalarNode || v.Decode(&p.DisableCooling) != nil {
				return fmt.Errorf("第 %d 行：plugin_settings 里的 disable_cooling 要写 true 或 false", v.Line)
			}
			continue
		default:
			rest.Content = append(rest.Content, k, v)
			continue
		}
		if err := v.Decode(dst); err != nil || v.Kind != yaml.ScalarNode {
			return fmt.Errorf("第 %d 行：plugin_settings 里的 %s 要写字符串", v.Line, k.Value)
		}
	}
	if len(rest.Content) > 0 {
		p.Options = rest
	}
	return nil
}

// count_tokens 的两种写法。
const (
	CountLocal    = "local"    // 本地用 o200k 分词表估（codec/tokens）
	CountUpstream = "upstream" // 转给号的 {base_url}/v1/messages/count_tokens（Anthropic 官方 key、DeepSeek 的 claude 格式）
)

// Compile 是后台编译：source 里的 Go 源码和正在跑的程序不一样时，后台做不可变的源码快照、准备依赖、断网编出新程序，
// 检查和自检通过后请主进程用新程序换掉工作进程（旧工作进程等手上的请求和流完了退出）。
// 不写或 enabled 为假：不编。改了下一次编译生效（热加载）。构建环境的要求见 docs/compile.md。
type Compile struct {
	Enabled bool   `yaml:"enabled"` // 开关；默认关
	Source  string `yaml:"source"`  // rosetta 源码目录；相对配置目录
	Go      string `yaml:"go"`      // go 命令的路径，默认 go（按 PATH 找）
	Cache   string `yaml:"cache"`   // 构建缓存目录（GOCACHE）；空时用 go 的默认；相对配置目录
	Work    string `yaml:"work"`    // 编译工作区：源码快照、模块缓存、编出的程序和构建清单；默认 <配置目录>/.build；相对配置目录
	// Plugins 是插件目录（名字暂定）：网页上传的插件源码、每个插件用哪一版、卸载了哪些、操作日志。编译前叠进源码快照，
	// 不往 source 里写。默认 <配置目录>/plugins；相对配置目录。见 docs/compile.md 第七节。
	Plugins      string        `yaml:"plugins"`
	Jobs         int           `yaml:"jobs"`          // go build -p，默认 2
	Baseline     string        `yaml:"baseline"`      // 性能对比的固定基线（例：860a9eb），原样写进构建清单
	Drain        time.Duration `yaml:"drain"`         // 交班：新工作进程就绪后，旧工作进程的旧连接空闲满这么久才关（期间来的请求照接，回复带 Connection: close），默认 5 秒
	DrainTimeout time.Duration `yaml:"drain_timeout"` // 旧工作进程最多等手上的请求和流多久，默认 30 分钟；到点强关
}

// Limits 是各种上限。零值用默认值（见 Defaults）。
type Limits struct {
	MaxAttempts      int           `yaml:"max_attempts"`       // 一个请求最多试几次上游，默认 4
	MaxBodyBytes     int64         `yaml:"max_body_bytes"`     // 请求体上限，默认 32 MB
	FirstByteTimeout time.Duration `yaml:"first_byte_timeout"` // 发出到第一个内容块的上限，默认 120 秒
	IdleTimeout      time.Duration `yaml:"idle_timeout"`       // 流里两个事件之间的上限，默认 120 秒
	MaxRetryWait     time.Duration `yaml:"max_retry_wait"`     // retry_same 等待的上限，默认 30 秒
	MaxRetryTotal    time.Duration `yaml:"max_retry_total"`    // 一个请求所有重试的总时长上限，默认 60 秒（0 表示不限）
	RetryBudgetRatio float64       `yaml:"retry_budget_ratio"` // 重试占比上限（正在重试的请求数 ÷ 正在处理的请求数，最少 3 个），默认 0.2；0 表示不限
	MaxWaitTotal     time.Duration `yaml:"max_wait_total"`     // 所有候选都在冷却时最多等一次多久再试，默认 20 秒
	// MaxConcurrency 是每个号同时最多几个请求在上游，默认 20（用户 12-28 定；0 表示不限，CPA 单进程不限，sub2api 默认 3）。
	// 号自己写了（rosetta account set --max-concurrency）就用号的。满了先换别的号；同一个插件的号都满了，在挑到的号上
	// 等最多 MaxConcurrencyWait，还等不到就回 429（app 的 limiter）。
	MaxConcurrency     int           `yaml:"max_concurrency"`
	MaxConcurrencyWait time.Duration `yaml:"max_concurrency_wait"` // 号都满时最多等多久，默认 30 秒（照 sub2api 的 fallback_wait_timeout）
	// DisableCooling 为真时全局关闭冷却：失败照常换号/重试，但不记冷却；插件设置和账号可以各自覆盖（窄的说了算）。
	DisableCooling bool `yaml:"disable_cooling"`
}

// Defaults 是 Limits 的默认值。
var Defaults = Limits{
	MaxAttempts:        4,
	MaxBodyBytes:       32 << 20,
	FirstByteTimeout:   120 * time.Second,
	IdleTimeout:        120 * time.Second,
	MaxRetryWait:       30 * time.Second,
	MaxRetryTotal:      60 * time.Second,
	RetryBudgetRatio:   0.2,
	MaxWaitTotal:       20 * time.Second,
	MaxConcurrency:     20, // 用户 12-28 定
	MaxConcurrencyWait: 30 * time.Second,
}

// Keys 是宿主占用的 rosetta.yaml 顶层键。keys、accounts、upstreams 已经去掉，占着它们只为报错（moved）。
var Keys = []string{"listen", "database", "plugin_settings", "limits", "transport", "compile", "client_updates", "keys", "accounts", "upstreams"}

// moved 是去掉的顶层键 → 怎么改。配置里再写它们就加载失败。
var moved = map[string]string{
	"keys":     "客户端 key 存在数据库里，用 rosetta key add <配置目录> <名字> 加",
	"accounts": "号存在数据库里，用 rosetta account add <配置目录> <名字> --plugin <插件> --credentials <JSON 文件> 加",
	"upstreams": "上游去掉了（11-26），每个号记用哪个插件，一个号一份完整配置。改法：① 先跑 rosetta migrate <配置目录>：" +
		"它按 upstreams 给数据库里的号写上插件名、地址和格式，再打出新的 plugin_settings 段；② 把 upstreams 整段换成打出的 plugin_settings 段",
}

// Legacy 是去掉的上游配置里 rosetta migrate 要读的几项（只给迁移用；加载配置时写 upstreams 照样报错）。
type Legacy struct {
	Name     string     `yaml:"name"`
	Executor string     `yaml:"executor"`
	Format   llm.Format `yaml:"format"`
	BaseURL  string     `yaml:"base_url"`
	TokenURL string     `yaml:"token_url"`
	Models   yaml.Node  `yaml:"models"`
	Options  yaml.Node  `yaml:"options"`
	// CountTokens 照旧读出来，迁移时搬进插件设置。
	CountTokens string `yaml:"count_tokens"`
}

// ReadLegacy 读配置目录里 rosetta.yaml 的 upstreams 段（rosetta migrate 用）。没写 upstreams 时返回空。
// 只读这一段，别的键不查。旧的 headers、replace_headers、pass_headers 写了就报错（要手动搬进 options.headers）。
func ReadLegacy(dir string) ([]Legacy, error) {
	b, err := os.ReadFile(filepath.Join(dir, File))
	if err != nil {
		return nil, err
	}
	var doc struct {
		Upstreams []map[string]yaml.Node `yaml:"upstreams"`
	}
	if err := yaml.Unmarshal(b, &doc); err != nil {
		return nil, fmt.Errorf("%s：%w", File, err)
	}
	var out []Legacy
	var errs []error
	for _, m := range doc.Upstreams {
		var u Legacy
		for k, n := range m {
			var err error
			switch k {
			case "name":
				err = n.Decode(&u.Name)
			case "executor":
				err = n.Decode(&u.Executor)
			case "format":
				err = n.Decode(&u.Format)
			case "base_url":
				err = n.Decode(&u.BaseURL)
			case "token_url":
				err = n.Decode(&u.TokenURL)
			case "count_tokens":
				err = n.Decode(&u.CountTokens)
			case "models":
				u.Models = n
			case "options":
				u.Options = n
			default:
				err = fmt.Errorf("第 %d 行：upstreams 的 %s 迁移不了，要手动改写进 plugin_settings（headers、pass_headers、replace_headers 都是选项）", n.Line, k)
			}
			if err != nil {
				errs = append(errs, err)
			}
		}
		out = append(out, u)
	}
	slices.SortStableFunc(errs, func(a, b error) int { return strings.Compare(a.Error(), b.Error()) })
	return out, errors.Join(errs...)
}

// Wiring 是组装根（app）告诉配置检查的事：本程序有哪些插件、每个插件的转换器吃什么格式。
// 零值表示都不知道：不查插件名。
type Wiring struct {
	Plugins map[string][]llm.Format // 插件类型 → 它的转换器吃的上游格式
	// IDs 读插件目录 dir（compile.plugins）里装上的插件：插件编号 → 插件类型。Plugins 里有、插件目录里还没有编号的类型，
	// 由它生成编号写进插件目录（装上时生成，之后不变）。nil 时插件编号就是插件类型。
	IDs func(dir string) (map[string]string, error)
	// Moved 读插件目录 dir 里退役的插件（程序里已经没有这个类型，例 compatible，v5-deepseek）：它的编号和类型 → 接替它的插件的编号。
	// 插件设置写在退役插件名下的，加载时当成接替插件的（同插件类型的键），rosetta serve 启动时把键改写过去。nil 时没有退役的插件。
	Moved func(dir string) (map[string]string, error)
}

// bind 填 c.PluginTypes，再把插件设置里写成插件类型的键换成编号。
func (c *Config) bind(w Wiring) error {
	switch {
	case w.IDs != nil:
		ids, err := w.IDs(c.Compile.Plugins)
		if err != nil {
			return err
		}
		c.PluginTypes = ids
	case w.Plugins != nil:
		c.PluginTypes = map[string]string{}
		for t := range w.Plugins {
			c.PluginTypes[t] = t
		}
	default:
		return nil
	}
	moved := map[string]string{}
	if w.Moved != nil {
		m, err := w.Moved(c.Compile.Plugins)
		if err != nil {
			return err
		}
		moved = m
	}
	var errs []error
	for _, k := range slices.Sorted(maps.Keys(c.Settings)) {
		if _, ok := c.PluginTypes[k]; ok {
			continue
		}
		id := c.IDOfType(k)
		if id == "" {
			id = moved[k]
		}
		switch {
		case id == "":
			errs = append(errs, fmt.Errorf("plugin_settings：%w", UnknownPlugin(k, c.PluginIDs())))
		case c.Settings[id].set():
			errs = append(errs, fmt.Errorf("plugin_settings：%s 和 %s 是同一个插件，只写一个", k, id))
		default:
			c.Settings[id] = c.Settings[k]
		}
		delete(c.Settings, k)
	}
	return errors.Join(errs...)
}

// set 是这个插件设置写了东西。
func (p PluginSettings) set() bool { return p.HostSettings != (HostSettings{}) || p.Options.Kind != 0 }

// IDOfType 是插件类型 t 的插件编号；没装这个类型时是空串。一个类型只装一个插件。
func (c *Config) IDOfType(t string) string {
	for id, tt := range c.PluginTypes {
		if tt == t {
			return id
		}
	}
	return ""
}

// PluginIDs 是全部插件编号，按字母排。
func (c *Config) PluginIDs() []string {
	return slices.Sorted(maps.Keys(c.PluginTypes))
}

// checkPlugins 查插件设置：插件要在本程序里；count_tokens 只能写 local 或 upstream，写 upstream 的插件要有吃 claude 格式的转换器。
func (c *Config) checkPlugins(w Wiring) []error {
	var errs []error
	names := make([]string, 0, len(c.Settings))
	for name := range c.Settings {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		p := c.Settings[name]
		fs, ok := w.Plugins[c.PluginTypes[name]]
		if w.Plugins != nil && !ok {
			errs = append(errs, fmt.Errorf("plugin_settings：%w", UnknownPlugin(name, c.PluginIDs())))
			continue
		}
		switch {
		case p.CountTokens != "" && p.CountTokens != CountLocal && p.CountTokens != CountUpstream:
			errs = append(errs, fmt.Errorf("plugin_settings：%s 的 count_tokens 要写 local 或 upstream，不能写 %q", name, p.CountTokens))
		case p.CountTokens == CountUpstream && ok && !slices.Contains(fs, llm.FormatClaude):
			errs = append(errs, fmt.Errorf("plugin_settings：%s 的 count_tokens 写了 upstream，只有吃 claude 格式的插件能转发", name))
		}
	}
	return errs
}

// RenamedPlugins 是 11-26 改名的预置插件：旧名 → 新名。数据库里号的插件、请求记录由表结构第 13 版改过来；
// 配置、state.json、命令行、管理接口再写旧名就报错，说清楚改成什么（Renamed）。
var RenamedPlugins = map[string]string{"claude": "anthropic", "codex": "openai", "antigravity": "google"}

// Renamed 是插件 name 是改名前的旧名时的错误（说改成什么）；不是旧名时 nil。
func Renamed(name string) error {
	if to, ok := RenamedPlugins[name]; ok {
		return fmt.Errorf("插件 %s 改名叫 %s 了，改成 %s", name, to, to)
	}
	return nil
}

// UnknownPlugin 是插件 name 不在本程序里的错误：旧名说改成什么（Renamed），别的列出有哪些插件（have）。
func UnknownPlugin(name string, have []string) error {
	if err := Renamed(name); err != nil {
		return err
	}
	return fmt.Errorf("插件 %s 不在本程序里（有 %s）", name, strings.Join(have, "、"))
}

// DefaultListen 是 rosetta.yaml 没写 listen 时听的地址（用户 11-27 定 3000，11-30 改 8080：替换 sub2api，用它原来的端口）。主进程（core/master）也用它。
const DefaultListen = "127.0.0.1:8080"

// Parse 解析宿主的顶层键并检查。不认识的键报错，带行号。w 见 Wiring。
func Parse(dir string, nodes map[string]*yaml.Node, w Wiring) (*Config, error) {
	// MaxConcurrency、MaxRetryTotal、RetryBudgetRatio 先填默认值再解码：没写时用默认值，写 0 表示不限（fill 补不了，因为 0 是合法值）。
	// listen 同理：没写时用 DefaultListen。
	c := &Config{Listen: DefaultListen, Limits: Limits{MaxConcurrency: Defaults.MaxConcurrency,
		MaxRetryTotal: Defaults.MaxRetryTotal, RetryBudgetRatio: Defaults.RetryBudgetRatio}}
	targets := map[string]any{"listen": &c.Listen, "database": &c.Database, "plugin_settings": &c.Settings,
		"limits": &c.Limits, "transport": &c.Transport, "compile": &c.Compile, "client_updates": &c.ClientUpdates}
	var errs []error
	for _, k := range Keys {
		n, ok := nodes[k]
		if !ok {
			continue
		}
		if how, gone := moved[k]; gone {
			errs = append(errs, fmt.Errorf("%s不再写 %s：%s", lineText(n.Line), k, how))
			continue
		}
		if err := decodeStrict(n, targets[k], k); err != nil {
			return nil, err
		}
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	c.fill()
	c.Compile.fill(dir)
	if c.Database != "" && !filepath.IsAbs(c.Database) {
		c.Database = filepath.Join(dir, c.Database)
	}
	if err := c.bind(w); err != nil {
		return nil, err
	}
	return c, errors.Join(c.check(), errors.Join(c.checkPlugins(w)...))
}

// decodeStrict 解一个 YAML 节点。先按结构的 yaml 标签查不认识的键，再解码。
// 报错用 rosetta.yaml 里的真实行号，不出现 Go 的类型名。
// 例子：第 23 行：limits 里不认识的键 max_atempts（是不是 max_attempts？）。
func decodeStrict(n *yaml.Node, out any, where string) error {
	if errs := unknownKeys(n, reflect.TypeOf(out).Elem(), where); len(errs) > 0 {
		return errors.Join(errs...)
	}
	if err := n.Decode(out); err != nil {
		var te *yaml.TypeError
		if !errors.As(err, &te) {
			return err // UnmarshalYAML 自己写的中文错误
		}
		return typeError(err, where)
	}
	return nil
}

// unknownKeys 顺着结构类型走 YAML 节点，记下不认识的键。
func unknownKeys(n *yaml.Node, t reflect.Type, where string) []error {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == reflect.TypeFor[yaml.Node]() || t == reflect.TypeFor[PluginSettings]() {
		return nil // 原样留着的节点：由转换器的选项声明查
	}
	var errs []error
	switch {
	case n.Kind == yaml.SequenceNode && t.Kind() == reflect.Slice:
		for _, c := range n.Content {
			errs = append(errs, unknownKeys(c, t.Elem(), where)...)
		}
	case n.Kind == yaml.MappingNode && t.Kind() == reflect.Map:
		for i := 1; i < len(n.Content); i += 2 {
			errs = append(errs, unknownKeys(n.Content[i], t.Elem(), where+"."+n.Content[i-1].Value)...)
		}
	case n.Kind == yaml.MappingNode && t.Kind() == reflect.Struct:
		fields := yamlFields(t)
		for i := 1; i < len(n.Content); i += 2 {
			k := n.Content[i-1]
			ft, ok := fields[k.Value]
			if !ok {
				errs = append(errs, fmt.Errorf("第 %d 行：%s 里不认识的键 %s%s", k.Line, where, k.Value, suggest(k.Value, fields)))
				continue
			}
			errs = append(errs, unknownKeys(n.Content[i], ft, where)...)
		}
	}
	return errs
}

// yamlFields 是结构的 yaml 键名 → 字段类型。
func yamlFields(t reflect.Type) map[string]reflect.Type {
	out := map[string]reflect.Type{}
	for i := range t.NumField() {
		f := t.Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
		if name != "" && name != "-" {
			out[name] = f.Type
		}
	}
	return out
}

// suggest 找一个拼写最近的键：编辑距离不超过 2。例子：credentals → （是不是 credentials？）。
func suggest(k string, fields map[string]reflect.Type) string {
	best, bestD := "", 3
	for name := range fields {
		if d := editDistance(k, name); d < bestD || (d == bestD && name < best) {
			best, bestD = name, d
		}
	}
	if best == "" {
		return ""
	}
	return "（是不是 " + best + "？）"
}

func editDistance(a, b string) int {
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur := make([]int, len(b)+1)
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[len(b)]
}

// yamlTypeLine 是 yaml 库类型错误的一行，例如 line 23: cannot unmarshal !!str `abc` into int。
var yamlTypeLine = regexp.MustCompile("^line (\\d+): cannot unmarshal !!\\w+ `(.*)` into (.+)$")

// typeError 把 yaml 库的类型错误改写成中文，去掉 Go 的类型名。
func typeError(err error, where string) error {
	var te *yaml.TypeError
	if !errors.As(err, &te) {
		return fmt.Errorf("%s 的写法不对", where)
	}
	var errs []error
	for _, line := range te.Errors {
		m := yamlTypeLine.FindStringSubmatch(line)
		if m == nil {
			errs = append(errs, fmt.Errorf("%s 的写法不对", where))
			continue
		}
		errs = append(errs, fmt.Errorf("第 %s 行：%s 里的值 %s 写法不对，要写%s", m[1], where, m[2], kindName(m[3])))
	}
	return errors.Join(errs...)
}

// kindName 把 Go 的类型名换成写法说明。
func kindName(goType string) string {
	switch {
	case goType == "time.Duration":
		return "时长，例如 30s、2m"
	case strings.HasPrefix(goType, "int"):
		return "整数"
	case goType == "bool":
		return " true 或 false"
	case goType == "string":
		return "字符串"
	case strings.HasPrefix(goType, "[]"):
		return "成列表"
	case strings.HasPrefix(goType, "map["):
		return "成映射"
	}
	return "成映射（键: 值）"
}

func (c *Compile) fill(dir string) {
	abs := func(p string) string { // 配置目录可能是相对路径（rosetta serve ./conf）：一律转成绝对路径
		if p != "" && !filepath.IsAbs(p) {
			p = filepath.Join(dir, p)
		}
		if p != "" {
			if a, err := filepath.Abs(p); err == nil {
				return a
			}
		}
		return p
	}
	if c.Go == "" {
		c.Go = "go"
	}
	if c.Work == "" {
		c.Work = ".build"
	}
	if c.Plugins == "" {
		c.Plugins = "plugins"
	}
	c.Source, c.Cache, c.Work, c.Plugins = abs(c.Source), abs(c.Cache), abs(c.Work), abs(c.Plugins)
	if c.Jobs <= 0 {
		c.Jobs = 2
	}
	if c.Drain <= 0 {
		c.Drain = 5 * time.Second
	}
	if c.DrainTimeout <= 0 {
		c.DrainTimeout = 30 * time.Minute
	}
}

func (c *Config) fill() {
	c.Transport = c.Transport.Filled()
	d := Defaults
	l := &c.Limits
	if l.MaxAttempts <= 0 {
		l.MaxAttempts = d.MaxAttempts
	}
	if l.MaxBodyBytes <= 0 {
		l.MaxBodyBytes = d.MaxBodyBytes
	}
	if l.FirstByteTimeout <= 0 {
		l.FirstByteTimeout = d.FirstByteTimeout
	}
	if l.IdleTimeout <= 0 {
		l.IdleTimeout = d.IdleTimeout
	}
	if l.MaxRetryWait <= 0 {
		l.MaxRetryWait = d.MaxRetryWait
	}
	if l.MaxWaitTotal <= 0 {
		l.MaxWaitTotal = d.MaxWaitTotal
	}
	if l.MaxConcurrencyWait <= 0 {
		l.MaxConcurrencyWait = d.MaxConcurrencyWait
	}
}

// check 查限制和后台编译的写法。
func (c *Config) check() error {
	var errs []error
	if c.ClientUpdates != nil {
		errs = append(errs, official.Validate(c.ClientUpdates))
	}
	if c.Limits.MaxConcurrency < 0 {
		errs = append(errs, fmt.Errorf("limits：max_concurrency 不能是负数（0 表示不限），写了 %d", c.Limits.MaxConcurrency))
	}
	if c.Limits.MaxRetryTotal < 0 {
		errs = append(errs, fmt.Errorf("limits：max_retry_total 不能是负数（0 表示不限），写了 %v", c.Limits.MaxRetryTotal))
	}
	if c.Limits.RetryBudgetRatio < 0 || c.Limits.RetryBudgetRatio > 1 {
		errs = append(errs, fmt.Errorf("limits：retry_budget_ratio 要在 0 到 1 之间，写了 %v", c.Limits.RetryBudgetRatio))
	}
	if c.Compile.Enabled && c.Compile.Source == "" {
		errs = append(errs, errors.New("compile：enabled 为真时要写 source（rosetta 源码目录）"))
	}
	if c.Compile.Enabled && c.Compile.Source != "" && overlap(c.Compile.Source, c.Compile.Work) {
		errs = append(errs, fmt.Errorf("compile：work（%s）和 source（%s）重叠：同步工作区时会删到源码", c.Compile.Work, c.Compile.Source))
	}
	if c.Compile.Enabled && c.Compile.Source != "" && overlap(c.Compile.Source, c.Compile.Plugins) {
		errs = append(errs, fmt.Errorf("compile：plugins（%s）和 source（%s）重叠：插件目录不能放在源码目录里（插件编译前才叠进快照）", c.Compile.Plugins, c.Compile.Source))
	}
	return errors.Join(errs...)
}

// overlap 判断两个目录是不是同一个或一个在另一个里面（按解析软链接后的真实路径）。
func overlap(a, b string) bool {
	a, b = realPath(a), realPath(b)
	in := func(x, y string) bool { // x 在 y 里面（或就是 y）
		r, err := filepath.Rel(y, x)
		return err == nil && r != ".." && !strings.HasPrefix(r, ".."+string(filepath.Separator))
	}
	return in(a, b) || in(b, a)
}

// realPath 返回 p 的绝对路径，解析掉软链接；p 还不存在时解析它最深的已存在的上级目录，再接上后面的部分。
func realPath(p string) string {
	p, _ = filepath.Abs(p)
	rest := ""
	for {
		if r, err := filepath.EvalSymlinks(p); err == nil {
			return filepath.Join(r, rest)
		}
		parent := filepath.Dir(p)
		if parent == p {
			return filepath.Join(p, rest)
		}
		rest = filepath.Join(filepath.Base(p), rest)
		p = parent
	}
}

// lineText 写“第 N 行：”；不知道行号时写空串。
func lineText(line int) string {
	if line <= 0 {
		return ""
	}
	return fmt.Sprintf("第 %d 行：", line)
}

// ReadUpdateSources 只读配置目录里 rosetta.yaml 的 client_updates（rosetta official check --save 用，不加载整份配置）：
// 没写时是 official.Defaults；写得不对时报错。
func ReadUpdateSources(dir string) ([]official.Source, error) {
	b, err := os.ReadFile(filepath.Join(dir, File))
	if err != nil {
		return nil, err
	}
	var doc struct {
		ClientUpdates []official.Source `yaml:"client_updates"`
	}
	if err := yaml.Unmarshal(b, &doc); err != nil {
		return nil, fmt.Errorf("%s：%w", File, err)
	}
	if doc.ClientUpdates == nil {
		return official.Defaults, nil
	}
	return doc.ClientUpdates, official.Validate(doc.ClientUpdates)
}

// UpdateSources 是检查更新用的表：写了 client_updates 用写的，没写用 official.Defaults。
func (c *Config) UpdateSources() []official.Source {
	if c.ClientUpdates != nil {
		return c.ClientUpdates
	}
	return official.Defaults
}

// SettingsOf 是插件编号 id 的插件设置；没写时是零值（全用默认值）。
func (c *Config) SettingsOf(id string) PluginSettings {
	return c.Settings[id]
}

// ResourceMax 是一个资源文件的上限（设计稿 6.2）。
const ResourceMax = 256 << 10

var resourceName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*(/[A-Za-z0-9][A-Za-z0-9._-]*)*$`)

// ReadResource 读选项里写的资源（私有的长文本，设计稿 6.2、6.4）：只从配置目录的 resources/ 下读，资源名就是相对路径
// （例：claude-code/2.1.358/subscriber-extras.json → <配置目录>/resources/claude-code/2.1.358/subscriber-extras.json）；
// 名字只许字母、数字、. _ - 和分段的 /，不许出目录；一个最多 ResourceMax。
func ReadResource(dir, name string) ([]byte, error) {
	if !resourceName.MatchString(name) || strings.Contains(name, "..") {
		return nil, fmt.Errorf("资源名 %q 不对（只许字母、数字、. _ - 和 /，不许 ..）", name)
	}
	p := filepath.Join(dir, "resources", filepath.FromSlash(name))
	fi, err := os.Stat(p)
	if err != nil {
		return nil, fmt.Errorf("缺资源 %s（要放在配置目录的 resources/%s）", name, name)
	}
	if fi.Size() > ResourceMax {
		return nil, fmt.Errorf("资源 %s 太大（%d 字节，上限 %d）", name, fi.Size(), ResourceMax)
	}
	return os.ReadFile(p)
}
