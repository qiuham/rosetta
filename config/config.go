// Package config 是 rosetta.yaml 里宿主的那部分配置：监听地址、数据库、平台默认设置、客户端接入设置、限制、连接池、会话和交班。
// 号和客户端 key 不在配置里，在数据库里（store 包，rosetta account、rosetta key 命令，管理网页）。
// Loader 读配置目录里的 rosetta.yaml，交给 Parse，改了就热加载（loader.go）。
// 这里不认识任何格式和选项的细节：平台名、客户端名、格式名都只当字符串存，选项原样留给它们的声明去加载。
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
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"rosetta/executor"
	"rosetta/sdk/llm"
	"rosetta/store"
)

// Config 是宿主配置。
type Config struct {
	Listen   string `yaml:"listen"`   // 例如 127.0.0.1:8080；没写时用 DefaultListen；只在启动时读，改了要重启
	Database string `yaml:"database"` // 数据库文件，例如 data/rosetta.db；相对配置目录，解析后是绝对路径；只在启动时读
	// Platforms 是平台默认设置（平台名 → 设置）：用这个平台的号都用的设置，可以不写（不写的平台用默认值）。
	// 号自己的设置在数据库里，盖过这里。例：
	//
	//	platforms:
	//	  google:
	//	    base_url: https://cloudcode-pa.googleapis.com
	//	    model_map: {"claude-opus-*": gemini-4-neon-high}
	Platforms map[string]PlatformSettings `yaml:"platforms"`
	// Clients 是客户端接入设置（客户端名 → 选项）：原样留着，由客户端自己的选项声明加载和校验。例：
	//
	//	clients:
	//	  claude_code:
	//	    paths: [/v1/messages]
	//	    key_from: [x-api-key, Authorization]
	Clients   map[string]yaml.Node `yaml:"clients"`
	Limits    Limits               `yaml:"limits"`
	Transport executor.Transport   `yaml:"transport"` // 执行器连上游的连接池；零值字段用默认值；只在启动时读
	// Strategy 是路由挑目标的策略：fill_first、round_robin（默认）、weighted_round_robin；路由规则可以自己覆盖。
	Strategy string `yaml:"strategy"`
	// RebindOn 是会话已经绑定号时，哪种失败换号后改绑：any、quota（默认）、never；路由规则可以自己覆盖。
	RebindOn string `yaml:"rebind_on"`
	// SessionTTL 是会话绑定保留多久；只有全局这一处（默认 1 小时）。
	SessionTTL time.Duration `yaml:"session_ttl"`
	// SessionAffinity 为真时会话粘住同一个号（默认开）。
	SessionAffinity bool `yaml:"session_affinity"`
	// Drain 是交班（换工作进程）时，旧工作进程的旧连接空闲满这么久才关（期间来的请求照接，回复带 Connection: close），默认 5 秒。
	Drain time.Duration `yaml:"drain"`
	// DrainTimeout 是旧工作进程最多等手上的请求和流多久，默认 30 分钟；到点强关。
	DrainTimeout time.Duration `yaml:"drain_timeout"`

	// Dir 是配置目录。Resources 是加载时读好的资源（资源名 → 内容；见 ReadResource），之后不再读文件。
	Dir       string            `yaml:"-"`
	Resources map[string][]byte `yaml:"-"`
}

// PlatformSettings 是一个平台的平台默认设置（设计稿 v4 第三节）：用这个平台的号都用的，号自己的设置盖过它。
// 宿主的键（HostSettings）读出来，别的键原样留给这个平台的转换器的选项（Options）。
type PlatformSettings struct {
	HostSettings
	// Options 是别的键（转换器的选项）：原样留着，由这个平台的转换器的选项声明加载和校验（和号的设置同一套）。没有时 Kind 是 0。
	Options yaml.Node
}

