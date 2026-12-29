package app

import (
	"os"
	"path/filepath"
	"testing"

	"rosetta/account"
	"rosetta/config"
	convanthropic "rosetta/conv/anthropic"
	"rosetta/conv/codex"
	"rosetta/sdk/cred"
)

// accountSettings（执行器读的平台选项，11-27）：号写了的用号的，没写的用平台设置的，都没写用默认值（official.yaml）；
// 号的转换器没有这些值（anthropic 的 key 号）、还没有号（登录）时用平台设置；号改了设置马上重算。不要资源（没放资源照样能刷新）。
func TestAccountSettings(t *testing.T) {
	dir := t.TempDir()
	conf := "listen: 127.0.0.1:0\ndatabase: data/rosetta.db\nplatforms:\n" +
		"  openai: {token_url: \"http://platform/token\", refresh_skew: 60}\n" +
		"  anthropic: {client_id: platform-client}\n"
	if err := os.WriteFile(filepath.Join(dir, "rosetta.yaml"), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	// 写了 anthropic 的平台设置，加载配置时要读它的资源：放一份合成的（同 app/anthropic_test.go）
	res := filepath.Join(dir, "resources/claude-code/2.1.358")
	if err := os.MkdirAll(res, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(res, "subscriber-extras.json"), []byte(`{"user_email": "email {email}"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	l, err := config.NewLoader(dir, Wiring, checkOptions, nil)
	if err != nil {
		t.Fatal(err)
	}
	accts := map[string]account.Account{} // 网关快照里的号（执行器只拿到 cred.Account，按编号找回整个号）
	find := func(id string) (account.Account, bool) { a, ok := accts[id]; return a, ok }
	oa := newAccountSettings(l.Current, "openai", find)
	cx := account.Account{ID: "cx01", Platform: "openai", Auth: account.AuthOAuth, Options: "token_url: http://account/token\n"}
	accts[cx.ID] = cx
	got := oa.of(cx.View()).(*codex.Options)
	if got.TokenURL != "http://account/token" || got.RefreshSkew != 60 || got.ClientID != codex.Defaults().ClientID {
		t.Errorf("号的设置：令牌地址 %s，提前刷新 %d，client_id 对 %v", got.TokenURL, got.RefreshSkew, got.ClientID == codex.Defaults().ClientID)
	}
	if got := oa.of(cred.Account{}).(*codex.Options); got.TokenURL != "http://platform/token" {
		t.Errorf("登录（没有号）用平台设置：%s", got.TokenURL)
	}
	if got := oa.of(cred.Account{ID: "cx99", Auth: cred.AuthOAuth}).(*codex.Options); got.TokenURL != "http://platform/token" {
		t.Errorf("快照里没有的号用平台设置：%s", got.TokenURL)
	}
	cx.Options = "refresh_skew: 7\n"
	accts[cx.ID] = cx
	if got := oa.of(cx.View()).(*codex.Options); got.TokenURL != "http://platform/token" || got.RefreshSkew != 7 {
		t.Errorf("号改了设置要重算：%s %d", got.TokenURL, got.RefreshSkew)
	}
	an := newAccountSettings(l.Current, "anthropic", find)
	key := account.Account{ID: "ak01", Platform: "anthropic", Auth: account.AuthAPIKey}
	accts[key.ID] = key
	if got, ok := an.of(key.View()).(*convanthropic.SubOptions); !ok || got.ClientID != "platform-client" || got.ModelsPath != "/v1/models" {
		t.Errorf("key 号用平台设置（订阅号转换器的前两层）：%v", ok)
	}
}
