package app

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"

	"rosetta/admin"
	"rosetta/config"
	"rosetta/store"
)

// 插件编号的迁移（用户 11-27 定，见 plugindir.go 开头）：11-27 以前号、请求记录、插件设置的键、state.json 记的是插件类型
// （anthropic、openai、google、compatible），现在换成插件编号。
//   - state.json：readState 读到旧写法就换（键换成生成的编号，记下类型），马上写回。
//   - 数据库：打开时（OpenStore）把号和请求记录里的插件类型换成编号，给号、请求记录补上平台（store.MigratePlugins）。
//     插件编号在插件目录里，表结构的迁移拿不到，所以每次打开都跑一遍（没有要改的就不改）。
//   - rosetta.yaml：plugin_settings 的键写成插件类型的，加载时就认（config.Config.bind）；rosetta serve 启动时把键改写成编号
//     （migrateSettings，照网页保存插件设置的写法，留住注释），改前备份。
//
// 退役插件的迁移（v5-deepseek，用户 11-27 定）：插件 compatible 去掉了，由插件 deepseek 接替（retiredPlugins）。
//   - state.json 里 compatible 的条目留着（程序里没有这个类型，不进 PluginTypes），用来认出哪些号、设置是它的。
//   - 数据库（migrateStore）：挂在 compatible 上、平台是接替插件适用的（DeepSeek）的号改挂 deepseek，设置都在号上，照搬；
//     别的平台的号停用，原因“暂无插件”（admin.NoPlugin）。
//   - rosetta.yaml：compatible 的插件设置加载时当成 deepseek 的（config.Wiring.Moved），rosetta serve 启动时把键改写过去，改前备份
//     （migrateSettings）。两个插件都有设置时报错，要人先合成一份。

// retiredPlugins 是退役的插件类型 → 接替它的插件类型。
var retiredPlugins = map[string]string{"compatible": "deepseek"}

// movedIDs 是 config.Wiring.Moved：插件目录 root 里退役插件的编号和类型 → 接替插件的编号（接替插件还没有编号时不写）。
func movedIDs(root string) (map[string]string, error) {
	stateMu.Lock()
	st, err := readState(root)
	stateMu.Unlock()
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for from, to := range retiredPlugins {
		if toID, _ := st.byType(to); toID != "" {
			out[from] = toID // 11-27 以前的数据里写的是插件类型
		}
	}
	for id, s := range st.Plugins {
		if toID, ok := out[s.Type]; ok && retiredPlugins[s.Type] != "" {
			out[id] = toID
		}
	}
	return out, nil
}

// migrateStore 是打开数据库时跑的插件迁移：插件类型 → 编号；只有一个平台的插件，号和请求记录补上这个平台；退役插件的号改挂或停用。
func migrateStore(ctx context.Context, st store.Store, cfg *config.Config) error {
	m := store.PluginMigration{Rename: map[string]string{}, Platforms: map[string]string{}}
	for id, t := range cfg.PluginTypes {
		p := plugins[t]
		if p == nil {
			continue // 客户端插件：没有号，数据库里没有它
		}
		m.Rename[t] = id
		if len(p.Platforms) == 1 {
			m.Platforms[id] = p.Platforms[0]
		}
	}
	moved, err := movedIDs(cfg.Compile.Plugins)
	if err != nil {
		return err
	}
	for _, from := range slices.Sorted(maps.Keys(moved)) {
		to := moved[from]
		r := store.RetiredPlugin{From: from, To: map[string]string{}, Reason: admin.NoPlugin}
		for _, pf := range plugins[cfg.PluginTypes[to]].Platforms {
			r.To[pf] = to
		}
		m.Retired = append(m.Retired, r)
	}
	if err := st.MigratePlugins(ctx, m); err != nil {
		return fmt.Errorf("数据库里的插件换成插件编号：%w", err)
	}
	return nil
}

// migrateSettings 把 rosetta.yaml 里 plugin_settings 写成插件类型的键改写成插件编号（例 openai: → p_3f9a2c:），退役插件的键改成
// 接替插件的编号（例 compatible 的编号 → deepseek 的编号），
// 改前把原文件复制成 rosetta.yaml.bak-<北京时间>。没有要改的什么都不做。
func migrateSettings(l *config.Loader, log *slog.Logger) error {
	cfg := l.Current()
	to := map[string]string{}
	for id, t := range cfg.PluginTypes {
		if id != t {
			to[t] = id
		}
	}
	moved, err := movedIDs(cfg.Compile.Plugins)
	if err != nil {
		return err
	}
	maps.Copy(to, moved)
	text, base, err := l.Text()
	if err != nil {
		return err
	}
	next, changed, err := config.RenameSettingsKeys(text, to)
	if err != nil || !changed {
		return err
	}
	bak := filepath.Join(l.Dir(), config.File+".bak-"+time.Now().In(beijing).Format("20060102-150405"))
	if err := os.WriteFile(bak, text, 0o600); err != nil {
		return fmt.Errorf("备份 %s：%w", config.File, err)
	}
	if err := l.Write(next, base); err != nil {
		return fmt.Errorf("plugin_settings 的键改写成插件编号：%w", err)
	}
	log.Info("rosetta.yaml 的 plugin_settings 键改写成了插件编号", "backup", bak)
	return nil
}

// gatewayDocs 是管理网页的插件列表（admin.Deps.Plugins）：每次读插件目录改过的名称、描述、适用平台，改了马上生效。
func gatewayDocs(l *config.Loader, pd *pluginDir, log *slog.Logger) func() []admin.PluginDoc {
	return func() []admin.PluginDoc {
		meta, err := pd.meta()
		if err != nil {
			log.Warn("读插件目录失败，先用插件声明的名称、描述、适用平台", "err", err)
		}
		return pluginDocs(l.Current(), meta)
	}
}

// ResolvePlugin 认出命令行写的插件 s：插件编号、名称（不分大小写）、插件类型都认；认不出或有歧义时报错。
func ResolvePlugin(cfg *config.Config, s string) (string, error) {
	pd := &pluginDir{cfg: func() *config.Config { return cfg }, now: time.Now}
	meta, err := pd.meta()
	if err != nil {
		return "", err
	}
	d, err := admin.ResolvePlugin(pluginDocs(cfg, meta), s)
	return d.ID, err
}

// PluginNames 是本程序里的插件：插件编号 → 名称（命令行打印用）。
func PluginNames(cfg *config.Config) (map[string]string, error) {
	pd := &pluginDir{cfg: func() *config.Config { return cfg }, now: time.Now}
	meta, err := pd.meta()
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, d := range pluginDocs(cfg, meta) {
		out[d.ID] = d.Name
	}
	return out, nil
}
