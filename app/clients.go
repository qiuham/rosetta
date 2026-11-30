package app

import (
	"cmp"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"rosetta/config"
	"rosetta/core"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/llm/reg"
	"rosetta/sdk/plugin"
)

// 客户端插件（docs/plan-inbound.md）：一种客户端（Claude Code、Codex……）的接法，和上游插件对称。
// 客户端插件登记客户端转换器（reg.Client），选项嵌 llm.ClientCommon：地址（paths）、密钥位置（key_from）、模型列表地址（models_paths）。
// 网关按选项拼入口（core.Entry，一个地址一个），装进快照；插件设置改了，下一次拼快照入口就跟着换，不用重启。

// clientOwners 是登记了客户端转换器的插件类型。上游插件表 plugins 不收它们。
var clientOwners = func() map[string]bool {
	m := map[string]bool{}
	for _, e := range clientRegistry {
		m[e.Plugin] = true
	}
	return m
}()

// clientPluginInfo 是一个客户端插件：元数据加上它的客户端转换器（按名字排序）。
type clientPluginInfo struct {
	reg.Plugin
	convs []*reg.ClientConv
}

// clientPlugins 按插件类型汇总客户端转换器；clientRegistryErr 是不自洽的地方（转换器的插件没登记元数据）。
var clientPlugins, clientRegistryErr = func() (map[string]*clientPluginInfo, error) {
	m := map[string]*clientPluginInfo{}
	for _, p := range pluginMeta {
		if clientOwners[p.Name] {
			m[p.Name] = &clientPluginInfo{Plugin: p}
		}
	}
	var errs []error
	for i := range clientRegistry {
		e := &clientRegistry[i]
		p, ok := m[e.Plugin]
		if !ok {
			errs = append(errs, fmt.Errorf("客户端转换器 %s 的插件 %s 没有登记元数据（reg.Plugin）", e.Name, e.Plugin))
			continue
		}
		p.convs = append(p.convs, e)
	}
	return m, errors.Join(errs...)
}()

// metaOf 是插件类型 typ 的元数据（上游插件、客户端插件都查）；程序里没有时是 nil。
func metaOf(typ string) *reg.Plugin {
	if p := plugins[typ]; p != nil {
		return &p.Plugin
	}
	if p := clientPlugins[typ]; p != nil {
		return &p.Plugin
	}
	return nil
}

// clientPluginIDs 是本程序里全部客户端插件的编号，按插件的 Order 排（一样的按类型）。入口冲突时排前面的先占。
func clientPluginIDs(cfg *config.Config) []string {
	out := slices.DeleteFunc(cfg.PluginIDs(), func(id string) bool { return clientPlugins[cfg.PluginTypes[id]] == nil })
	slices.SortStableFunc(out, func(a, b string) int {
		ta, tb := cfg.PluginTypes[a], cfg.PluginTypes[b]
		return cmp.Or(cmp.Compare(clientPlugins[ta].Order, clientPlugins[tb].Order), cmp.Compare(ta, tb))
	})
	return out
}

// clientOptions 按两层合出客户端转换器 e 的选项：转换器默认值（第 1 层，official.yaml）→ 插件设置（第 2 层，只留 e 声明了的键）。
// 客户端插件没有号，所以没有第 3 层。
func clientOptions(cfg *config.Config, id string, e *reg.ClientConv) (any, error) {
	layers, err := settingsLayer(cfg, id, optionKeysOf("client/"+e.Name, e.Schema))
	if err != nil {
		return nil, err
	}
	o, err := e.Load(layers...)
	if err != nil {
		return nil, fmt.Errorf("插件 %s 的设置（客户端转换器 %s）：%w", id, e.Name, err)
	}
	return o, nil
}

// clientCommon 取出选项里的 llm.ClientCommon；登记的选项结构没嵌它时是 nil。
func clientCommon(o any) *llm.ClientCommon {
	if c, ok := o.(interface{ ClientOptions() *llm.ClientCommon }); ok {
		return c.ClientOptions()
	}
	return nil
}

// reservedPaths 是网关自己的地址：客户端插件的地址不能和它们撞（管理接口、健康检查、状态、同步）。
var reservedPaths = []string{"/api/", "GET /healthz", "GET /status", "POST /sync"}

