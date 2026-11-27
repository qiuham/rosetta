package app

import (
	"os"
	"path/filepath"
	"testing"

	"rosetta/account"
	"rosetta/admin"
	"rosetta/config"
	convanthropic "rosetta/conv/anthropic"
	"rosetta/conv/codex"
	"rosetta/official"
	"rosetta/sdk/cred"
	"rosetta/testsupport/pluginids"
)

// accountSettings（执行器读的插件选项，11-27）：号写了的用号的，没写的用插件设置的，都没写用默认值（official.yaml）；
// 号的转换器没有这些值（anthropic 的 key 号）、还没有号（登录）时用插件设置；号改了设置马上重算。不要资源（没放资源照样能刷新）。
func TestAccountSettings(t *testing.T) {
	dir := t.TempDir()
	conf := "listen: 127.0.0.1:0\ndatabase: data/rosetta.db\nplugin_settings:\n" +
		"  openai: {token_url: \"http://plugin/token\", refresh_skew: 60}\n" +
		"  anthropic: {client_id: plugin-client}\n"
	if err := os.WriteFile(filepath.Join(dir, "rosetta.yaml"), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	// 写了 anthropic 的插件设置，加载配置时要读它的资源：放一份合成的（同 app/anthropic_test.go）
	res := filepath.Join(dir, "resources/claude-code/2.1.331")
	if err := os.MkdirAll(res, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(res, "subscriber-extras.json"), []byte(`{"user_email": "email {email}"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	pluginids.Seed(t, dir)
	l, err := config.NewLoader(dir, Wiring, checkOptions, nil)
	if err != nil {
		t.Fatal(err)
	}
	accts := map[string]account.Account{} // 网关快照里的号（执行器只拿到 cred.Account，按编号找回整个号）
	find := func(id string) (account.Account, bool) { a, ok := accts[id]; return a, ok }
	oa := newAccountSettings(l.Current, pluginids.OpenAI, find)
	cx := account.Account{ID: "cx01", Plugin: pluginids.OpenAI, Auth: account.AuthOAuth, Options: "token_url: http://account/token\n"}
	accts[cx.ID] = cx
	got := oa.of(cx.View()).(*codex.Options)
	if got.TokenURL != "http://account/token" || got.RefreshSkew != 60 || got.ClientID != codex.Defaults().ClientID {
		t.Errorf("号的设置：令牌地址 %s，提前刷新 %d，client_id 对 %v", got.TokenURL, got.RefreshSkew, got.ClientID == codex.Defaults().ClientID)
	}
	if got := oa.of(cred.Account{}).(*codex.Options); got.TokenURL != "http://plugin/token" {
		t.Errorf("登录（没有号）用插件设置：%s", got.TokenURL)
	}
	if got := oa.of(cred.Account{ID: "cx99", Auth: cred.AuthOAuth}).(*codex.Options); got.TokenURL != "http://plugin/token" {
		t.Errorf("快照里没有的号用插件设置：%s", got.TokenURL)
	}
	cx.Options = "refresh_skew: 7\n"
	accts[cx.ID] = cx
	if got := oa.of(cx.View()).(*codex.Options); got.TokenURL != "http://plugin/token" || got.RefreshSkew != 7 {
		t.Errorf("号改了设置要重算：%s %d", got.TokenURL, got.RefreshSkew)
	}
	an := newAccountSettings(l.Current, pluginids.Anthropic, find)
	key := account.Account{ID: "ak01", Plugin: pluginids.Anthropic, Auth: account.AuthAPIKey}
	accts[key.ID] = key
	if got, ok := an.of(key.View()).(*convanthropic.SubOptions); !ok || got.ClientID != "plugin-client" || got.ModelsPath != "/v1/models" {
		t.Errorf("key 号用插件设置（订阅号转换器的前两层）：%v", ok)
	}
}

// 插件页的模拟客户端（用户 11-27 定）：客户端名取插件声明的 Client，版本是 client_version 现在的值（插件设置改了跟着变）；
// 兼容接口不模拟官方客户端，没有。
func TestPluginClient(t *testing.T) {
	dir := t.TempDir()
	conf := "listen: 127.0.0.1:0\ndatabase: data/rosetta.db\nplugin_settings:\n  openai: {client_version: 9.9.9}\n"
	if err := os.WriteFile(filepath.Join(dir, "rosetta.yaml"), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	pluginids.Seed(t, dir)
	l, err := config.NewLoader(dir, Wiring, checkOptions, nil)
	if err != nil {
		t.Fatal(err)
	}
	cfg := l.Current()
	ps := admin.PluginState{ID: pluginids.OpenAI}
	latest := official.Saved{Clients: map[string]official.SavedClient{"Codex": {Latest: "9.9.10"}, "agy": {Error: "回 404"}}}
	officialOf(&ps, cfg, cfg.PluginTypes[pluginids.OpenAI], latest)
	if ps.Client != "Codex" || ps.ClientVersion != "9.9.9" || ps.Latest != "9.9.10" {
		t.Errorf("OpenAI 的模拟客户端：%q %q，最新 %q", ps.Client, ps.ClientVersion, ps.Latest)
	}
	ps = admin.PluginState{ID: pluginids.Anthropic}
	officialOf(&ps, cfg, cfg.PluginTypes[pluginids.Anthropic], latest)
	if ps.Client != "Claude Code" || ps.ClientVersion != convanthropic.SubDefaults().ClientVersion || ps.Latest != "" {
		t.Errorf("Anthropic 没写插件设置，用默认值：%q %q", ps.Client, ps.ClientVersion)
	}
	ps = admin.PluginState{ID: pluginids.DeepSeek}
	officialOf(&ps, cfg, cfg.PluginTypes[pluginids.DeepSeek], latest)
	if ps.Client != "" || ps.ClientVersion != "" {
		t.Errorf("兼容接口没有模拟客户端：%q %q", ps.Client, ps.ClientVersion)
	}
}
