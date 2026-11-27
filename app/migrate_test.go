package app

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"rosetta/account"
	"rosetta/store"
	"rosetta/store/sqlite"

	"rosetta/testsupport/pluginids"
)

// legacyConf 是迁移前的配置：codex、claude 各一个上游；兼容接口两个上游（deepseek、kimi）。旧的 compatible 执行器归插件 deepseek
// （v5-deepseek；它只有一个平台，号都记 deepseek，地址照搬）。
const legacyConf = "listen: 127.0.0.1:0\ndatabase: data/rosetta.db\nupstreams:\n" +
	"  - {name: cx, executor: openai, models: [\"gpt-*\"], options: {model_map: {\"claude-*\": gpt-6.1-sol}}}\n" +
	"  - {name: anth, executor: anthropic, models: auto, count_tokens: upstream}\n" +
	"  - {name: deepseek, executor: compatible, format: claude, base_url: \"https://api.deepseek.com/anthropic\", models: [\"deepseek-*\"]}\n" +
	"  - {name: kimi, executor: compatible, format: responses, base_url: \"https://api.kimi.test/v1\", options: {params: {max_tokens: 1000}}}\n"

// rosetta migrate：按旧配置的 upstreams 给迁移前的号写上插件名、地址、格式、号的设置，打出新的 plugin_settings 段。
// 只有一个上游用的插件：设置进插件设置；几个上游用同一个插件（兼容接口 deepseek、kimi）：地址、格式、models、options 写在号上。
// 上游不在配置里的号报出来、不动。换上打出的段以后配置能加载、号都能用。
func TestMigrate(t *testing.T) {
	dir := t.TempDir()
	writeConf(t, dir, legacyConf)
	if _, err := LoadConfig(dir); err == nil || !strings.Contains(err.Error(), "先跑 rosetta migrate") {
		t.Fatalf("旧配置要报错，说先跑 rosetta migrate：%v", err)
	}
	seedLegacy(t, dir)
	var out bytes.Buffer
	if err := Migrate(dir, &out); err == nil || !strings.Contains(err.Error(), `号 gone 的上游 "nope" 不在 rosetta.yaml 的 upstreams 里`) {
		t.Fatalf("上游不在的号要报出来：%v\n%s", err, out.String())
	}
	got := accountsIn(t, dir)
	for id, want := range map[string]string{
		"cx01": `"openai" "openai" "" "" ""`,
		"ak01": `"anthropic" "anthropic" "" "" ""`,
		"ds01": `"deepseek" "deepseek" "https://api.deepseek.com/anthropic" "claude" "models: [\"deepseek-*\"]\n"`,
		"km01": `"deepseek" "deepseek" "https://api.kimi.test/v1" "responses" "params: {max_tokens: 1000}\n"`,
		"gone": `"" "" "" "" ""`,
	} {
		a := got[id]
		if s := fmt.Sprintf("%q %q %q %q %q", a.Plugin, a.Platform, a.BaseURL, a.Format, a.Options); s != want {
			t.Errorf("%s：得 %s，要 %s", id, s, want)
		}
	}
	// 打出的段：openai 的白名单和别名、anthropic 的 count_tokens；兼容接口两个上游，不进插件设置。
	var printed struct {
		Settings map[string]map[string]any `yaml:"plugin_settings"`
	}
	if err := yaml.Unmarshal(out.Bytes(), &printed); err != nil {
		t.Fatalf("打出的段不是 YAML：%v\n%s", err, out.String())
	}
	if s := fmt.Sprint(printed.Settings); s != `map[anthropic:map[count_tokens:upstream] openai:map[model_map:map[claude-*:gpt-6.1-sol] models:[gpt-*]]]` {
		t.Fatalf("打出的段：%s\n%s", s, out.String())
	}
	t.Logf("rosetta migrate 打出：\n%s", out.String())
	checkMigrated(t, dir, out.String(), got)
}

// checkMigrated 换上打出的段：配置能加载，迁移过的号都能用；再跑一次只报没迁移的号。
func checkMigrated(t *testing.T, dir, printed string, got map[string]store.Account) {
	t.Helper()
	_, seg, _ := strings.Cut(printed, "plugin_settings:")
	writeConf(t, dir, "listen: 127.0.0.1:0\ndatabase: data/rosetta.db\nplugin_settings:"+seg)
	if err := os.MkdirAll(filepath.Join(dir, "resources", "claude-code", "2.1.331"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "resources", "claude-code", "2.1.331", "subscriber-extras.json"),
		[]byte(`{"tools":{"cli":[]},"user_email":"x {email}"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	pluginids.Seed(t, dir)
	cfg, err := LoadConfig(dir)
	if err != nil {
		t.Fatalf("换上打出的段以后：%v", err)
	}
	st, err := OpenStore(cfg) // 打开数据库时号的插件类型换成插件编号（migrateStore）
	if err != nil {
		t.Fatal(err)
	}
	accts, err := st.Accounts(context.Background())
	_ = st.Close()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range accts {
		if a.ID == "gone" {
			continue
		}
		if want := pluginids.ByType[got[a.ID].Plugin]; a.Plugin != want {
			t.Errorf("号 %s 的插件：得 %q，要编号 %q", a.ID, a.Plugin, want)
		}
		if err := checkAccount(cfg, resolved(cfg, a.Business())); err != nil {
			t.Errorf("迁移后的号 %s 不能用：%v", a.ID, err)
		}
	}
	var out bytes.Buffer
	if err := Migrate(dir, &out); err == nil || !strings.Contains(err.Error(), "号 gone") || strings.Contains(out.String(), "号 cx01") {
		t.Fatalf("再跑一次只报没迁移的号：%v\n%s", err, out.String())
	}
}

func writeConf(t *testing.T, dir, conf string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "rosetta.yaml"), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
}

// seedLegacy 加几个迁移前的号（插件为空，Legacy 是原来的上游名）；gone 的上游不在配置里。
func seedLegacy(t *testing.T, dir string) {
	t.Helper()
	ctx := context.Background()
	st, err := sqlite.Open(ctx, filepath.Join(dir, "data", "rosetta.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	for _, a := range []store.Account{
		{ID: "cx01", Legacy: "cx", Auth: account.AuthOAuth},
		{ID: "ak01", Legacy: "anth", Auth: account.AuthAPIKey},
		{ID: "ds01", Legacy: "deepseek", Auth: account.AuthAPIKey},
		{ID: "km01", Legacy: "kimi", Auth: account.AuthAPIKey},
		{ID: "gone", Legacy: "nope", Auth: account.AuthAPIKey},
	} {
		a.Enabled = true
		if err := st.AddAccount(ctx, a, store.Credential{AccessToken: "test-access", RefreshToken: "test-refresh", State: store.StateOK}); err != nil {
			t.Fatal(err)
		}
	}
}

// accountsIn 读配置目录的数据库里的号，按名字。
func accountsIn(t *testing.T, dir string) map[string]store.Account {
	t.Helper()
	st, err := sqlite.Open(context.Background(), filepath.Join(dir, "data", "rosetta.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	as, err := st.Accounts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]store.Account{}
	for _, a := range as {
		out[a.ID] = a
	}
	return out
}