// HostSettings 是平台设置里宿主读的键（不是转换器的选项）。jsonschema 标签给网页的设置表单（opt.Schema 生成，和转换器的选项
// 画在同一张表单里）。
type HostSettings struct {
	// BaseURL 是旧的统一地址：多格式平台现在按格式分别写 base_url_<格式>；没写格式地址时仍回退到这里。
	BaseURL string `yaml:"base_url" jsonschema:"title=地址,description=账号未填地址时使用,section=connection,order=10"`
	// BaseURLClaude、BaseURLChat、BaseURLResponses、BaseURLAntigravity 是各格式的默认地址（账号没写地址时用；不写用平台的默认地址）。
	BaseURLClaude      string `yaml:"base_url_claude" jsonschema:"title=Messages 地址,description=账号未填地址时使用,section=connection,order=11"`
	BaseURLChat        string `yaml:"base_url_chat" jsonschema:"title=Chat Completions 地址,description=账号未填地址时使用,section=connection,order=12"`
	BaseURLResponses   string `yaml:"base_url_responses" jsonschema:"title=Responses 地址,description=账号未填地址时使用,section=connection,order=13"`
	BaseURLAntigravity string `yaml:"base_url_antigravity" jsonschema:"title=Antigravity 地址,description=账号未填地址时使用,section=connection,order=14"`
	// CountTokens 是 POST /v1/messages/count_tokens 怎么答：local（默认，本地估）或 upstream（转给吃 claude 格式的号）。
	CountTokens string `yaml:"count_tokens" jsonschema:"title=Token 计数方式,enum=local:本地估算,enum=upstream:转发,section=other,order=10"`
	// DisableCooling 为真时这个平台的号失败照常换号/重试，但不记冷却。
	DisableCooling bool `yaml:"disable_cooling" jsonschema:"title=关闭冷却,description=失败后照常换号或重试，但不记冷却,section=error,order=30"`
}

// BaseURLFor 返回格式 format 的平台设置地址；没写是空串。
func (p PlatformSettings) BaseURLFor(format string) string {
	switch format {
	case "claude":
		return p.BaseURLClaude
	case "chat":
		return p.BaseURLChat
	case "responses":
		return p.BaseURLResponses
	case "antigravity":
		return p.BaseURLAntigravity
	default:
		return ""
	}
}

