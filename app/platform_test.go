package app

import (
	"testing"

	"rosetta/account"
	"rosetta/config"
)

func TestResolvedBase(t *testing.T) {
	cfg := &config.Config{}
	withSettings := &config.Config{}
	withSettings.Platforms = map[string]config.PlatformSettings{"deepseek": {HostSettings: config.HostSettings{BaseURL: "https://set.test"}}}
	ds := func(format, base string) account.Account {
		return account.Account{Auth: account.AuthAPIKey, Platform: "deepseek", Format: format, BaseURL: base}
	}
	for _, c := range []struct {
		cfg  *config.Config
		a    account.Account
		want string
	}{
		{cfg, ds("claude", ""), "https://api.deepseek.com/anthropic"},
		{cfg, ds("chat", ""), "https://api.deepseek.com"},
		{cfg, ds("responses", ""), "https://api.deepseek.com"},
		{cfg, ds("claude", "https://mine.test/"), "https://mine.test"},
		{withSettings, ds("claude", ""), "https://set.test"},
		{cfg, account.Account{Platform: "anthropic", Auth: account.AuthAPIKey}, "https://api.anthropic.com"},
	} {
		if got := resolved(c.cfg, c.a).BaseURL; got != c.want {
			t.Errorf("%+v：得 %q，要 %q", c.a, got, c.want)
		}
	}
}

// 平台设置按格式分别写地址：号没写地址时按自己的格式取；没有该格式地址时回退旧的 base_url，再回退平台默认。
func TestResolvedPerFormatBase(t *testing.T) {
	cfg := &config.Config{}
	cfg.Platforms = map[string]config.PlatformSettings{"deepseek": {HostSettings: config.HostSettings{
		BaseURLClaude: "https://set.test/claude", BaseURLChat: "https://set.test/chat",
	}}}
	for _, c := range []struct{ format, want string }{
		{"claude", "https://set.test/claude"},
		{"chat", "https://set.test/chat"},
		{"responses", "https://api.deepseek.com"},
	} {
		a := account.Account{Platform: "deepseek", Auth: account.AuthAPIKey, Format: c.format}
		if got := resolved(cfg, a).BaseURL; got != c.want {
			t.Errorf("%s：得 %q，要 %q", c.format, got, c.want)
		}
	}
	cfg.Platforms["deepseek"] = config.PlatformSettings{HostSettings: config.HostSettings{BaseURL: "https://old.test", BaseURLChat: "https://new.test"}}
	a := account.Account{Platform: "deepseek", Auth: account.AuthAPIKey, Format: "chat"}
	if got := resolved(cfg, a).BaseURL; got != "https://new.test" {
		t.Errorf("按格式地址优先于旧 base_url：得 %q", got)
	}
	a.Format = "responses"
	if got := resolved(cfg, a).BaseURL; got != "https://old.test" {
		t.Errorf("旧 base_url 回退：得 %q", got)
	}
	cfg.Platforms["google"] = config.PlatformSettings{HostSettings: config.HostSettings{BaseURLAntigravity: "https://agy.test"}}
	if got := resolved(cfg, account.Account{Platform: "google", Auth: account.AuthOAuth}).BaseURL; got != "https://agy.test" {
		t.Errorf("antigravity 格式地址：得 %q", got)
	}
}
