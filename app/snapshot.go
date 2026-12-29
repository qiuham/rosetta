package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"rosetta/sdk/convert"
	"slices"
	"sort"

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

// 全部节点共用连接池策略，候选范围由路由计划决定。
const poolName = "accounts"

// checkOptions 是配置加载时的检查：写了平台设置（第 2 层）的平台，要能按它的每个转换器加载、校验。
// 不过就整份配置不生效，旧配置照用（设计稿 6.2）。
// 没写平台设置的平台也按默认值加载一次，只为读进它要的资源（官方原文，放在配置目录的 resources/）；缺资源不算配置错：
// 没用这个平台的人不用放它的资源。用它的号这时设置不对，先不用（拼快照时记 Warn；加号、rosetta check 报出缺哪个资源）。
func checkOptions(cfg *config.Config) error {
	if registryErr != nil {
		return registryErr
	}
	errs := []error{checkClients(cfg)}
	for _, name := range platformNames() {
		_, written := cfg.Platforms[name]
		p, _ := platforms[name]
		if err := unknownKeys(cfg, name, p); err != nil {
			errs = append(errs, err)
		}
		for _, e := range p.convs {
			if _, err := options(cfg, e, account.Account{Platform: name}, loadResources(cfg)); err != nil && written {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// options 按三层合出号 a 用转换器 e 时的选项（设计稿 ux-redesign-draft.md 第零节）：转换器默认值（第 1 层，含 official.yaml 的
// client_version）→ 平台设置（第 2 层，rosetta.yaml 的 platforms）→ 号的设置（第 3 层，a.Options，YAML 或 JSON）。
// 错误表按行合并（errtab），别的选项后层盖前层（opt.Load）。号的请求头（a.Headers，以前的写法）照旧叠进 headers 选项，
// 值里的 {version} 换成生效的版本号。合完整份再校验一次。a 为零值（只有平台名）时只合前两层。
//
// 选项里写的资源（opt.Resourced）由 res 给：加载配置时从配置目录读（loadResources），之后从读好的取（resourcesOf）。
// res 为 nil 时不读资源（执行器读的值用不到资源：没放资源也照样按平台设置刷新令牌）。
func options(cfg *config.Config, e *reg.UpstreamConv, a account.Account, res func(string) ([]byte, error)) (any, error) {
	layers, err := platformLayer(cfg, a.Platform, e)
	if err != nil {
		return nil, err
	}
	who := "平台 " + a.Platform + " 的设置"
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

// platformLayer 是第 2 层：平台设置里平台的选项，只留转换器 e 声明了的键（同一个平台的几个转换器共用平台设置，例：anthropic 的
// claude_code 只有 anthropic-sub 有，anthropic-key 不读它）。哪个转换器都没声明的键由 checkOptions 报错。没写时没有。
func platformLayer(cfg *config.Config, platform string, e *reg.UpstreamConv) ([][]byte, error) {
	return settingsLayer(cfg.Platforms[platform].Options, optionKeys(e))
}

// settingsLayer 是平台 platform 的设置里只留键 keys 的那些，写成一层 YAML（上游平台、客户端共用）。没写时没有。
func settingsLayer(n yaml.Node, keys map[string]bool) ([][]byte, error) {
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

// unknownKeys 查平台设置里有没有这个平台的转换器都没声明的键（写错了的键）。
func unknownKeys(cfg *config.Config, platform string, p *platformInfo) error {
	keys := make([]map[string]bool, 0, len(p.convs))
	for _, e := range p.convs {
		keys = append(keys, optionKeys(e))
	}
	return unknownKeysOf(cfg.Platforms[platform].Options, "平台 "+platform, keys)
}

// unknownKeysOf 查平台设置里有没有 keys 里哪一组都没有的键。
func unknownKeysOf(n yaml.Node, who string, keys []map[string]bool) error {
	var errs []error
	for i := 0; i+1 < len(n.Content); i += 2 {
		k := n.Content[i]
		if !slices.ContainsFunc(keys, func(m map[string]bool) bool { return m[k.Value] }) {
			errs = append(errs, fmt.Errorf("%s 的设置第 %d 行：字段 %s 没有声明", who, k.Line, k.Value))
		}
	}
	return errors.Join(errs...)
}

// platformOptions 是平台 platform 的 oauth 号的转换器在第 1、2 层合出的选项（不含号的设置，不读资源）。平台没有 oauth 号的转换器时是 nil。
// 执行器替号发的请求在号的转换器没有这些值、或还没有号（登录）时用它（accountSettings）。
func platformOptions(cfg *config.Config, platform string) (any, error) {
	p, ok := platforms[platform]
	if !ok {
		return nil, unknownPlatform(platform)
	}
	for _, e := range p.convs {
		if e.Auth == string(account.AuthOAuth) {
			return options(cfg, e, account.Account{Platform: platform}, nil)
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
	snap, nodes, entries, err := g.snapshot()
	if err != nil {
		return err
	}
	snap.Version = g.version.Add(1)
	if err := g.Core.Apply(snap); err != nil {
		return err
	}
	entries.view = g.Core.View()
	entries.nodes = nodes
	g.nodes.Store(&nodes)
	g.entries.Store(entries)
	g.inputs.Store(in)
	return nil
}

// 错误不能当作空规则表，否则会把受限制的请求发给链外账号。
func (g *Gateway) snapshot() (*core.Snapshot, map[string]nodeInfo, *entryTable, error) {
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
		return nil, nil, nil, fmt.Errorf("读模型路由规则：%w", err)
	}
	for i := range rules {
		if err := rules[i].Normalize(); err != nil {
			return nil, nil, nil, fmt.Errorf("路由规则 %d：%w", rules[i].ID, err)
		}
	}
	g.Pool.Sync()
	cool := map[string][]pool.Cooldown{}
	for _, cd := range g.Pool.Active() {
		cool[cd.Account] = append(cool[cd.Account], cd)
	}
	var accounts []account.Account
	for _, a := range ros.Accounts() {
		a = resolved(cfg, a)
		e, err := converterOf(a)
		if err == nil {
			_, err = g.executorOf(a.Platform)
		}
		if err != nil {
			g.log.Warn("号的平台不对，这个号先不用", "account", a.ID, "err", err)
			continue
		}
		o, err := options(cfg, e, a, resourcesOf(cfg))
		if err != nil {
			g.log.Warn("号的设置不对，这个号先不用", "account", a.ID, "err", err)
			continue
		}
		n := core.Node{ID: a.ID, Gen: a.Gen, Pool: poolName, Endpoint: core.Endpoint{BaseURL: a.BaseURL, HTTP1Only: e.HTTP1, Proxy: a.Proxy},
			Converter: e.Name, Opts: o, Paused: a.Paused,
			NoCooldown: cfg.Limits.DisableCooling || cfg.Platforms[a.Platform].DisableCooling || a.DisableCooling}
		listed, at := g.Catalog.AccountModels(a)
		models := make([]convert.Model, len(listed))
		for i, id := range listed {
			models[i] = convert.Model{ID: id, Created: at}
		}
		common, ok := o.(interface{ CommonOptions() *llm.Common })
		if !ok {
			return nil, nil, nil, fmt.Errorf("转换器 %s 缺少公共选项", e.Name)
		}
		scope := llm.NewModelScope(common.CommonOptions(), models)
		n.Scope = scope
		if cfg.Platforms[a.Platform].CountTokens == config.CountUpstream && e.Format == llm.FormatClaude {
			n.Attrs = core.Attrs{"count": config.CountUpstream}
		}
		for _, cd := range cool[a.ID] {
			if cd.Gen != 0 && cd.Gen != a.Gen {
				g.Pool.ForgetGeneration(cd.Account, cd.Gen)
				continue
			}
			if cd.Reason == pool.ReasonAuth && cd.Model == "" && g.relieved(a) {
				continue
			}
			n.Ejections = append(n.Ejections, core.Ejection{Key: cd.Model, Until: cd.Until, Kind: ejectionKind(cd.Reason), Reason: cd.Rule})
		}
		accounts = append(accounts, a)
		s.Nodes = append(s.Nodes, n)
		p, _ := g.executors[a.Platform].(auth.Provider)
		nodes[a.ID] = nodeInfo{scope: scope, acct: a, prov: p, node: n}
	}
	t, err := buildEntries(cfg)
	if err != nil {
		return nil, nil, nil, err
	}
	s.Entries, s.Routes = t.entries, routesOf(cfg, t, rules, nodes, accounts)
	return s, nodes, t, nil
}

func ejectionKind(reason pool.Reason) convert.Kind {
	switch reason {
	case pool.ReasonRateLimited:
		return convert.KindRateLimit
	case pool.ReasonWindowExhausted:
		return convert.KindQuota
	case pool.ReasonAuth:
		return convert.KindAuth
	case pool.ReasonModelMissing:
		return convert.KindModelMissing
	case pool.ReasonDisabled:
		return convert.KindDisabled
	default:
		return convert.KindCapacity
	}
}

// relieved：冷却原因是令牌不可用、而凭据现在能用了（重新登录过），就撤掉冷却（同以前账号池挑号时的检查）。
func (g *Gateway) relieved(a account.Account) bool {
	ex, ok := g.executors[a.Platform]
	if !ok || ex.Check(a.View()) != nil {
		return false
	}
	g.Pool.Relieve(a.ID, a.Gen)
	return true
}

// SuggestMap 是推荐的模型名映射（管理网页 GET /api/suggested-map）：号 id 拉到了清单就按清单算（catalog.Suggest），
// 否则用平台登记的起点表（reg.Platform.StartMap）；平台没有起点表时给空表。不写任何设置。
func (g *Gateway) SuggestMap(ctx context.Context, platform, id string) (admin.MapSuggestion, error) {
	p, ok := platforms[platform]
	if !ok {
		return admin.MapSuggestion{}, fmt.Errorf("%w：%w", unknownPlatform(platform), store.ErrNotFound)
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
		case accts[i].Platform != platform:
			return admin.MapSuggestion{}, fmt.Errorf("号 %s 是平台 %s 的，不是 %s 的", id, accts[i].Platform, platform)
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

// executorOf 是平台 platform 的执行器；没有时返回错误。
func (g *Gateway) executorOf(platform string) (cred.Executor, error) {
	if ex, ok := g.executors[platform]; ok {
		return ex, nil
	}
	return nil, fmt.Errorf("平台 %s 没有执行器", platform)
}
