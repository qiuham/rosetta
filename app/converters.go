package app

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"

	"rosetta/account"
	"rosetta/admin"
	"rosetta/config"
	"rosetta/core"
	"rosetta/platform"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/llm/reg"
	"rosetta/sdk/opt"
)

// 业务包只通过登记表 registry、pluginMeta（registry_gen.go，convgen 生成）认识插件和转换器：按名字找、按插件汇总，不按名字写分支。

// convByName 是登记表按实现名查。
var convByName = func() map[string]*reg.UpstreamConv {
	m := make(map[string]*reg.UpstreamConv, len(registry))
	for i := range registry {
		m[registry[i].Name] = &registry[i]
	}
	return m
}()

// pluginInfo 是一个插件（照 CPA 的 provider）：元数据加上从它的转换器汇总来的信息。
// 例：anthropic 有 anthropic-sub（oauth）和 anthropic-key（apikey）；deepseek 有 deepseek-claude、deepseek-chat、deepseek-responses
// （号上选格式）。
type pluginInfo struct {
	reg.Plugin
	executor string                // 号的凭据、模型清单归哪种执行器（anthropic、openai、google、deepseek）
	convs    []*reg.UpstreamConv   // 它的转换器，按名字排序
	formats  []llm.Format          // 转换器吃的上游格式；几种时号上要选
	auths    []account.Auth        // 收哪些认证方式，按 knownAuths 的顺序
	fixed    []string              // 转换器自己写的固定头（并集）：号的请求头里写了就报错
	baseURLs map[llm.Format]string // 默认地址（转换器登记的），按格式；例 deepseek 的 claude 格式带 /anthropic
	http1    bool                  // 只用 HTTP/1.1 连上游：执行器自己的请求（令牌、模型清单）也用 HTTP/1.1 的连接池
}

// baseURL 是插件 p 在格式 f 下的默认地址；f 为空且插件只有一种格式时用它的。没有时是空串。
func (p *pluginInfo) baseURL(f string) string {
	if f == "" && len(p.formats) == 1 {
		f = string(p.formats[0])
	}
	return p.baseURLs[llm.Format(f)]
}

// knownAuths 是业务包认识的认证方式，按这个顺序列。
var knownAuths = []account.Auth{account.AuthOAuth, account.AuthAPIKey}

// plugins 按插件类型（reg.Plugin.Name）汇总登记表；registryErr 是登记表不自洽的地方（转换器的插件没登记元数据、插件没有转换器、
// 同一个插件的执行器不一致、同一个格式的默认地址不一致、平台写得不对）。New 和 LoadConfig 先查它。
// 号、插件设置、请求记录记的是插件编号（config.Config.PluginTypes 对上类型），查这张表用 pluginOf。
var plugins, registryErr = func() (map[string]*pluginInfo, error) {
	m := map[string]*pluginInfo{}
	for _, p := range pluginMeta {
		if !clientOwners[p.Name] { // 客户端插件另在 clientPlugins（clients.go）
			m[p.Name] = &pluginInfo{Plugin: p}
		}
	}
	var errs []error
	for i := range registry {
		e := &registry[i]
		p, ok := m[e.Plugin]
		switch {
		case !ok:
			errs = append(errs, fmt.Errorf("转换器 %s 的插件 %s 没有登记元数据（reg.Plugin）", e.Name, e.Plugin))
			continue
		case p.executor != "" && p.executor != e.Executor:
			errs = append(errs, fmt.Errorf("插件 %s 的转换器执行器不一致：%s 和 %s", e.Plugin, p.executor, e.Executor))
		case slices.Contains(p.formats, e.Format) && p.baseURLs[e.Format] != e.BaseURL:
			errs = append(errs, fmt.Errorf("插件 %s 的 %s 格式转换器默认地址不一致：%q 和 %q", e.Plugin, e.Format, p.baseURLs[e.Format], e.BaseURL))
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
			errs = append(errs, fmt.Errorf("插件 %s 没有转换器", name))
		}
		for _, a := range knownAuths {
			if slices.ContainsFunc(p.convs, func(e *reg.UpstreamConv) bool { return e.Auth == string(a) }) {
				p.auths = append(p.auths, a)
			}
		}
		errs = append(errs, checkPlatforms(p)...)
	}
	_, _, err := buildCatalog(m)
	return m, errors.Join(append(errs, err)...)
}()