// entryTable 是一份配置拼出的入口：交给核心的入口，每个入口的操作，模型列表的地址。
type entryTable struct {
	entries   []core.Entry
	ops       map[string]string         // 入口路径 → 操作（plugin.Operator 说的，例 count_tokens）；对话是空串
	models    map[string][]modelClient  // 模型列表地址 → 写了它的客户端，按插件的先后
	harnesses map[string][]*reg.Harness // 入口路径 → 它的插件适用的客户端（harnessesOf），认请求是哪个客户端发的
	// modelsMux 只用来按请求找模型列表地址（Handler 返回的 pattern 是 models 的键），处理不用它的。
	modelsMux *http.ServeMux
}

// modelsAt 是请求 r 对上的模型列表地址的客户端（当前快照的）；不是模型列表地址时是 nil。
func (g *Gateway) modelsAt(r *http.Request) []modelClient {
	t := g.entries.Load()
	if t == nil {
		return nil
	}
	if _, p := t.modelsMux.Handler(r); p != "" {
		return t.models[p]
	}
	return nil
}

// clientConvs 是交给核心的客户端转换器：实现名 → 实现。
func clientConvs() map[string]core.Client[ir.Request, ir.Event] {
	out := make(map[string]core.Client[ir.Request, ir.Event], len(clientRegistry))
	for _, e := range clientRegistry {
		out[e.Name] = e.Client
	}
	return out
}

// clientConvByName 是客户端转换器按实现名查。
var clientConvByName = func() map[string]*reg.ClientConv {
	m := make(map[string]*reg.ClientConv, len(clientRegistry))
	for i := range clientRegistry {
		m[clientRegistry[i].Name] = &clientRegistry[i]
	}
	return m
}()

// modelClient 是写了某个模型列表地址的客户端转换器。
type modelClient struct {
	lister plugin.ModelLister
	common *llm.ClientCommon
	client core.Client[ir.Request, ir.Event]
}

// buildEntries 按客户端插件的选项拼入口：每个客户端转换器的每个地址一个入口，模型列表的地址按地址归拢。
// 查：选项要嵌 llm.ClientCommon；地址不许重复、不许和网关自己的地址撞（http.ServeMux 的写法里撞了也算），不许在 /api/ 下；
// 写了模型列表地址的转换器要实现 plugin.ModelLister。撞了的地址先不用，别的照常（拼快照时只记 Warn）。
func buildEntries(cfg *config.Config) (*entryTable, error) {
	b := &entryBuilder{t: &entryTable{ops: map[string]string{}, models: map[string][]modelClient{}, harnesses: map[string][]*reg.Harness{},
		modelsMux: http.NewServeMux()},
		mux: http.NewServeMux(), owner: map[string]string{}}
	for _, p := range reservedPaths {
		b.claim(p, rosettaItself)
	}
	for _, id := range clientPluginIDs(cfg) {
		for _, e := range clientPlugins[cfg.PluginTypes[id]].convs {
			b.add(cfg, id, e)
		}
	}
	return b.t, errors.Join(b.errs...)
}

// rosettaItself 是网关自己的地址的占用者（报错用）。
const rosettaItself = "rosetta 自己"

// entryBuilder 是 buildEntries 拼到一半的样子：拼好的表、试登记用的 mux、每个地址被谁占了、攒下的错误。
type entryBuilder struct {
	t     *entryTable
	mux   *http.ServeMux
	owner map[string]string
	errs  []error
}

// claim 占住地址 pattern；在 /api/ 下、和占过的重复或撞了时记错误，返回假。
func (b *entryBuilder) claim(pattern, who string) bool {
	if prev, dup := b.owner[pattern]; dup {
		b.errs = append(b.errs, fmt.Errorf("地址 %s 写了两次：%s 和 %s", pattern, prev, who))
		return false
	}
	if who != rosettaItself && strings.HasPrefix(pathOf(pattern), "/api/") {
		b.errs = append(b.errs, fmt.Errorf("%s 的地址 %s：/api/ 下是管理接口，不能用", who, pattern))
		return false
	}
	if err := tryHandle(b.mux, pattern); err != nil {
		b.errs = append(b.errs, fmt.Errorf("%s 的地址 %s：%w", who, pattern, err))
		return false
	}
	b.owner[pattern] = who
	return true
}

