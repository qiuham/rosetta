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

// 导入 sub2api 的 DeepSeek 号按上游协议（credentials.api_protocol）定格式：anthropic → claude（地址照写），
// responses → responses（地址空着，用插件默认），chat_completions、adaptive、没写 → chat（地址补 /v1）。
// 11-29 线上导入的号是 anthropic 协议，以前一律导成 chat、地址拼成 …/anthropic/v1，发不出去。
func TestImportProtocol(t *testing.T) {
	e, _ := newOAuthEnv(t)
	ds := func(name, protocol, base string) map[string]any {
		c := map[string]any{"api_key": "test-key-" + name, "base_url": base}
		if protocol != "" {
			c["api_protocol"] = protocol
		}
		return map[string]any{"name": name, "platform": "deepseek", "type": "apikey", "credentials": c}
	}
	export := map[string]any{"type": "sub2api-data", "version": 1, "accounts": []map[string]any{
		ds("ant", "anthropic", "https://api.deepseek.com/anthropic/"),
		ds("rsp", "responses", "https://api.deepseek.com"),
		ds("cc", "chat_completions", "https://api.deepseek.com"),
		ds("ada", "adaptive", "https://api.deepseek.com"),
		ds("none", "", "https://api.deepseek.com"),
	}}
	rows := postImport(t, e, true, map[string]any{"sources": []source{{Name: "粘贴", Data: jsonOf(map[string]any{"data": export})}}})
	for k, r := range rows {
		if r.Action != "add" {
			t.Errorf("%s：%s %s", k, r.Action, r.Reason)
		}
		for _, d := range r.Dropped {
			if d.Field == "credentials.api_protocol" {
				t.Errorf("%s：api_protocol 读了，不该列进没带过来", k)
			}
		}
	}
	as := accountsOf(t, e)
	for id, w := range map[string][2]string{
		"ant":  {"claude", "https://api.deepseek.com/anthropic"},
		"rsp":  {"responses", ""},
		"cc":   {"chat", "https://api.deepseek.com/v1"},
		"ada":  {"chat", "https://api.deepseek.com/v1"},
		"none": {"chat", "https://api.deepseek.com/v1"},
	} {
		if a := as[id]; a.Format != w[0] || a.BaseURL != w[1] {
			t.Errorf("号 %s：格式 %q 地址 %q，要 %q %q", id, a.Format, a.BaseURL, w[0], w[1])
		}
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