// platformCatalog 是平台目录（暂定名，用户 11-27 定）：框架预置的平台（platform.Catalog），后面接本程序里的插件带来的平台
// （reg.Plugin.NewPlatforms，按插件的先后：Order，一样的按类型）。插件页改适用平台从这里选；网页按平台显示、添加账号第 1 步都用它。
// platformByName 是同一份按平台名查。
var platformCatalog, platformByName, _ = buildCatalog(plugins)

// buildCatalog 是插件 m（插件类型 → 插件）的平台目录，见 platformCatalog。插件带来的平台和目录里已有的重名时报错
// （先登记的留着）。
func buildCatalog(m map[string]*pluginInfo) ([]reg.Platform, map[string]*reg.Platform, error) {
	list := slices.Clone(platform.Catalog)
	var errs []error
	types := slices.SortedFunc(maps.Keys(m), func(a, b string) int {
		return cmp.Or(cmp.Compare(m[a].Order, m[b].Order), cmp.Compare(a, b))
	})
	for _, t := range types {
		for _, pf := range m[t].NewPlatforms {
			if slices.ContainsFunc(list, func(x reg.Platform) bool { return x.Name == pf.Name }) {
				errs = append(errs, fmt.Errorf("插件 %s 带来的平台 %q 在平台目录里已经有了，写进 Platforms 引用就行", t, pf.Name))
				continue
			}
			list = append(list, pf)
		}
	}
	by := make(map[string]*reg.Platform, len(list))
	for i := range list {
		by[list[i].Name] = &list[i]
	}
	return list, by, errors.Join(errs...)
}

// applicable 是插件 id 现在的适用平台（平台名）：插件页改过的（state.json）去掉平台目录里已经没有的；没改过、或改过的全都没了时
// 是插件声明的。读插件目录出错时返回错误。
func applicable(cfg *config.Config, id string) ([]string, error) {
	p, ok := pluginOf(cfg, id)
	if !ok {
		return nil, unknownPlugin(cfg, id)
	}
	stateMu.Lock()
	st, err := readState(cfg.Compile.Plugins)
	stateMu.Unlock()
	if err != nil {
		return nil, err
	}
	var names []string
	if s := st.Plugins[id]; s != nil {
		names = effectiveNames(s.Platforms)
	}
	if len(names) == 0 {
		return p.Platforms, nil
	}
	return names, nil
}

// effectiveNames 是改过的适用平台里平台目录还有的那些（插件卸载了，它声明的平台就从目录里没了）。
func effectiveNames(names []string) []string {
	var out []string
	for _, n := range names {
		if platformByName[n] != nil {
			out = append(out, n)
		}
	}
	return out
}

// pluginOf 是插件编号 id 的插件（按 cfg.PluginTypes 对上类型）。没有时 ok 为假。
func pluginOf(cfg *config.Config, id string) (*pluginInfo, bool) {
	p, ok := plugins[cfg.PluginTypes[id]]
	return p, ok
}

// platformColor 是平台主色的写法：#rrggbb。
var platformColor = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

// checkPlatforms 查插件 p 的适用平台：至少一个，不重复，每个都在平台目录里（预置的或插件自己带来的）；
// 带来的平台名字合规矩、有显示名、颜色是 #rrggbb。
func checkPlatforms(p *pluginInfo) []error {
	if len(p.Platforms) == 0 {
		return []error{fmt.Errorf("插件 %s 没有写适用平台（reg.Plugin 的 Platforms）", p.Name)}
	}
	var errs []error
	for _, pf := range p.NewPlatforms {
		where := fmt.Sprintf("插件 %s 带来的平台 %q", p.Name, pf.Name)
		switch {
		case !pluginName.MatchString(pf.Name):
			errs = append(errs, fmt.Errorf("%s：名字要小写字母开头，只用小写字母、数字、下划线，最多 32 个字符", where))
		case pf.Title == "":
			errs = append(errs, fmt.Errorf("%s 没有显示名（Title）", where))
		case !platformColor.MatchString(pf.Color):
			errs = append(errs, fmt.Errorf("%s 的颜色 %q 要写成 #rrggbb", where, pf.Color))
		}
	}
	seen := map[string]bool{}
	for _, n := range p.Platforms {
		known := slices.ContainsFunc(platform.Catalog, func(x reg.Platform) bool { return x.Name == n }) ||
			slices.ContainsFunc(p.NewPlatforms, func(x reg.Platform) bool { return x.Name == n })
		switch {
		case seen[n]:
			errs = append(errs, fmt.Errorf("插件 %s 的适用平台 %q 重复", p.Name, n))
		case !known:
			errs = append(errs, fmt.Errorf("插件 %s 的适用平台 %q 不在平台目录里（目录里没有的平台写进 NewPlatforms）", p.Name, n))
		}
		seen[n] = true
	}
	return errs
}

