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
