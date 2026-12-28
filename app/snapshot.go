package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"path"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"rosetta/sdk/cred"

	"go.yaml.in/yaml/v3"

	"rosetta/account"
	"rosetta/admin"
	"rosetta/auth"
	"rosetta/catalog"
	"rosetta/config"
	"rosetta/core"
	"rosetta/pool"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/reg"
	"rosetta/sdk/opt"
	"rosetta/store"
)

// poolName 是快照里唯一的池（暂定名）：全部号的节点都在里面，路由按节点接的模型（Node.Keys）和优先级（Node.Tier）挑，
// 不再按上游分池（用户 11-26 定，照 CPA）。
const poolName = "accounts"

// checkOptions 是配置加载时的检查：写了插件设置（第 2 层）的插件，要能按它的每个转换器加载、校验。
// 不过就整份配置不生效，旧配置照用（设计稿 6.2）。
// 没写插件设置的插件也按默认值加载一次，只为读进它要的资源（官方原文，放在配置目录的 resources/）；缺资源不算配置错：
// 没用这个插件的人不用放它的资源。用它的号这时设置不对，先不用（拼快照时记 Warn；加号、rosetta check 报出缺哪个资源）。
func checkOptions(cfg *config.Config) error {
	if registryErr != nil {
		return registryErr
	}
	errs := []error{checkClients(cfg)}
	for _, name := range pluginIDs(cfg) {
		_, written := cfg.Settings[name]
		p, _ := pluginOf(cfg, name)
		if err := unknownKeys(cfg, name, p); err != nil {
			errs = append(errs, err)
		}
		for _, e := range p.convs {
			if _, err := options(cfg, e, account.Account{Plugin: name}, loadResources(cfg)); err != nil && written {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// options 按三层合出号 a 用转换器 e 时的选项（设计稿 ux-redesign-draft.md 第零节）：转换器默认值（第 1 层，含 official.yaml 的
// client_version）→ 插件设置（第 2 层，rosetta.yaml 的 plugin_settings）→ 号的设置（第 3 层，a.Options，YAML 或 JSON）。
// 错误表按行合并（errtab），别的选项后层盖前层（opt.Load）。号的请求头（a.Headers，以前的写法）照旧叠进 headers 选项，
// 值里的 {version} 换成生效的版本号。合完整份再校验一次。a 为零值（只有插件名）时只合前两层。
//
// 选项里写的资源（opt.Resourced）由 res 给：加载配置时从配置目录读（loadResources），之后从读好的取（resourcesOf）。
// res 为 nil 时不读资源（执行器读的值用不到资源：没放资源也照样按插件设置刷新令牌）。
func options(cfg *config.Config, e *reg.UpstreamConv, a account.Account, res func(string) ([]byte, error)) (any, error) {
	layers, err := pluginLayer(cfg, a.Plugin, e)
	if err != nil {
		return nil, err
	}
	who := "插件 " + a.Plugin + " 的设置"
	if a.ID != "" {
		who = "号 " + a.ID + " 的设置"
		layers = append(layers, []byte(a.Options))
	}
	o, err := e.Load(layers...)
	if err != nil {
		return nil, fmt.Errorf("%s（转换器 %s）：%w", who, e.Name, err)
	}
	if res != nil {
		if err := setResources(o, res); err != nil {
			return nil, fmt.Errorf("%s（转换器 %s）：%w", who, e.Name, err)
		}
	}
	b, ok := o.(interface{ BaseOptions() *opt.Base })
	c, ok2 := o.(interface{ CommonOptions() *llm.Common })
	if !ok || !ok2 || len(a.Headers) == 0 {
		return o, nil
	}
	ver := c.CommonOptions().ClientVersion
	if e.Version == "" {
		ver = "" // 不带版本号的转换器（api key 号）：{version} 换成空串
	}
	base := b.BaseOptions()
	base.Headers = append(base.Headers, mapHeaders(a.Headers, ver)...)
	if v, ok := o.(opt.Validator); ok {
		if err := v.Validate(); err != nil {
			return nil, fmt.Errorf("%s（转换器 %s）：%w", who, e.Name, err)
		}
	}
	return o, nil
}

// pluginLayer 是第 2 层：插件设置里插件的选项，只留转换器 e 声明了的键（同一个插件的几个转换器共用插件设置，例：anthropic 的
// claude_code 只有 anthropic-sub 有，anthropic-key 不读它）。哪个转换器都没声明的键由 checkOptions 报错。没写时没有。
func pluginLayer(cfg *config.Config, plugin string, e *reg.UpstreamConv) ([][]byte, error) {
	return settingsLayer(cfg, plugin, optionKeys(e))
}

// settingsLayer 是插件 plugin 的设置里只留键 keys 的那些，写成一层 YAML（上游插件、客户端插件共用）。没写时没有。
func settingsLayer(cfg *config.Config, plugin string, keys map[string]bool) ([][]byte, error) {
	n := cfg.SettingsOf(plugin).Options
	if n.Kind == 0 {
		return [][]byte{nil}, nil
	}
	kept := yaml.Node{Kind: yaml.MappingNode, Tag: n.Tag, Line: n.Line, Column: n.Column}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if keys[n.Content[i].Value] {
			kept.Content = append(kept.Content, n.Content[i], n.Content[i+1])
		}
	}
	if len(kept.Content) == 0 {
		return [][]byte{nil}, nil
	}
	b, err := yaml.Marshal(&kept)
	if err != nil {
		return nil, err
	}
	return [][]byte{b}, nil
}

// optionKeys 是上游转换器 e 的选项的顶层键（Schema 的 properties）。
func optionKeys(e *reg.UpstreamConv) map[string]bool { return optionKeysOf(e.Name, e.Schema) }

// optionKeysOf 是选项 Schema 的顶层键（properties），按 name 记下，只算一次。name 要分得开上游转换器和客户端转换器
// （它们的名字可以一样，例 codex）：客户端转换器写 "client/<名字>"。
func optionKeysOf(name string, schema func() ([]byte, error)) map[string]bool {
	if k, ok := optKeys.Load(name); ok {
		return k.(map[string]bool)
	}
	keys := map[string]bool{}
	if b, err := schema(); err == nil {
		var s struct {
			Properties map[string]json.RawMessage `json:"properties"`
		}
		if json.Unmarshal(b, &s) == nil {
			for k := range s.Properties {
				keys[k] = true
			}
		}
	}
	optKeys.Store(name, keys)
	return keys
}

var optKeys sync.Map // 名字 → 顶层键

// unknownKeys 查插件设置里有没有这个插件的转换器都没声明的键（写错了的键）。
func unknownKeys(cfg *config.Config, plugin string, p *pluginInfo) error {
	keys := make([]map[string]bool, 0, len(p.convs))
	for _, e := range p.convs {
		keys = append(keys, optionKeys(e))
	}
	return unknownKeysOf(cfg, plugin, keys)
}

// unknownKeysOf 查插件设置里有没有 keys 里哪一组都没有的键。
func unknownKeysOf(cfg *config.Config, plugin string, keys []map[string]bool) error {
	n := cfg.SettingsOf(plugin).Options
	var errs []error
	for i := 0; i+1 < len(n.Content); i += 2 {
		k := n.Content[i]
		if !slices.ContainsFunc(keys, func(m map[string]bool) bool { return m[k.Value] }) {
			errs = append(errs, fmt.Errorf("插件 %s 的设置第 %d 行：字段 %s 没有声明", plugin, k.Line, k.Value))
		}
	}
	return errors.Join(errs...)
}

// pluginOptions 是插件 plugin 的 oauth 号的转换器在第 1、2 层合出的选项（不含号的设置，不读资源）。插件没有 oauth 号的转换器时是 nil。
// 执行器替号发的请求在号的转换器没有这些值、或还没有号（登录）时用它（accountSettings）。
func pluginOptions(cfg *config.Config, plugin string) (any, error) {
	p, ok := pluginOf(cfg, plugin)
	if !ok {
		return nil, unknownPlugin(cfg, plugin)
	}
	for _, e := range p.convs {
		if e.Auth == string(account.AuthOAuth) {
			return options(cfg, e, account.Account{Plugin: plugin}, nil)
		}
	}
	return nil, nil
}

// setResources 给选项交进它要的资源（opt.Resourced）。缺的报出资源名。
func setResources(o any, res func(string) ([]byte, error)) error {
	r, ok := o.(opt.Resourced)
	if !ok {
		return nil
	}
	got := map[string][]byte{}
	for _, name := range r.Resources() {
		b, err := res(name)
		if err != nil {
			return err
		}
		got[name] = b
	}
	return r.SetResources(got)
}

// loadResources 是加载配置时读资源：从配置目录的 resources/ 读（config.ReadResource），读到的记进 cfg.Resources，之后不再读文件。
func loadResources(cfg *config.Config) func(string) ([]byte, error) {
	return func(name string) ([]byte, error) {
		if b, ok := cfg.Resources[name]; ok {
			return b, nil
		}
		b, err := config.ReadResource(cfg.Dir, name)
		if err != nil {
			return nil, err
		}
		if cfg.Resources == nil {
			cfg.Resources = map[string][]byte{}
		}
		cfg.Resources[name] = b
		return b, nil
	}
}

// resourcesOf 是从加载时读好的资源取（拼快照、本地数 token 用）。
func resourcesOf(cfg *config.Config) func(string) ([]byte, error) {
	return func(name string) ([]byte, error) {
		if b, ok := cfg.Resources[name]; ok {
			return b, nil
		}
		return nil, fmt.Errorf("缺资源 %s（加载配置时没读到）", name)
	}
}

// mapHeaders 把号的头映射（值为空串表示不发，值里能写 {version}）换成 headers 选项，按名字排序。
func mapHeaders(m map[string]string, ver string) []opt.Header {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]opt.Header, 0, len(m))
	for _, k := range keys {
		v := m[k]
		if v == "" {
			out = append(out, opt.Header{Name: http.CanonicalHeaderKey(k), Delete: true})
			continue
		}
		out = append(out, opt.Header{Name: http.CanonicalHeaderKey(k), Value: cred.FillVersion(v, ver)})
	}
	return out
}

// Refresh 按当前的配置、账号、冷却、模型清单拼一份快照，交给核心。拼不成或核心不收时旧快照照用。
func (g *Gateway) Refresh() error {
	g.refreshMu.Lock()
	defer g.refreshMu.Unlock()
	return g.refresh(g.currentInputs(context.Background()))
}

// refresh 拼快照并记下拼它时的输入版本。调用方拿着 refreshMu。
func (g *Gateway) refresh(in *inputs) error {
	snap, nodes, entries := g.snapshot()
	snap.Version = g.version.Add(1)
	err := g.Core.Apply(snap)
	if err == nil {
		g.nodes.Store(&nodes)
		g.entries.Store(entries)
	}
	g.inputs.Store(in)
	return err
}

// weight 是号的节点的挑选权重：不接任何模型（例：新号的清单还没拉到）或暂停了是 0（不挑它），
// 节点照样在快照里，拉清单、刷新令牌、查额度用它的客户端；别的是 1。
func weight(a account.Account, keys []core.KeyMatch) uint32 {
	if len(keys) == 0 || a.Paused {
		return 0
	}
	return 1
}

// snapshot 拼一份快照：一个号一个节点，全在一个池里。节点接哪些模型（Keys、Except）由号的模型清单、白名单、别名、
// 排除模型算（keysOf），挑选的层（Tier）是号的优先级。号没迁移、插件或选项不对时这个号先不用（记 Warn）。
// 入口来自客户端插件的设置（buildEntries），路由见 routesOf。
func (g *Gateway) snapshot() (*core.Snapshot, map[string]nodeInfo, *entryTable) {
	cfg := g.Loader.Current()
	s := &core.Snapshot{Taken: g.now(), Pools: []core.Pool{{Name: poolName,
		Retry: core.RetryPolicy{MaxAttempts: cfg.Limits.MaxAttempts, MaxWait: cfg.Limits.MaxRetryWait,
			MaxTotal: cfg.Limits.MaxRetryTotal, BudgetRatio: cfg.Limits.RetryBudgetRatio,
			MaxWaitTotal: cfg.Limits.MaxWaitTotal, CredentialWait: 10 * time.Second},
		Timeouts: core.Timeouts{FirstByte: cfg.Limits.FirstByteTimeout, Idle: cfg.Limits.IdleTimeout}}}}
	nodes := map[string]nodeInfo{}
	ros := g.Rosters.Current(context.Background())
	rules, err := g.Store.RoutingRules(context.Background())
	if err != nil {
		g.log.Warn("读模型路由规则失败，按默认（全部账号同一层）挑号", "err", err)
		rules = nil
	}
	g.Pool.Sync()
	cool := map[string][]pool.Cooldown{}
	for _, cd := range g.Pool.Active() {
		cool[cd.Account] = append(cool[cd.Account], cd)
	}
	for _, a := range ros.Accounts() {
		if a.Plugin == "" {
			g.log.Warn("号还没迁移成插件，先不用（跑 rosetta migrate <配置目录>）", "account", a.ID)
			continue
		}
		a = resolved(cfg, a)
		e, err := converterOf(cfg, a)
		if err == nil {
			_, err = g.executorOf(a.Plugin)
		}
		if err != nil {
			g.log.Warn("号的插件不对，这个号先不用", "account", a.ID, "err", err)
			continue
		}
		o, err := options(cfg, e, a, resourcesOf(cfg))
		if err != nil {
			g.log.Warn("号的设置不对，这个号先不用", "account", a.ID, "err", err)
			continue
		}
		n := core.Node{ID: a.ID, Gen: a.Gen, Pool: poolName, Endpoint: core.Endpoint{BaseURL: a.BaseURL, HTTP1Only: e.HTTP1, Proxy: a.Proxy},
			Converter: e.Name, Opts: o, Weight: 1, Group: e.Name,
			NoCooldown: cfg.Limits.DisableCooling || cfg.SettingsOf(a.Plugin).DisableCooling || a.DisableCooling}
		if c, ok := o.(interface{ CommonOptions() *llm.Common }); ok {
			n.Keys, n.Except = g.keysOf(a, c.CommonOptions(), o)
		}
		n.Weight = weight(a, n.Keys)
		if cfg.SettingsOf(a.Plugin).CountTokens == config.CountUpstream && e.Format == llm.FormatClaude {
			n.Attrs = core.Attrs{"count": config.CountUpstream}
		}
		if listed, _ := g.Catalog.AccountModels(a); len(listed) > 0 {
			if n.Attrs == nil {
				n.Attrs = core.Attrs{}
			}
			n.Attrs[llm.AttrModels] = strings.Join(listed, ",")
		}
		if cds, ok := cool[a.ID]; ok {
			for _, cd := range cds {
				if cd.Model != "" {
					n.Ejections = append(n.Ejections, core.Ejection{Key: cd.Model, Until: cd.Until})
					continue
				}
				n.EjectedUntil = cd.Until
				if cd.Reason == pool.ReasonAuth && g.relieved(a) {
					n.EjectedUntil = time.Time{}
				}
			}
		}
		s.Nodes = append(s.Nodes, n)
		p, _ := g.executors[a.Plugin].(auth.Provider)
		nodes[a.ID] = nodeInfo{acct: a, prov: p, node: n}
	}
	t, err := buildEntries(cfg)
	if err != nil { // 加载配置时查过（checkClients），这里只会是程序里的客户端插件自己的默认值不对
		g.log.Warn("客户端插件的入口有问题，有问题的先不用", "err", err)
	}
	s.Entries, s.Routes = t.entries, routesOf(t, rules, nodes)
	return s, nodes, t
}

// routesOf 是入口的路由（照 CPA）：对话的入口各一条，接全部模型；数 token 的入口两条：先找能转给上游数的节点
// （count=upstream），没有再本地估。有模型路由规则时，每条规则按匹配的具体程度排在前面，规则里带目标账号的层；
// 最后再留一条全班账号的兜底（没有规则匹配的模型走它）。
func routesOf(t *entryTable, rules []store.RoutingRule, nodes map[string]nodeInfo) []core.Route {
	var out []core.Route
	addRule := func(e core.Entry, tiers map[string]int, weights map[string]uint32, km core.KeyMatch, restrict bool) {
		if t.ops[e.Path] == llm.OpCountTokens {
			up := core.Attrs{"count": config.CountUpstream}
			out = append(out,
				core.Route{EntryPath: e.Path, Key: km, Pool: poolName, Need: up, Attrs: up, Tiers: tiers, Weights: weights},
				core.Route{EntryPath: e.Path, Key: km, Pool: poolName, Attrs: core.Attrs{"count": config.CountLocal}, Tiers: tiers, Weights: weights, Restrict: restrict})
			return
		}
		out = append(out, core.Route{EntryPath: e.Path, Key: km, Pool: poolName, Tiers: tiers, Weights: weights, Restrict: restrict})
	}
	for _, e := range t.entries {
		for _, r := range routingRulesOrder(rules) {
			if !r.Enabled {
				continue
			}
			tiers, weights := ruleTiers(r, nodes)
			addRule(e, tiers, weights, routeKeyMatch(r.Pattern), !r.FallbackRest)
		}
		if t.ops[e.Path] == llm.OpCountTokens {
			up := core.Attrs{"count": config.CountUpstream}
			out = append(out, core.Route{EntryPath: e.Path, Pool: poolName, Need: up, Attrs: up},
				core.Route{EntryPath: e.Path, Pool: poolName, Attrs: core.Attrs{"count": config.CountLocal}})
			continue
		}
		out = append(out, core.Route{EntryPath: e.Path, Pool: poolName})
	}
	return out
}

// keysOf 是号 a 接哪些模型（客户端发的名字），照 CPA（sdk/cliproxy/auth/selector.go 第 801 到 1030 行按号的模型挑，
// oauth-model-alias、oauth-excluded-models）：
//   - 写了模型白名单（选项 models）：接匹配白名单的名字（通配，同以前 upstreams[].models 的通配列表）；
//   - 没写：接号的模型清单里的名字（同以前 models: auto，只是按这个号自己的清单）；
//   - 加上模型别名（选项 model_map）的键：换名以后的模型这个号接得住才算（以前路由也这样加 model_map 的键）；
//   - 排除模型（选项 exclude_models）：客户端发的名字匹配的放进 except；换名以后的名字匹配的，那个别名、清单里那个名字都不加。
//
// 例：antigravity 的插件设置写别名 claude-opus-* → gemini-4-neon-high，号 ag01 的清单有 gemini-4-neon-high：
// ag01 接 gemini-4-neon-high（清单）和 claude-opus-*（别名，前缀）。
func (g *Gateway) keysOf(a account.Account, c *llm.Common, o any) (keys, except []core.KeyMatch) {
	listed, _ := g.Catalog.AccountModels(a)
	excluded := func(m string) bool { return globAny(c.ExcludeModels, m) }
	served := func(m string) bool {
		if excluded(m) {
			return false
		}
		if len(c.Models) > 0 {
			return globAny(c.Models, m)
		}
		return slices.Contains(listed, m)
	}
	if len(c.Models) > 0 {
		for _, p := range c.Models {
			keys = append(keys, core.KeyMatch{Glob: p})
		}
	} else {
		for _, m := range listed {
			if !excluded(m) {
				keys = append(keys, core.KeyMatch{Exact: m})
			}
		}
		// agy 网关发 base 模型名 + reasoning_effort（例 gemini-4-neon + low），上游清单里只有带档位的全名。
		// 转换器知道哪些全名能拆出 base（Options.BaseModels）；这里把 base 加进路由键，只给 harness=agy 的请求用
		// （别家客户端没配 model_map 时不能被 base 名劫持），并且只拆没被排除的模型。
		if b, ok := o.(interface{ BaseModels([]string) []string }); ok {
			allowed := make([]string, 0, len(listed))
			for _, m := range listed {
				if !excluded(m) {
					allowed = append(allowed, m)
				}
			}
			for _, base := range b.BaseModels(allowed) {
				if !excluded(base) && !slices.Contains(listed, base) {
					keys = append(keys, core.KeyMatch{Exact: base, Harness: "agy"})
				}
			}
		}
	}
	mapKeys := make([]string, 0, len(c.ModelMap))
	for k, v := range c.ModelMap {
		if served(v) {
			mapKeys = append(mapKeys, k)
		}
	}
	sort.Strings(mapKeys)
	for _, k := range mapKeys {
		if p, ok := strings.CutSuffix(k, "*"); ok {
			keys = append(keys, core.KeyMatch{Prefix: p})
		} else {
			keys = append(keys, core.KeyMatch{Exact: k})
		}
	}
	for _, p := range c.ExcludeModels {
		except = append(except, core.KeyMatch{Glob: p})
	}
	return keys, except
}

// globAny 报告 s 匹不匹配 pats 里的某个通配（path.Match 的写法；加载选项时查过写法）。
func globAny(pats []string, s string) bool {
	for _, p := range pats {
		if ok, err := path.Match(p, s); err == nil && ok {
			return true
		}
	}
	return false
}

// relieved：冷却原因是令牌不可用、而凭据现在能用了（重新登录过），就撤掉冷却（同以前账号池挑号时的检查）。
func (g *Gateway) relieved(a account.Account) bool {
	ex, ok := g.executors[a.Plugin]
	if !ok || ex.Check(a.View()) != nil {
		return false
	}
	g.Pool.Relieve(a.ID)
	return true
}

// candidates 是当前快照里接模型 model 的节点，按优先级（Tier）、再按加号的先后排。本地数 token、GET /v1/models、
// 没有号接时的错误文字用它。
func (g *Gateway) candidates(model string) []nodeInfo { return g.candidatesFor(model, "") }

// candidatesFor 同 candidates，按客户端（harness）匹配带 Harness 的键。
func (g *Gateway) candidatesFor(model, harness string) []nodeInfo {
	m := g.nodes.Load()
	if m == nil {
		return nil
	}
	var out []nodeInfo
	for _, n := range *m {
		if n.node.Weight > 0 && n.node.AcceptsFor(model, harness) {
			out = append(out, n)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.node.Tier != b.node.Tier {
			return a.node.Tier < b.node.Tier
		}
		if a.acct.Gen != b.acct.Gen {
			return a.acct.Gen < b.acct.Gen
		}
		return a.acct.ID < b.acct.ID
	})
	return out
}

// SuggestMap 是推荐的模型名映射（管理网页 GET /api/suggested-map）：号 id 拉到了清单就按清单算（catalog.Suggest），
// 否则用插件登记的起点表（reg.Plugin.StartMap）；插件没有起点表时给空表。不写任何设置。
func (g *Gateway) SuggestMap(ctx context.Context, plugin, id string) (admin.MapSuggestion, error) {
	p, ok := pluginOf(g.Loader.Current(), plugin)
	if !ok {
		return admin.MapSuggestion{}, fmt.Errorf("%w：%w", unknownPlugin(g.Loader.Current(), plugin), store.ErrNotFound)
	}
	if id != "" {
		accts, err := g.Store.Accounts(ctx)
		if err != nil {
			return admin.MapSuggestion{}, err
		}
		i := slices.IndexFunc(accts, func(a store.Account) bool { return a.ID == id })
		switch {
		case i < 0:
			return admin.MapSuggestion{}, fmt.Errorf("号 %s：%w", id, store.ErrNotFound)
		case accts[i].Plugin != plugin:
			return admin.MapSuggestion{}, fmt.Errorf("号 %s 是插件 %s 的，不是 %s 的", id, accts[i].Plugin, plugin)
		}
		if slugs, at := g.Catalog.AccountModels(accts[i].Business()); !at.IsZero() {
			return admin.MapSuggestion{Source: "models", Models: len(slugs), Map: catalog.Suggest(slugs)}, nil
		}
	}
	if len(p.StartMap) == 0 {
		return admin.MapSuggestion{Source: "none", Map: map[string]string{}}, nil
	}
	return admin.MapSuggestion{Source: "default", Map: maps.Clone(p.StartMap)}, nil
}

// executorOf 是插件 plugin 的执行器；没有时返回错误。
func (g *Gateway) executorOf(plugin string) (cred.Executor, error) {
	if ex, ok := g.executors[plugin]; ok {
		return ex, nil
	}
	return nil, fmt.Errorf("插件 %s 没有执行器", plugin)
}
