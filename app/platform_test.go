package app

import (
	"strings"
	"testing"

	"rosetta/account"
	"rosetta/config"
	"rosetta/platform"
	"rosetta/sdk/llm/reg"
)

// 平台目录是框架预置的一张表（用户 11-27 定）：8 个平台，按这个先后；每个都有显示名、#rrggbb 颜色、SVG 图标，只有黑白字标的平台
// 带深色主题的图标。插件只引用平台名：anthropic、openai、google、deepseek 各适用一个。
func TestPlatforms(t *testing.T) {
	var names []string
	for _, pf := range platformDocs() {
		names = append(names, pf.Name)
		if pf.Title == "" || !platformColor.MatchString(pf.Color) || !strings.HasPrefix(strings.TrimSpace(strings.TrimPrefix(pf.Icon,
			`<?xml version="1.0" encoding="UTF-8"?>`)), "<") || !strings.Contains(pf.Icon, "<svg") {
			t.Errorf("平台 %s：%+v", pf.Name, pf)
		}
		if dark := pf.IconDark != ""; dark != (pf.Name == "openai" || pf.Name == "kimi") {
			t.Errorf("平台 %s 的深色图标：%v", pf.Name, dark)
		}
	}
	if got := strings.Join(names, ","); got != "anthropic,openai,antigravity,deepseek,kimi,zhipu,minimax,openrouter" {
		t.Errorf("平台目录：%s", got)
	}
	want := map[string]string{"anthropic": "anthropic", "openai": "openai", "google": "antigravity", "deepseek": "deepseek"}
	for _, d := range pluginDocs(typeCfg(), nil) {
		var got []string
		for _, pf := range d.Platforms {
			got = append(got, pf.Name)
		}
		if strings.Join(got, ",") != want[d.Type] {
			t.Errorf("插件 %s 的平台：得 %v，要 %s", d.Type, got, want[d.Type])
		}
	}
}

// 平台写错了登记表就报错：没写平台、重复、目录里没有又没带来；带来的平台名字写法、没有显示名、颜色写法。
func TestCheckPlatforms(t *testing.T) {
	ok := reg.Platform{Name: "echo", Title: "Echo", Color: "#000000"}
	cases := map[string]struct {
		names []string
		news  []reg.Platform
		want  string
	}{
		"没写":    {nil, nil, "没有写适用平台"},
		"重复":    {[]string{"kimi", "kimi"}, nil, `"kimi" 重复`},
		"目录里没有": {[]string{"echo"}, nil, "不在平台目录里"},
		"名字写法":  {[]string{"A b"}, []reg.Platform{{Name: "A b", Title: "A", Color: "#000000"}}, "小写字母开头"},
		"没有显示名": {[]string{"echo"}, []reg.Platform{{Name: "echo", Color: "#000000"}}, "没有显示名"},
		"颜色":    {[]string{"echo"}, []reg.Platform{{Name: "echo", Title: "Echo", Color: "orange"}}, "#rrggbb"},
	}
	for name, c := range cases {
		p := &pluginInfo{Plugin: reg.Plugin{Name: "x", Platforms: c.names, NewPlatforms: c.news}}
		errs := checkPlatforms(p)
		if len(errs) != 1 || !strings.Contains(errs[0].Error(), c.want) {
			t.Errorf("%s：%v，要含 %q", name, errs, c.want)
		}
	}
	for _, p := range []*pluginInfo{
		{Plugin: reg.Plugin{Name: "x", Platforms: []string{"kimi"}}},
		{Plugin: reg.Plugin{Name: "x", Platforms: []string{"echo", "kimi"}, NewPlatforms: []reg.Platform{ok}}},
	} {
		if errs := checkPlatforms(p); len(errs) != 0 {
			t.Errorf("对的平台 %v：%v", p.Platforms, errs)
		}
	}
}

// 平台目录 = 预置的 + 插件带来的（按插件先后接在后面）；带来的和目录里已有的重名时报错。
func TestPlatformCatalog(t *testing.T) {
	m := map[string]*pluginInfo{
		"b": {Plugin: reg.Plugin{Name: "b", Order: 2, Platforms: []string{"echo2"}, NewPlatforms: []reg.Platform{{Name: "echo2", Title: "E2"}}}},
		"a": {Plugin: reg.Plugin{Name: "a", Order: 1, Platforms: []string{"echo"}, NewPlatforms: []reg.Platform{{Name: "echo", Title: "E"}}}},
	}
	list, by, err := buildCatalog(m)
	if err != nil || len(list) != len(platform.Catalog)+2 || list[len(list)-2].Name != "echo" || list[len(list)-1].Name != "echo2" || by["echo2"].Title != "E2" {
		t.Fatalf("合并后：%+v %v", list, err)
	}
	m["a"].NewPlatforms = []reg.Platform{{Name: "kimi", Title: "K"}}
	if _, _, err := buildCatalog(m); err == nil || !strings.Contains(err.Error(), `"kimi" 在平台目录里已经有了`) {
		t.Fatalf("重名：%v", err)
	}
}

// 号没写地址时的地址：号的 > 插件设置的 > 插件这个格式的默认地址（转换器登记的）。
func TestResolvedBase(t *testing.T) {
	cfg := typeCfg()
	withSettings := typeCfg()
	withSettings.Settings = map[string]config.PluginSettings{"deepseek": {HostSettings: config.HostSettings{BaseURL: "https://set.test"}}}
	ds := func(format, base string) account.Account {
		return account.Account{Plugin: "deepseek", Auth: account.AuthAPIKey, Platform: "deepseek", Format: format, BaseURL: base}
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
		{cfg, account.Account{Plugin: "anthropic", Auth: account.AuthAPIKey}, "https://api.anthropic.com"},
	} {
		if got := resolved(c.cfg, c.a).BaseURL; got != c.want {
			t.Errorf("%+v：得 %q，要 %q", c.a, got, c.want)
		}
	}
}

// 号的平台：只有一个平台的插件可以不写，也可以写那个；写别的平台报错。
func TestCheckPlatform(t *testing.T) {
	for _, c := range []struct {
		plugin, platform string
		ok               bool
	}{
		{"openai", "", true}, {"openai", "openai", true}, {"openai", "anthropic", false},
		{"deepseek", "deepseek", true}, {"deepseek", "", true}, {"deepseek", "kimi", false},
	} {
		err := checkPlatform(typeCfg(), plugins[c.plugin], account.Account{Plugin: c.plugin, Platform: c.platform})
		if (err == nil) != c.ok {
			t.Errorf("%s %q：%v", c.plugin, c.platform, err)
		}
	}
}