// add 加上插件 id 的客户端转换器 e 的入口和模型列表地址。
func (b *entryBuilder) add(cfg *config.Config, id string, e *reg.ClientConv) {
	who := fmt.Sprintf("插件 %s（客户端转换器 %s）", id, e.Name)
	o, err := clientOptions(cfg, id, e)
	if err != nil {
		b.errs = append(b.errs, err)
		return
	}
	c := clientCommon(o)
	if c == nil {
		b.errs = append(b.errs, fmt.Errorf("%s 的选项没有嵌 llm.ClientCommon", who))
		return
	}
	op, _ := e.Client.(plugin.Operator)
	hs := harnessesOf(cfg, id)
	for _, p := range c.Paths {
		if !b.claim(p, who) {
			continue
		}
		b.t.entries = append(b.t.entries, core.Entry{Path: p, Client: e.Name, Opts: o})
		b.t.harnesses[p] = hs
		if op != nil {
			b.t.ops[p] = op.Op(pathOf(p))
		}
	}
	lister, ok := e.Client.(plugin.ModelLister)
	if len(c.ModelsPaths) > 0 && !ok {
		b.errs = append(b.errs, fmt.Errorf("%s 写了模型列表地址，但它不会写模型列表（没实现 plugin.ModelLister）", who))
		return
	}
	for _, p := range c.ModelsPaths {
		if len(b.t.models[p]) == 0 {
			if !b.claim(p, who) {
				continue
			}
			b.t.modelsMux.Handle(p, http.NotFoundHandler())
		}
		b.t.models[p] = append(b.t.models[p], modelClient{lister: lister, common: c, client: e.Client})
	}
}

// pathOf 是“方法 路径”写法里的路径（没写方法时整个是路径）。例：POST /v1/messages → /v1/messages。
func pathOf(pattern string) string {
	if _, p, ok := strings.Cut(pattern, " "); ok {
		return p
	}
	return pattern
}

// tryHandle 在 mux 上试登记 pattern。写法不对、和已有的撞了时 http.ServeMux 会 panic，这里换成错误。
func tryHandle(mux *http.ServeMux, pattern string) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%v", r)
		}
	}()
	mux.Handle(pattern, http.NotFoundHandler())
	return nil
}

// checkClients 是配置加载时对客户端插件设置的检查（checkOptions 调）：不许写 base_url、count_tokens（那是上游插件的），
// 键要是转换器声明了的，选项能加载、校验，拼出的入口不冲突。
func checkClients(cfg *config.Config) error {
	if err := errors.Join(clientRegistryErr, harnessErr); err != nil {
		return err
	}
	var errs []error
	for _, id := range clientPluginIDs(cfg) {
		if cfg.SettingsOf(id).HostSettings != (config.HostSettings{}) {
			errs = append(errs, fmt.Errorf("插件 %s 是客户端插件，设置里不能写 base_url、count_tokens", id))
		}
		var keys []map[string]bool
		for _, e := range clientPlugins[cfg.PluginTypes[id]].convs {
			keys = append(keys, optionKeysOf("client/"+e.Name, e.Schema))
		}
		if err := unknownKeysOf(cfg, id, keys); err != nil {
			errs = append(errs, err)
		}
	}
	if _, err := buildEntries(cfg); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// keyOf 按入口 e 的密钥位置（llm.ClientCommon.KeyFrom）从请求 r 读出 rosetta 的密钥，和这几个请求头（转给上游前要去掉）。
// e 为 nil（网关自己的地址：状态、同步）或没写密钥位置时照以前：X-Api-Key，或 Authorization: Bearer。
func keyOf(r *http.Request, c *llm.ClientCommon) (key string, headers []string) {
	if c == nil || len(c.KeyFrom) == 0 {
		c = defaultKeyFrom
	}
	for _, k := range c.KeyFrom {
		if k.Header != "" {
			headers = append(headers, k.Header)
		}
	}
	return c.Key(r.Header.Get, r.URL.Query().Get), headers
}

// defaultKeyFrom 是网关自己的地址读密钥的位置。
var defaultKeyFrom = &llm.ClientCommon{KeyFrom: []llm.KeySource{{Header: "X-Api-Key"}, {Header: "Authorization", Scheme: "Bearer"}}}

// harnessOf 认请求 r（从入口 path 进来的）是哪个客户端发的（detectHarness）；认不出是空串。
func (g *Gateway) harnessOf(path string, r *http.Request) string {
	if t := g.entries.Load(); t != nil {
		return detectHarness(t.harnesses[path], r.Header)
	}
	return ""
}

// ClientPaths 是每个客户端插件现在接的地址（插件编号 → 当前快照的入口地址，按插件设置里的先后）：插件页显示。
func (g *Gateway) ClientPaths() map[string][]string {
	out := map[string][]string{}
	t := g.entries.Load()
	if t == nil {
		return out
	}
	cfg := g.Loader.Current()
	for _, e := range t.entries {
		if c := clientConvByName[e.Client]; c != nil {
			id := cfg.IDOfType(c.Plugin)
			out[id] = append(out[id], e.Path)
		}
	}
	return out
}
