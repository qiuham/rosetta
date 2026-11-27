package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"

	"go.yaml.in/yaml/v3"

	"rosetta/admin"
	"rosetta/config"
	"rosetta/store"
	"rosetta/store/sqlite"
)

// Migrate 是 rosetta migrate（用户 11-26 定：去掉上游，每个号记用哪个插件）：按配置目录里旧 rosetta.yaml 的 upstreams，
// 给数据库里迁移前的号（表结构第 11 版以前加的，Plugin 为空）写上插件名、地址、格式和号的设置，再把新的 plugin_settings 段打到 w。
// rosetta.yaml 不改（里面有注释）：人把 upstreams 整段换成打出来的段。已经迁移过的号不动，可以重复跑。
//
// 怎么换（一个上游的设置放在哪一层）：
//   - 上游的 executor → 插件：登记表里执行器相同的那个插件（现在插件名和执行器名相同：
//     anthropic、openai、google、deepseek；旧的 compatible 执行器归 deepseek，v5-deepseek 去掉了兼容接口）。
//   - 几种格式的插件（一个 key 一个号，例 deepseek）：地址、格式写在号上；models、options 有几个上游用同一个插件时也写在号上。
//   - 别的插件：只有一个上游用这个插件时，base_url、models、options 放进插件设置；几个上游用同一个插件时 base_url、
//     models、options 写在各自的号上（号的设置，第 3 层）。
//   - token_url、count_tokens 只能写在插件设置里：几个上游写得不一样时报错，要人先改成一样。
func Migrate(dir string, w io.Writer) error {
	if registryErr != nil {
		return registryErr
	}
	ups, err := config.ReadLegacy(dir)
	if err != nil {
		return err
	}
	db, err := legacyDatabase(dir)
	if err != nil {
		return err
	}
	ctx := context.Background()
	st, err := sqlite.Open(ctx, db)
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }()
	plan, err := migrationPlan(ups)
	if err != nil {
		return err
	}
	accts, err := st.Accounts(ctx)
	if err != nil {
		return err
	}
	n := 0
	var errs []error
	for _, a := range accts {
		if a.Plugin != "" {
			continue
		}
		m, ok := plan.accounts[a.Legacy]
		if !ok {
			errs = append(errs, fmt.Errorf("号 %s 的上游 %q 不在 rosetta.yaml 的 upstreams 里，迁移不了", a.ID, a.Legacy))
			continue
		}
		if err := st.MigrateAccount(ctx, a.ID, m.plugin, m.change); err != nil {
			errs = append(errs, fmt.Errorf("号 %s：%w", a.ID, err))
			continue
		}
		_, _ = fmt.Fprintf(w, "# 号 %s：上游 %s → 插件 %s\n", a.ID, a.Legacy, m.plugin)
		n++
	}
	_, _ = fmt.Fprintf(w, "# 迁移了 %d 个号。把 rosetta.yaml 的 upstreams 整段换成下面这段：\n", n)
	if len(plan.settings) == 0 {
		_, _ = io.WriteString(w, "# （不用写 plugin_settings：全用默认值）\n")
		return errors.Join(errs...)
	}
	enc := yaml.NewEncoder(w)
	enc.SetIndent(2)
	if err := enc.Encode(map[string]any{"plugin_settings": plan.settings}); err != nil {
		return err
	}
	return errors.Join(errs...)
}

// legacyDatabase 读 rosetta.yaml 的 database（只读这一个键：别的键可能还是旧写法）。
func legacyDatabase(dir string) (string, error) {
	b, err := os.ReadFile(filepath.Join(dir, config.File))
	if err != nil {
		return "", err
	}
	var doc struct {
		Database string `yaml:"database"`
	}
	if err := yaml.Unmarshal(b, &doc); err != nil {
		return "", fmt.Errorf("%s：%w", config.File, err)
	}
	if doc.Database == "" {
		return "", errors.New("rosetta.yaml 没写 database，没有号要迁移")
	}
	if !filepath.IsAbs(doc.Database) {
		doc.Database = filepath.Join(dir, doc.Database)
	}
	return doc.Database, nil
}

// plan 是迁移的做法：每个上游的号怎么改、新的 plugin_settings 段。
type plan struct {
	accounts map[string]accountPlan     // 上游名 → 这个上游的号写什么
	settings map[string]*yaml.Node      // 插件名 → 插件设置（YAML 映射）
	shared   map[string][]config.Legacy // 插件名 → 用它的上游
}

type accountPlan struct {
	plugin string
	change store.AccountChange
}

