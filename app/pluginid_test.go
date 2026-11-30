package app

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"rosetta/admin"
	"rosetta/store"
	"rosetta/store/sqlite"
)

// 编号生成和不变：插件目录是空的时，本程序的每个插件类型配一个 p_ 加 6 位十六进制的编号，名称取插件声明的显示名；
// 再加载一次编号不变，state.json 不再改写。
func TestBindIDs(t *testing.T) {
	root := filepath.Join(t.TempDir(), "plugins")
	ids, err := bindIDs(root)
	if err != nil {
		t.Fatal(err)
	}
	var types []string
	for id, typ := range ids {
		if !pluginID.MatchString(id) {
			t.Errorf("编号写法：%q", id)
		}
		types = append(types, typ)
	}
	slices.Sort(types)
	if strings.Join(types, ",") != "anthropic,claude_code,codex_cli,deepseek,google,openai,openai_compatible" { // 上游插件和客户端插件都有编号
		t.Fatalf("类型：%v", ids)
	}
	before, err := os.ReadFile(filepath.Join(root, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	st, _ := readState(root)
	if id, s := st.byType("google"); s == nil || s.Name != "Google" || s.Version != presetVersion || ids[id] != "google" {
		t.Fatalf("google：%s %+v", id, s)
	}
	again, err := bindIDs(root)
	if err != nil {
		t.Fatal(err)
	}
	if !mapsEqual(ids, again) {
		t.Fatalf("再加载一次编号变了：%v → %v", ids, again)
	}
	after, _ := os.ReadFile(filepath.Join(root, "state.json"))
	if string(after) != string(before) {
		t.Fatalf("编号都有了还改写 state.json：\n%s\n%s", before, after)
	}
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// state.json 的旧写法（11-27 以前：键是插件类型）：读的时候换成编号并写回，卸载、版本照留；再读编号不变。
func TestStateOldFormat(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "state.json"),
		[]byte(`{"plugins":{"google":{"version":"preset","removed":true},"kimi":{"version":"0123456789abcdef","removed":false}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	stateMu.Lock()
	st, err := readState(root)
	stateMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	g, gs := st.byType("google")
	k, ks := st.byType("kimi")
	if gs == nil || !gs.Removed || ks == nil || ks.Version != "0123456789abcdef" || !pluginID.MatchString(g) || !pluginID.MatchString(k) {
		t.Fatalf("换成编号：%+v", st.Plugins)
	}
	b, _ := os.ReadFile(filepath.Join(root, "state.json"))
	if !strings.Contains(string(b), `"`+g+`"`) || !strings.Contains(string(b), `"type": "google"`) {
		t.Fatalf("没写回：%s", b)
	}
	st2, _ := readState(root)
	if id, _ := st2.byType("google"); id != g {
		t.Fatalf("再读编号变了：%s → %s", g, id)
	}
	// 加载配置时（bindIDs）卸载了的 google 也用原来的编号，不另生成。
	ids, err := bindIDs(root)
	if err != nil {
		t.Fatal(err)
	}
	if ids[g] != "google" {
		t.Fatalf("bindIDs 没用原来的编号：%v", ids)
	}
}

// 改名称、描述不重编：插件目录的签名只看类型、版本、卸载，名称、描述、编号不算；卸载了才变。
func TestPluginsSigIgnoresNames(t *testing.T) {
	d := newPluginDir(t, fakeSource(t), true)
	ctx := context.Background()
	alpha := idOf(t, d, "alpha")
	if err := d.Remove(ctx, "boss", idOf(t, d, "beta")); err != nil { // 先卸载一个：签名不是空的
		t.Fatal(err)
	}
	sig := pluginsSig(d.root())
	if sig == "" {
		t.Fatal("卸载了插件，签名是空的")
	}
	name, note := "新阿尔法", "新描述"
	if err := d.Update(ctx, "boss", alpha, admin.PluginChange{Name: &name, Note: &note}); err != nil {
		t.Fatal(err)
	}
	if got := pluginsSig(d.root()); got != sig {
		t.Fatalf("改名后签名变了：%q → %q", sig, got)
	}
	if err := d.Remove(ctx, "boss", alpha); err != nil {
		t.Fatal(err)
	}
	if got := pluginsSig(d.root()); got == sig {
		t.Fatal("卸载后签名没变")
	}
	meta, _ := d.meta()
	if m := meta[alpha]; m.name != "新阿尔法" || m.note != "新描述" {
		t.Fatalf("名称、描述：%+v", meta)
	}
}

// 迁移（11-27 以前的数据）：rosetta.yaml 的 plugin_settings 键是插件类型（带注释）、state.json 是旧写法、号和请求记录的插件
// 是插件类型、号没写平台。rosetta serve 启动以后：键改写成编号（注释、别处一字不动），改前备份；state.json 换成编号；
// 号和请求记录的插件换成编号，补上平台；号照常能用。
func TestPluginIDMigration(t *testing.T) {
	dir := t.TempDir()
	conf := "listen: 127.0.0.1:0\ndatabase: data/rosetta.db\n\n# 插件设置\nplugin_settings:\n" +
		"  # Codex 订阅号\n  openai:\n    models: [\"gpt-*\"]   # 只接 gpt\n  compatible:\n    count_tokens: local\n"
	seedOldData(t, dir, conf)
	g, err := New(dir, Options{Poll: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = g.Close() }()
	cfg := g.Loader.Current()
	openai, compat, google := cfg.IDOfType("openai"), cfg.IDOfType("deepseek"), cfg.IDOfType("google")
	for _, id := range []string{openai, compat, google} {
		if !pluginID.MatchString(id) {
			t.Fatalf("编号：%v", cfg.PluginTypes)
		}
	}
	want := strings.NewReplacer("  openai:\n", "  "+openai+":\n", "  compatible:\n", "  "+compat+":\n").Replace(conf)
	checkYAMLMigrated(t, dir, conf, want)
	if cfg.SettingsOf(openai).Options.Kind == 0 || cfg.SettingsOf(compat).CountTokens != "local" {
		t.Fatalf("插件设置：%+v", cfg.Settings)
	}
	// state.json：旧写法的 google 用的编号就是现在的编号（没另生成）；全是新写法。
	sb, _ := os.ReadFile(filepath.Join(dir, "plugins", "state.json"))
	if strings.Contains(string(sb), `"google": {`) || !strings.Contains(string(sb), `"`+google+`": {`) {
		t.Fatalf("state.json：%s", sb)
	}
	checkDataMigrated(t, g, "cx01="+openai+"/openai ds01="+compat+"/deepseek", "r1="+openai+"/openai r2="+compat+"/deepseek")
	// 再启动一次：什么都不改、不再备份。
	_ = g.Close()
	g2, err := New(dir, Options{Poll: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = g2.Close() }()
	checkYAMLMigrated(t, dir, conf, want)
	if g2.Loader.Current().IDOfType("openai") != openai {
		t.Fatal("再启动编号变了")
	}
}

// checkYAMLMigrated：rosetta.yaml 是 want（只有键换了，注释、空行照留），正好一份备份、是原文 conf。
func checkYAMLMigrated(t *testing.T, dir, conf, want string) {
	t.Helper()
	b, _ := os.ReadFile(filepath.Join(dir, "rosetta.yaml"))
	if string(b) != want {
		t.Fatalf("rosetta.yaml：\n%s\n要\n%s", b, want)
	}
	baks, _ := filepath.Glob(filepath.Join(dir, "rosetta.yaml.bak-*"))
	if len(baks) != 1 {
		t.Fatalf("备份：%v", baks)
	}
	if old, _ := os.ReadFile(baks[0]); string(old) != conf {
		t.Fatalf("备份不是原文：%s", old)
	}
}

// checkDataMigrated：号、请求记录的插件和平台是 accts、reqs（“名字=插件/平台”，空格隔开），号照常能用。
func checkDataMigrated(t *testing.T, g *Gateway, accts, reqs string) {
	t.Helper()
	ctx := context.Background()
	as, _ := g.Store.Accounts(ctx)
	var got []string
	for _, a := range as {
		got = append(got, a.ID+"="+a.Plugin+"/"+a.Platform)
	}
	if strings.Join(got, " ") != accts {
		t.Fatalf("号：%v", got)
	}
	rs, _ := g.Store.Requests(ctx, store.RequestQuery{Limit: 10})
	got = nil
	for _, r := range rs {
		got = append(got, r.RequestID+"="+r.Plugin+"/"+r.Platform)
	}
	slices.Sort(got)
	if strings.Join(got, " ") != reqs {
		t.Fatalf("请求记录：%v", got)
	}
	if errs := checkCredentials(g.Store, g.Loader.Current(), g.executors); len(errs) != 0 {
		t.Fatalf("迁移后号不能用：%v", errs)
	}
}

// seedOldData 写 11-27 以前的数据：rosetta.yaml 是 conf；state.json 旧写法；号、请求记录的插件是插件类型，号没写平台。
func seedOldData(t *testing.T, dir, conf string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "rosetta.yaml"), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "plugins"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "plugins", "state.json"), []byte(`{"plugins":{"google":{"version":"preset","removed":false}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	st, err := sqlite.Open(ctx, filepath.Join(dir, "data", "rosetta.db"))
	if err != nil {
		t.Fatal(err)
	}
	cred := store.Credential{AccessToken: "test-access", RefreshToken: "test-refresh", ExpiresAt: time.Now().Add(time.Hour), State: store.StateOK}
	for _, a := range []store.Account{{ID: "cx01", Plugin: "openai", Enabled: true}, {ID: "ds01", Plugin: "deepseek", Auth: "apikey",
		Platform: "deepseek", Format: "chat", Enabled: true}} {
		if err := st.AddAccount(ctx, a, cred); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.AddRequests(ctx, []store.RequestRecord{{At: time.Now(), RequestID: "r1", Plugin: "openai", Account: "cx01", Status: 200},
		{At: time.Now(), RequestID: "r2", Plugin: "deepseek", Account: "ds01", Status: 200}}); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()
}