// platformOf 是号 a 的平台名：号写的那个；号没写、插件只声明了一个平台时是它。不看插件页改的适用平台：号建好以后平台就是号的事实
// （适用平台只管建号时能选哪些）。
func platformOf(p *pluginInfo, a account.Account) string {
	if a.Platform == "" && len(p.Platforms) == 1 {
		return p.Platforms[0]
	}
	return a.Platform
}

// checkPlatform 查号 a 写的平台在插件 a.Plugin 现在的适用平台里（applicable）：只有一个适用平台时可以不写；几个时要写其中一个。
func checkPlatform(cfg *config.Config, p *pluginInfo, a account.Account) error {
	names, err := applicable(cfg, a.Plugin)
	if err != nil {
		return err
	}
	if (a.Platform == "" && len(names) == 1) || slices.Contains(names, a.Platform) {
		return nil
	}
	if a.Platform == "" {
		return fmt.Errorf("请选择平台：%s", strings.Join(names, "、"))
	}
	return fmt.Errorf("插件 %s 不适用平台 %q，只适用 %s", p.Title, a.Platform, strings.Join(names, "、"))
}

// pluginIDs 是本程序里全部上游插件的编号，按插件的 Order 排（一样的按类型）：网页上插件的先后都照它。
// 客户端插件的编号见 clientPluginIDs。
func pluginIDs(cfg *config.Config) []string {
	out := slices.DeleteFunc(cfg.PluginIDs(), func(id string) bool { return plugins[cfg.PluginTypes[id]] == nil })
	sort.SliceStable(out, func(i, j int) bool {
		a, b := cfg.PluginTypes[out[i]], cfg.PluginTypes[out[j]]
		if x, y := plugins[a].Order, plugins[b].Order; x != y {
			return x < y
		}
		return a < b
	})
	return out
}

// unknownPlugin 是号、接口写的上游插件 id 不在本程序里的错误（列出的是能加号的上游插件）。
func unknownPlugin(cfg *config.Config, id string) error {
	return config.UnknownPlugin(id, slices.Sorted(slices.Values(pluginIDs(cfg))))
}