// pluginOfExecutor 是旧配置的 executor 对应的插件类型：登记表里执行器相同的插件（唯一）。号先记插件类型，
// 下次打开数据库时换成插件编号（migrateStore）；打出来的 plugin_settings 键也是插件类型（加载时认，rosetta serve 改写成编号）。
func pluginOfExecutor(ex string) (string, error) {
	if ex == "compatible" {
		ex = "deepseek"
	}
	var found []string
	for _, name := range slices.Sorted(maps.Keys(plugins)) {
		if plugins[name].executor == ex {
			found = append(found, name)
		}
	}
	if len(found) != 1 {
		return "", fmt.Errorf("执行器 %q 对应不上一个插件（找到 %v）", ex, found)
	}
	return found[0], nil
}

func migrationPlan(ups []config.Legacy) (*plan, error) {
	p := &plan{accounts: map[string]accountPlan{}, settings: map[string]*yaml.Node{}, shared: map[string][]config.Legacy{}}
	var errs []error
	for _, u := range ups {
		name, err := pluginOfExecutor(u.Executor)
		if err != nil {
			errs = append(errs, fmt.Errorf("上游 %s：%w", u.Name, err))
			continue
		}
		p.shared[name] = append(p.shared[name], u)
	}
	names := make([]string, 0, len(p.shared))
	for name := range p.shared {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if err := p.plugin(name); err != nil {
			errs = append(errs, err)
		}
	}
	return p, errors.Join(errs...)
}

// plugin 定插件 name 的插件设置和用它的每个上游的号怎么改。
func (p *plan) plugin(name string) error {
	us := p.shared[name]
	single := len(us) == 1
	compat := len(plugins[name].formats) > 1
	set := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	var errs []error
	for _, key := range []struct {
		key string
		get func(config.Legacy) string
	}{{"token_url", func(u config.Legacy) string { return u.TokenURL }}, {"count_tokens", func(u config.Legacy) string { return u.CountTokens }}} {
		v := key.get(us[0])
		for _, u := range us[1:] {
			if key.get(u) != v {
				errs = append(errs, fmt.Errorf("插件 %s：上游 %s、%s 的 %s 不一样，插件设置只能写一个，先改成一样", name, us[0].Name, u.Name, key.key))
			}
		}
		if v != "" {
			addScalar(set, key.key, v)
		}
	}
	if single && !compat && us[0].BaseURL != "" {
		addScalar(set, "base_url", us[0].BaseURL)
	}
	if single {
		errs = append(errs, addOptions(set, us[0]))
	}
	if len(set.Content) > 0 {
		p.settings[name] = set
	}
	doc := admin.PluginDoc{}
	for _, pf := range plugins[name].Platforms {
		doc.Platforms = append(doc.Platforms, admin.PlatformDoc{Name: pf})
	}
	for _, u := range us {
		ch, err := accountChange(u, compat, single)
		if pf := admin.GuessPlatform(doc, ""); pf != "" {
			ch.Platform = &pf // 只有一个平台的插件就记它
		}
		errs = append(errs, err)
		p.accounts[u.Name] = accountPlan{plugin: name, change: ch}
	}
	return errors.Join(errs...)
}

// accountChange 是上游 u 的号迁移时写在号上的设置：几种格式的插件写地址和格式；几个上游用同一个插件时写地址、models、options。
func accountChange(u config.Legacy, compat, single bool) (store.AccountChange, error) {
	ch := store.AccountChange{}
	if (compat || !single) && u.BaseURL != "" {
		ch.BaseURL = &u.BaseURL
	}
	if compat && u.Format != "" {
		f := string(u.Format)
		ch.Format = &f
	}
	if single {
		return ch, nil
	}
	o := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	if err := addOptions(o, u); err != nil {
		return ch, err
	}
	if len(o.Content) > 0 {
		b, err := yaml.Marshal(o)
		if err != nil {
			return ch, err
		}
		s := string(b)
		ch.Options = &s
	}
	return ch, nil
}

// addOptions 把上游的 models（通配列表；auto 是默认，不写）和 options 的每个键加进映射 m。
func addOptions(m *yaml.Node, u config.Legacy) error {
	switch u.Models.Kind {
	case 0:
	case yaml.ScalarNode:
		if u.Models.Value != "auto" {
			return fmt.Errorf("上游 %s 的 models 要写通配列表或 auto", u.Name)
		}
	default:
		models := u.Models
		m.Content = append(m.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: "models"}, &models)
	}
	if u.Options.Kind == 0 {
		return nil
	}
	if u.Options.Kind != yaml.MappingNode {
		return fmt.Errorf("上游 %s 的 options 要写成映射", u.Name)
	}
	for i := 0; i+1 < len(u.Options.Content); i += 2 {
		if u.Options.Content[i].Value == "models" && u.Models.Kind == yaml.SequenceNode {
			return fmt.Errorf("上游 %s 的 models 和 options.models 都写了，先合成一个", u.Name)
		}
	}
	m.Content = append(m.Content, u.Options.Content...)
	return nil
}

func addScalar(m *yaml.Node, k, v string) {
	m.Content = append(m.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: k}, &yaml.Node{Kind: yaml.ScalarNode, Value: v})
}
