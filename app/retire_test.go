package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rosetta/admin"
	"rosetta/store"
	"rosetta/store/sqlite"
)

// 插件 compatible 退役（v5-deepseek，用户 11-27 定）：挂在它上面的号，平台是 DeepSeek 的改挂 deepseek 插件（地址、格式、号的设置、
// 请求头照搬，请求记录跟着改）；别的平台的停用，原因“暂无插件”；rosetta.yaml 里 compatible 的插件设置改写成 deepseek 的，改前备份。
// 再启动一次什么都不改、不再备份。
func TestRetireCompatible(t *testing.T) {
	dir := t.TempDir()
	const compat = "p_c0ffee"
	conf := "listen: 127.0.0.1:0\ndatabase: data/rosetta.db\nplugin_settings:\n  # 兼容接口\n  " + compat +
		":\n    count_tokens: local\n    model_map: {\"claude-*\": deepseek-v4}\n"
	if err := os.MkdirAll(filepath.Join(dir, "plugins"), 0o755); err != nil {
		t.Fatal(err)
	}
	seedCompatible(t, dir, compat, conf)
	ctx := context.Background()
	g, err := New(dir, Options{Poll: -1})
	if err != nil {
		t.Fatal(err)
	}
	cfg := g.Loader.Current()
	ds := cfg.IDOfType("deepseek")
	if ds == "" || ds == compat {
		t.Fatalf("deepseek 的编号：%v", cfg.PluginTypes)
	}
	checkRetired(t, g, compat, ds)
	checkNotListed(t, g, compat)
	if s := cfg.SettingsOf(ds); s.CountTokens != "local" || s.Options.Kind == 0 {
		t.Errorf("插件设置：%+v", s)
	}
	checkYAMLMigrated(t, dir, conf, strings.Replace(conf, "  "+compat+":\n", "  "+ds+":\n", 1))
	if errs := checkCredentials(g.Store, cfg, g.executors); len(errs) != 0 {
		t.Fatalf("迁移后 ds01 不能用：%v", errs)
	}
	_ = g.Close()

	g2, err := New(dir, Options{Poll: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = g2.Close() }()
	if baks, _ := filepath.Glob(filepath.Join(dir, "rosetta.yaml.bak-*")); len(baks) != 1 {
		t.Fatalf("再启动不该再备份：%v", baks)
	}
	as2, _ := g2.Store.Accounts(ctx)
	for _, a := range as2 {
		if a.ID == "km01" && (a.Enabled || a.Plugin != compat) {
			t.Fatalf("再启动 km01：%+v", a)
		}
	}
}

// seedCompatible 写退役前的数据：state.json 里有 compatible（编号 compat），三个号（DeepSeek、Kimi、其他）、两条请求记录。
func seedCompatible(t *testing.T, dir, compat, conf string) {
	t.Helper()
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.WriteFile(filepath.Join(dir, "rosetta.yaml"), []byte(conf), 0o600))
	must(os.WriteFile(filepath.Join(dir, "plugins", "state.json"),
		[]byte(`{"plugins":{"`+compat+`":{"type":"compatible","name":"Compatible","version":"preset","removed":false}}}`), 0o644))
	st, err := sqlite.Open(ctx, filepath.Join(dir, "data", "rosetta.db"))
	must(err)
	cred := store.Credential{AccessToken: "test-key", State: store.StateOK}
	for _, a := range []store.Account{
		{ID: "ds01", Plugin: compat, Auth: "apikey", Platform: "deepseek", Format: "claude", BaseURL: "http://127.0.0.1:9/anthropic",
			Options: `{"model_map":{"x":"y"}}`, Headers: map[string]string{"X-A": "1"}, Note: "主号", Enabled: true},
		{ID: "km01", Plugin: compat, Auth: "apikey", Platform: "kimi", Format: "chat", BaseURL: "http://127.0.0.1:9/v1", Enabled: true},
		{ID: "ot01", Plugin: compat, Auth: "apikey", Platform: "other", Format: "chat", BaseURL: "http://127.0.0.1:9", Enabled: true},
	} {
		must(st.AddAccount(ctx, a, cred))
	}
	must(st.AddRequests(ctx, []store.RequestRecord{{At: time.Now(), RequestID: "r1", Plugin: compat, Platform: "deepseek", Account: "ds01", Status: 200},
		{At: time.Now(), RequestID: "r2", Plugin: compat, Platform: "kimi", Account: "km01", Status: 200}}))
	_ = st.Close()

}

// checkRetired 查迁移后的号和请求记录：ds01 改挂 deepseek（ds）、设置照搬；km01、ot01 停用，原因“暂无插件”。
func checkRetired(t *testing.T, g *Gateway, compat, ds string) {
	t.Helper()
	ctx := context.Background()
	as, _ := g.Store.Accounts(ctx)
	got := map[string]store.Account{}
	for _, a := range as {
		got[a.ID] = a
	}
	if a := got["ds01"]; a.Plugin != ds || !a.Enabled || a.Format != "claude" || a.BaseURL != "http://127.0.0.1:9/anthropic" ||
		a.Options != `{"model_map":{"x":"y"}}` || a.Headers["X-A"] != "1" || a.Note != "主号" {
		t.Errorf("ds01：%+v", a)
	}
	for _, id := range []string{"km01", "ot01"} {
		if a := got[id]; a.Plugin != compat || a.Enabled || a.DisabledReason != admin.NoPlugin {
			t.Errorf("%s：%+v", id, a)
		}
	}
	rs, _ := g.Store.Requests(ctx, store.RequestQuery{Limit: 10})
	for _, r := range rs {
		if want := map[string]string{"r1": ds, "r2": compat}[r.RequestID]; r.Plugin != want {
			t.Errorf("请求记录 %s：%s，要 %s", r.RequestID, r.Plugin, want)
		}
	}
}

// checkNotListed：插件列表（States）里没有退役的插件 id。
func checkNotListed(t *testing.T, g *Gateway, id string) {
	t.Helper()
	sts, err := (&pluginDir{cfg: g.Loader.Current, now: time.Now}).States()
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range sts {
		if st.ID == id {
			t.Fatalf("插件列表里不该有退役的插件：%+v", st)
		}
	}
}