// Wiring 告诉配置检查：有哪些插件类型（上游插件和客户端插件），每个上游插件的转换器吃什么格式（从登记表汇总）；
// 插件编号从插件目录读（bindIDs）。
var Wiring = func() config.Wiring {
	w := config.Wiring{Plugins: map[string][]llm.Format{}, IDs: bindIDs, Moved: movedIDs}
	for name, p := range plugins {
		w.Plugins[name] = p.formats
	}
	for name := range clientPlugins {
		w.Plugins[name] = nil // 客户端插件没有上游格式：插件设置里不能写 count_tokens: upstream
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

// converterOf 是号 a 用的转换器：插件、认证方式对得上，插件有几种格式时格式也对得上。没有时返回错误（说给人听）。
// 例子：插件 anthropic 的 apikey 号用 anthropic-key，oauth 号用 anthropic-sub；deepseek 的 claude 格式号用 deepseek-claude。
func converterOf(cfg *config.Config, a account.Account) (*reg.UpstreamConv, error) {
	p, ok := pluginOf(cfg, a.Plugin)
	if !ok {
		return nil, unknownPlugin(cfg, a.Plugin)
	}
	for _, e := range p.convs {
		if e.Auth == string(a.Auth) && (len(p.formats) == 1 || string(e.Format) == a.Format) {
			return e, nil
		}
	}
	if !slices.Contains(p.auths, a.Auth) {
		return nil, fmt.Errorf("插件 %s 不支持 %s 账号，支持：%v", p.Title, a.Auth, p.auths)
	}
	return nil, fmt.Errorf("插件 %s 的接口格式须为 %s，不能是 %q", p.Title, formatList(p.formats), a.Format)
}

func formatList(fs []llm.Format) string {
	ss := make([]string, len(fs))
	for i, f := range fs {
		ss[i] = string(f)
	}
	return strings.Join(ss, " 或 ")
}

// resolved 是号 a 补上生效的地址：号写了用号的，否则插件设置的，否则插件这个格式的默认地址（转换器登记的，设计稿第零节的 3 层）。
// 例：DeepSeek 号、格式 claude、没写地址 → https://api.deepseek.com/anthropic。
func resolved(cfg *config.Config, a account.Account) account.Account {
	if a.BaseURL == "" {
		a.BaseURL = cfg.SettingsOf(a.Plugin).BaseURL
	}
	if p, ok := pluginOf(cfg, a.Plugin); ok && a.BaseURL == "" {
		a.BaseURL = p.baseURL(a.Format)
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

// pluginDocs 是管理接口 GET /api/plugins 的内容：每个插件的编号、名称、描述、适用平台（meta 里改过的，没改的用插件声明的）、
// 收的认证方式、格式、默认地址（按格式），按插件的 Order 排。
func pluginDocs(cfg *config.Config, meta map[string]editedMeta) []admin.PluginDoc {
	out := []admin.PluginDoc{}
	for _, id := range pluginIDs(cfg) {
		p, _ := pluginOf(cfg, id)
		m := meta[id]
		d := admin.PluginDoc{ID: id, Name: cmp.Or(m.name, p.Title), Type: p.Name, Note: m.note, BaseURLs: map[string]string{},
			Auths: enabledAuths(p, m.auths), SupportedAuths: p.auths, Formats: []string{}, Declared: p.Platforms}
		for f, u := range p.baseURLs {
			d.BaseURLs[string(f)] = u
		}
		names := effectiveNames(m.platforms)
		if len(names) == 0 {
			names = d.Declared
		}
		for _, n := range names {
			if pf := platformByName[n]; pf != nil {
				d.Platforms = append(d.Platforms, platformDoc(*pf))
			}
		}
		if len(p.formats) > 1 {
			for _, f := range p.formats {
				d.Formats = append(d.Formats, string(f))
			}
		}
		for _, e := range p.convs {
			d.Converters = append(d.Converters, e.Name)
		}
		out = append(out, d)
	}
	return out
}

// enabledAuths 是插件 p 勾上的认证方式：picked（state.json 记的）里插件实现了的，按实现了的先后；没记时是实现了的全部。
func enabledAuths(p *pluginInfo, picked []string) []account.Auth {
	if picked == nil {
		return p.auths
	}
	out := []account.Auth{}
	for _, a := range p.auths {
		if slices.Contains(picked, string(a)) {
			out = append(out, a)
		}
	}
	return out
}

// platformDoc 是平台 pf 给网页的样子。
func platformDoc(pf reg.Platform) admin.PlatformDoc {
	return admin.PlatformDoc{Name: pf.Name, Title: pf.Title, Icon: pf.Icon, IconDark: pf.IconDark, Color: pf.Color}
}

// platformDocs 是平台目录给网页的样子（GET /api/platforms）。
func platformDocs() []admin.PlatformDoc {
	out := make([]admin.PlatformDoc, 0, len(platformCatalog))
	for _, pf := range platformCatalog {
		out = append(out, platformDoc(pf))
	}
	return out
}

// converterDocs 是管理接口 GET /api/converters 的内容：登记表里每个转换器的选项 Schema 和第 1 层默认值，按名字排序。
// 转换器的插件写插件编号。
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
		out = append(out, admin.Converter{Name: e.Name, Plugin: cfg.IDOfType(e.Plugin), Auth: account.Auth(e.Auth), Format: string(e.Format), Schema: s, Defaults: d,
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
		out = append(out, admin.Converter{Name: e.Name, Plugin: cfg.IDOfType(e.Plugin), Format: string(e.Format), Schema: s, Defaults: d})
	}
	return out, nil
}

// originalsOf 是转换器 e 的 original 字段的原文（opt.Originals）：按插件设置合好的选项读资源（加载配置时读好的）。
// 没有这种字段、插件没装、选项不对、没有资源时是 nil。
func originalsOf(cfg *config.Config, e *reg.UpstreamConv) json.RawMessage {
	id := cfg.IDOfType(e.Plugin)
	if id == "" {
		return nil
	}
	o, err := options(cfg, e, account.Account{Plugin: id}, resourcesOf(cfg))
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

// ClientVersion 是 rosetta 照的官方客户端 client 的版本：模拟它的插件（reg.Plugin.Client）的转换器第 1 层默认值的
// client_version（official.yaml 写的）。没有插件模拟它时是空串。检查更新（rosetta official check、网页）用它。
// 例：ClientVersion("Claude Code") = "2.1.331"。
func ClientVersion(client string) string {
	for _, e := range registry {
		if p := plugins[e.Plugin]; p != nil && p.Client == client && e.Version != "" {
			return e.Version
		}
	}
	return ""
}
