package admin_test

import "testing"

// 导入 sub2api 的 API Key 号：平台照写（deepseek、zhipu 等旧平台别名映射到当前平台名；地址照写、格式 chat）；本程序没有的平台、不收 key 的平台、
// 自定义地址的 anthropic 号不导入，写原因。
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
		key("mm", "minimax", "https://api.minimax.cn"),
		key("bl", "bailian", "https://dashscope.aliyuncs.com/compatible-mode/v1"),
		key("xx", "mystery", "https://relay.example.invalid"),
		key("oai", "openai", "https://api.openai.com"),
		key("ant", "anthropic", ""),
		key("relay", "anthropic", "https://relay.example.invalid"),
	}}
	rows := postImport(t, e, true, map[string]any{"sources": []source{{Name: "粘贴", Data: jsonOf(map[string]any{"data": export})}}})
	for k, w := range map[string]string{"粘贴#1": "add deepseek", "粘贴#2": "add zai", "粘贴#3": "add moonshot",
		"粘贴#4": "add minimax", "粘贴#5": "add aliyun", "粘贴#6": "fail 暂不支持平台 mystery",
		"粘贴#7": "fail 平台 OpenAI 不支持 apikey 账号", "粘贴#8": "add anthropic",
		"粘贴#9": "fail 不支持自定义地址的 Anthropic API Key 账号"} {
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
	if a := as["zp"]; a.Platform != "zai" || a.Format != "chat" || a.BaseURL != "https://open.bigmodel.cn/api/paas/v4" {
		t.Errorf("号 zp：%+v", a)
	}
	if a := as["km"]; a.Platform != "moonshot" || a.Format != "chat" || a.BaseURL != "https://api.moonshot.cn/v1" {
		t.Errorf("号 km：%+v", a)
	}
	if a := as["mm"]; a.Platform != "minimax" || a.Format != "chat" || a.BaseURL != "https://api.minimax.cn/v1" {
		t.Errorf("号 mm：%+v", a)
	}
	if a := as["bl"]; a.Platform != "aliyun" || a.Format != "chat" || a.BaseURL != "https://dashscope.aliyuncs.com/compatible-mode/v1" {
		t.Errorf("号 bl：%+v", a)
	}
}

// 导入 sub2api 的 DeepSeek 号按上游协议（credentials.api_protocol）定格式：anthropic → claude（地址照写），
// responses → responses（地址空着，用平台默认），chat_completions、adaptive、没写 → chat（地址补 /v1）。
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
