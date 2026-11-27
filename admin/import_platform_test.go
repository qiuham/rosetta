package admin_test

import (
	"testing"

	"rosetta/admin"
)

// 导入 sub2api 的 API Key 号（v5-deepseek）：按号的平台挂适用它的插件（deepseek → DeepSeek 插件，地址照写、格式 chat）；
// 没有插件适用的平台（智谱、Kimi、写了别的地址的 OpenAI……）不导入，原因“暂无插件”；官方地址的 anthropic 号挂 Anthropic。
func TestImportPlatform(t *testing.T) {
	e, _ := newOAuthEnv(t)
	key := func(name, platform, base string) map[string]any {
		return map[string]any{"name": name, "platform": platform, "type": "apikey",
			"credentials": map[string]any{"api_key": "test-key-" + name, "base_url": base}}
	}
	export := map[string]any{"type": "sub2api-data", "version": 1, "accounts": []map[string]any{
		key("ds", "deepseek", "https://api.deepseek.com"),
		key("zp", "zhipu", "https://open.bigmodel.cn/api/paas/v4"),
		key("km", "kimi", "https://api.moonshot.cn/v1"),
		key("oai", "openai", "https://api.openai.com"),
		key("ant", "anthropic", ""),
	}}
	rows := postImport(t, e, true, map[string]any{"sources": []source{{Name: "粘贴", Data: jsonOf(map[string]any{"data": export})}}})
	for k, w := range map[string]string{"粘贴#1": "add deepseek", "粘贴#2": "fail 暂无插件", "粘贴#3": "fail 暂无插件",
		"粘贴#4": "fail 暂无插件", "粘贴#5": "add anthropic"} {
		got := rows[k].Action + " " + rows[k].Platform
		if rows[k].Action != "add" {
			got = rows[k].Action + " " + rows[k].Reason
		}
		if got != w {
			t.Errorf("%s：%q，要 %q", k, got, w)
		}
	}
	as := accountsOf(t, e)
	if a := as["ds"]; a.Platform != "deepseek" || a.Format != "chat" || a.BaseURL != "https://api.deepseek.com/v1" {
		t.Errorf("号 ds：%+v", a)
	}
	if _, ok := as["zp"]; ok {
		t.Error("智谱暂无插件，不该导入")
	}
}

// GuessPlatform：插件只有一个平台时是这个平台；几个时平台名对得上用它，对不上是空串（要人选）。
func TestGuessPlatform(t *testing.T) {
	multi := admin.PluginDoc{Platforms: []admin.PlatformDoc{{Name: "a"}, {Name: "b"}}}
	for _, c := range []struct {
		d         admin.PluginDoc
		hint, out string
	}{
		{multi, "A", "a"},
		{multi, "x", ""},
		{admin.PluginDoc{Platforms: []admin.PlatformDoc{{Name: "a"}}}, "x", "a"},
	} {
		if got := admin.GuessPlatform(c.d, c.hint); got != c.out {
			t.Errorf("%q：%q，要 %q", c.hint, got, c.out)
		}
	}
}