// HostKeys 是平台设置里宿主读的键（HostSettings 的 yaml 名）；别的键都是转换器的选项。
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
func (p *PlatformSettings) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.MappingNode {
		return fmt.Errorf("第 %d 行：platforms 里每个平台的设置要写成映射（键: 值）", n.Line)
	}
	*p = PlatformSettings{}
	rest := yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Line: n.Line, Column: n.Column}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		var dst *string
		switch k.Value {
		case "base_url":
			dst = &p.BaseURL
		case "base_url_claude":
			dst = &p.BaseURLClaude
		case "base_url_chat":
			dst = &p.BaseURLChat
		case "base_url_responses":
			dst = &p.BaseURLResponses
		case "base_url_antigravity":
			dst = &p.BaseURLAntigravity
		case "count_tokens":
			dst = &p.CountTokens
		case "disable_cooling":
			if v.Kind != yaml.ScalarNode || v.Decode(&p.DisableCooling) != nil {
				return fmt.Errorf("第 %d 行：platforms 里的 disable_cooling 要写 true 或 false", v.Line)
			}
			continue
		default:
			rest.Content = append(rest.Content, k, v)
			continue
		}
		if err := v.Decode(dst); err != nil || v.Kind != yaml.ScalarNode {
			return fmt.Errorf("第 %d 行：platforms 里的 %s 要写字符串", v.Line, k.Value)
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
	// 号自己写了（rosetta account set --max-concurrency）就用号的。满了先换别的号；同一个平台的号都满了，在挑到的号上
	// 等最多 MaxConcurrencyWait，还等不到就回 429（app 的 limiter）。
	MaxConcurrency     int           `yaml:"max_concurrency"`
	MaxConcurrencyWait time.Duration `yaml:"max_concurrency_wait"` // 号都满时最多等多久，默认 30 秒（照 sub2api 的 fallback_wait_timeout）
	// DisableCooling 为真时全局关闭冷却：失败照常换号/重试，但不记冷却；平台设置和账号可以各自覆盖（窄的说了算）。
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

// 会话和交班的默认值。策略、改绑的写法和路由规则是同一套（store 的常量）。
const (
	DefaultStrategy     = store.RoutingRoundRobin
	DefaultRebindOn     = store.RoutingRebindQuota
	DefaultSessionTTL   = time.Hour
	DefaultDrain        = 5 * time.Second
	DefaultDrainTimeout = 30 * time.Minute
)

// Keys 是宿主占用的 rosetta.yaml 顶层键。
var Keys = []string{"listen", "database", "platforms", "clients", "limits", "transport", "strategy", "rebind_on",
	"session_ttl", "session_affinity", "drain", "drain_timeout"}

// moved 是去掉的顶层键 → 改成什么（parseFile 报错用）。配置里再写它们就加载失败。
var moved = map[string]string{
	"plugin_settings": "插件去掉了：平台的选项直接写在 platforms.<平台> 下面（例 platforms.openai），客户端的写在 clients.<客户端>",
	"compile":         "后台编译去掉了；交班的 drain、drain_timeout 搬到了顶层",
	"client_updates":  "检查更新去掉了",
}

// Wiring 是组装根（app）告诉配置检查的事：本程序有哪些平台（每个平台的转换器吃什么格式）、有哪些客户端。
// 零值表示都不知道：不查平台名、客户端名。
type Wiring struct {
	Platforms map[string][]llm.Format // 平台名 → 它的转换器吃的上游格式
	Clients   map[string]bool         // 客户端名
}

// Unknown 是平台或客户端 name 不在本程序里的错误：列出有哪些（have，要排好序）。
func Unknown(what, name string, have []string) error {
	return fmt.Errorf("%s %s 不在本程序里（有 %s）", what, name, strings.Join(have, "、"))
}

// PlatformNames 是全部平台名，按字母排。
func (w Wiring) PlatformNames() []string { return slices.Sorted(maps.Keys(w.Platforms)) }

// ClientNames 是全部客户端名，按字母排。
func (w Wiring) ClientNames() []string { return slices.Sorted(maps.Keys(w.Clients)) }

// DefaultListen 是 rosetta.yaml 没写 listen 时听的地址（用户 11-27 定 3000，11-30 改 8080：替换 sub2api，用它原来的端口）。主进程（core/master）也用它。
const DefaultListen = "127.0.0.1:8080"

// Parse 解析宿主的顶层键并检查。不认识的键报错，带行号。w 见 Wiring。
func Parse(dir string, nodes map[string]*yaml.Node, w Wiring) (*Config, error) {
	// MaxConcurrency、MaxRetryTotal、RetryBudgetRatio 先填默认值再解码：没写时用默认值，写 0 表示不限（fill 补不了，因为 0 是合法值）。
	// listen、session_affinity 同理：没写时用 DefaultListen、开。
	c := &Config{Listen: DefaultListen, SessionAffinity: true, Limits: Limits{MaxConcurrency: Defaults.MaxConcurrency,
		MaxRetryTotal: Defaults.MaxRetryTotal, RetryBudgetRatio: Defaults.RetryBudgetRatio}}
	targets := map[string]any{"listen": &c.Listen, "database": &c.Database, "platforms": &c.Platforms, "clients": &c.Clients,
		"limits": &c.Limits, "transport": &c.Transport, "strategy": &c.Strategy, "rebind_on": &c.RebindOn,
		"session_ttl": &c.SessionTTL, "session_affinity": &c.SessionAffinity, "drain": &c.Drain, "drain_timeout": &c.DrainTimeout}
	for _, k := range Keys {
		n, ok := nodes[k]
		if !ok {
			continue
		}
		if err := decodeStrict(n, targets[k], k); err != nil {
			return nil, err
		}
	}
	for name, n := range c.Clients { // 写成空（null、{}）当没写
		switch {
		case (n.Kind == yaml.ScalarNode && n.Tag == "!!null") || (n.Kind == yaml.MappingNode && len(n.Content) == 0):
			c.Clients[name] = yaml.Node{}
		case n.Kind != yaml.MappingNode:
			return nil, fmt.Errorf("%sclients 里 %s 的设置要写成映射（键: 值）", lineText(n.Line), name)
		}
	}
	// 平台改名的兼容：旧平台名在 rosetta.yaml 里仍按新平台读；新名已写时保留新名。
	for old, name := range map[string]string{"bailian": "aliyun", "kimi": "moonshot", "zhipu": "zai"} {
		if ps, ok := c.Platforms[old]; ok {
			if _, exists := c.Platforms[name]; !exists {
				c.Platforms[name] = ps
			}
			delete(c.Platforms, old)
		}
	}
	c.fill()
	if c.Database != "" && !filepath.IsAbs(c.Database) {
		c.Database = filepath.Join(dir, c.Database)
	}
	return c, errors.Join(c.check(), errors.Join(c.checkNames(w)...))
}

// checkNames 查平台名、客户端名要在本程序里（Wiring 知道的时候）；count_tokens 只能写 local 或 upstream，
// 写 upstream 的平台要有吃 claude 格式的转换器。
func (c *Config) checkNames(w Wiring) []error {
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(c.Platforms)) {
		p := c.Platforms[name]
		fs, ok := w.Platforms[name]
		if w.Platforms != nil && !ok {
			errs = append(errs, fmt.Errorf("platforms：%w", Unknown("平台", name, w.PlatformNames())))
			continue
		}
		switch {
		case p.CountTokens != "" && p.CountTokens != CountLocal && p.CountTokens != CountUpstream:
			errs = append(errs, fmt.Errorf("platforms：%s 的 count_tokens 要写 local 或 upstream，不能写 %q", name, p.CountTokens))
		case p.CountTokens == CountUpstream && ok && !slices.Contains(fs, llm.FormatClaude):
			errs = append(errs, fmt.Errorf("platforms：%s 的 count_tokens 写了 upstream，只有吃 claude 格式的平台能转发", name))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(c.Clients)) {
		if w.Clients != nil && !w.Clients[name] {
			errs = append(errs, fmt.Errorf("clients：%w", Unknown("客户端", name, w.ClientNames())))
		}
	}
	return errs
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
	if t == reflect.TypeFor[yaml.Node]() || t == reflect.TypeFor[PlatformSettings]() {
		return nil // 原样留着的节点：由选项声明查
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
	if c.Strategy == "" {
		c.Strategy = DefaultStrategy
	}
	if c.RebindOn == "" {
		c.RebindOn = DefaultRebindOn
	}
	if c.SessionTTL == 0 {
		c.SessionTTL = DefaultSessionTTL
	}
	if c.Drain <= 0 {
		c.Drain = DefaultDrain
	}
	if c.DrainTimeout <= 0 {
		c.DrainTimeout = DefaultDrainTimeout
	}
}

// check 查限制、会话和交班的写法。
func (c *Config) check() error {
	var errs []error
	if c.Strategy != store.RoutingFillFirst && c.Strategy != store.RoutingRoundRobin && c.Strategy != store.RoutingWeightedRoundRobin {
		errs = append(errs, fmt.Errorf("strategy 要写 %s、%s 或 %s，不能写 %q", store.RoutingFillFirst, store.RoutingRoundRobin,
			store.RoutingWeightedRoundRobin, c.Strategy))
	}
	if c.RebindOn != store.RoutingRebindAny && c.RebindOn != store.RoutingRebindQuota && c.RebindOn != store.RoutingRebindNever {
		errs = append(errs, fmt.Errorf("rebind_on 要写 %s、%s 或 %s，不能写 %q", store.RoutingRebindAny, store.RoutingRebindQuota,
			store.RoutingRebindNever, c.RebindOn))
	}
	if c.SessionTTL < 0 {
		errs = append(errs, fmt.Errorf("session_ttl 不能是负数，写了 %v", c.SessionTTL))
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
	return errors.Join(errs...)
}

// lineText 写“第 N 行：”；不知道行号时写空串。
func lineText(line int) string {
	if line <= 0 {
		return ""
	}
	return fmt.Sprintf("第 %d 行：", line)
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
