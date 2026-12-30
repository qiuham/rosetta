package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"rosetta/account"
	"rosetta/config"
	"rosetta/convgen"
	"rosetta/sdk/llm"
)

// 提交的登记表和 conv/* 一致：改了转换器包没重新生成（go run ./cmd/convgen），这里就不过。
func TestRegistryUpToDate(t *testing.T) {
	want, err := convgen.Generate("..")
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(convgen.Out[len("app/"):])
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatalf("%s 和 conv/* 不一致：在仓库根目录跑 go run ./cmd/convgen 再提交", convgen.Out)
	}
}

// 按平台汇总出的信息（暂定名）：平台划分照 CPA 的 provider，执行器、格式、固定头、认证方式和以前按执行器汇总的表相同
// （执行器 anthropic → 平台 anthropic，openai → openai，google → google，compatible → compatible）；登记表自洽。
func TestPlatforms(t *testing.T) {
	if registryErr != nil {
		t.Fatal(registryErr)
	}
	oauth, key := account.AuthOAuth, account.AuthAPIKey
	type info struct {
		executor string
		formats  []llm.Format
		fixed    []string
		auths    []account.Auth
		baseURLs map[llm.Format]string
		http1    bool
	}
	want := map[string]info{
		// 第 2 步：Codex 照官方 0.180.0 组装，固定头换成官方的小写头名、按请求算出来的头和 WebSocket 握手的头。
		"openai": {"openai", []llm.Format{llm.FormatResponses}, []string{"authorization", "chatgpt-account-id", "content-type",
			"accept", "accept-encoding", "session-id", "thread-id", "x-client-request-id", "x-codex-window-id", "x-codex-turn-metadata",
			"x-codex-turn-state", "openai-beta", "sec-websocket-key", "sec-websocket-version", "sec-websocket-extensions"},
			[]account.Auth{oauth}, map[llm.Format]string{llm.FormatResponses: "https://chatgpt.com/backend-api/codex"}, false},
		"anthropic": {"anthropic", []llm.Format{llm.FormatClaude}, []string{"X-Api-Key", "Authorization", "Content-Type", "Accept"},
			[]account.Auth{oauth, key}, map[llm.Format]string{llm.FormatClaude: "https://api.anthropic.com"}, false},
		// v5-deepseek：默认地址按格式，claude 格式带 /anthropic（DeepSeek 官方文档）。
		"deepseek": {"deepseek", []llm.Format{llm.FormatChat, llm.FormatClaude, llm.FormatResponses}, []string{"X-Api-Key", "Authorization", "Content-Type", "Accept"},
			[]account.Auth{key}, map[llm.Format]string{llm.FormatChat: "https://api.deepseek.com", llm.FormatClaude: "https://api.deepseek.com/anthropic",
				llm.FormatResponses: "https://api.deepseek.com"}, false},
		"google": {"google", []llm.Format{llm.FormatAntigravity}, []string{"Authorization", "Content-Type"},
			[]account.Auth{oauth}, map[llm.Format]string{llm.FormatAntigravity: "https://daily-cloudcode-pa.googleapis.com"}, true},
		"minimax": {"apikey", []llm.Format{llm.FormatChat, llm.FormatClaude, llm.FormatResponses}, []string{"X-Api-Key", "Authorization", "Content-Type", "Accept"},
			[]account.Auth{key}, map[llm.Format]string{llm.FormatChat: "https://api.minimax.cn/v1", llm.FormatClaude: "https://api.minimax.cn/anthropic",
				llm.FormatResponses: "https://api.minimax.cn/v1"}, false},
		"zai": {"apikey", []llm.Format{llm.FormatChat, llm.FormatClaude, llm.FormatResponses}, []string{"X-Api-Key", "Authorization", "Content-Type", "Accept"},
			[]account.Auth{key}, map[llm.Format]string{llm.FormatChat: "https://open.bigmodel.cn/api/coding/paas/v4", llm.FormatClaude: "https://open.bigmodel.cn/api/anthropic",
				llm.FormatResponses: "https://open.bigmodel.cn/api/v1"}, false},
		"moonshot": {"apikey", []llm.Format{llm.FormatChat, llm.FormatClaude, llm.FormatResponses}, []string{"X-Api-Key", "Authorization", "Content-Type", "Accept"},
			[]account.Auth{key}, map[llm.Format]string{llm.FormatChat: "https://api.kimi.com/coding/v1", llm.FormatClaude: "https://api.kimi.com/coding",
				llm.FormatResponses: "https://api.kimi.com/coding/v1"}, false},
		"aliyun": {"apikey", []llm.Format{llm.FormatChat, llm.FormatClaude, llm.FormatResponses}, []string{"X-Api-Key", "Authorization", "Content-Type", "Accept"},
			[]account.Auth{key}, map[llm.Format]string{llm.FormatChat: "https://token-plan.cn-beijing.maas.aliyuncs.com/compatible-mode/v1", llm.FormatClaude: "https://token-plan.cn-beijing.maas.aliyuncs.com/apps/anthropic",
				llm.FormatResponses: "https://token-plan.cn-beijing.maas.aliyuncs.com/compatible-mode/v1"}, false},
	}
	got := map[string]info{}
	for name, p := range platforms {
		got[name] = info{p.executor, p.formats, p.fixed, p.auths, p.baseURLs, p.http1}
		if p.Title == "" {
			t.Errorf("平台 %s 缺显示名", name)
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("按平台汇总：\n%+v\n要\n%+v", got, want)
	}
	if got := platformNames(); !slices.Equal(got, []string{"anthropic", "openai", "google", "deepseek", "minimax", "zai", "moonshot", "aliyun"}) {
		t.Fatal(got)
	}
}

// 设置表单（用户 11-26）：每个选项都有中文名（title）和不超过 20 个字的说明；公共选项在所有平台里同一组（x-section，
// 每个选项都有组见 TestEveryOptionHasSection）；错误表的“怎么处理”是这个转换器许用的预设，带中文。
func TestConverterSchemaTitles(t *testing.T) {
	docs, err := converterDocs(&config.Config{})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range docs {
		var s map[string]any
		if err := json.Unmarshal(d.Schema, &s); err != nil {
			t.Fatal(err)
		}
		checkTitles(t, d.Name, "", s)
		if d.Auth == "" {
			continue // 客户端转换器：只有地址、密钥位置这几项，没有模型、错误表、请求头
		}
		checkGroups(t, d.Name, s)
		sig := s["properties"].(map[string]any)["errors"].(map[string]any)["items"].(map[string]any)["properties"].(map[string]any)["signal"].(map[string]any)
		enum, titles := sig["enum"].([]any), sig["x-enum-titles"].([]any)
		if len(enum) == 0 || len(enum) != len(titles) || !slices.Contains(enum, any("retry_other")) {
			t.Errorf("%s 错误表的处理方式：%v %v", d.Name, enum, titles)
		}
		if d.Name == "google" && slices.Contains(enum, any("strip_thinking")) {
			t.Errorf("google 不许用 strip_thinking：%v", enum)
		}
	}
}

// 号用哪个转换器：平台、认证方式对得上，平台有几种格式时格式也对得上；对不上时说清楚。
func TestConverterOf(t *testing.T) {
	for _, e := range registry {
		if !slices.Contains(knownAuths, account.Auth(e.Auth)) {
			t.Errorf("%s 的认证方式 %q 业务包不认识", e.Name, e.Auth)
		}
	}
	for _, c := range []struct {
		platform string
		format   llm.Format
		auth     account.Auth
		want     string
	}{
		{"openai", "", account.AuthOAuth, "codex"},
		{"anthropic", "", account.AuthAPIKey, "anthropic-key"},
		{"anthropic", "", account.AuthOAuth, "anthropic-sub"},
		{"google", "", account.AuthOAuth, "antigravity"},
		{"deepseek", llm.FormatClaude, account.AuthAPIKey, "deepseek-claude"},
		{"deepseek", llm.FormatResponses, account.AuthAPIKey, "deepseek-responses"},
		{"deepseek", llm.FormatChat, account.AuthAPIKey, "deepseek-chat"},
		{"openai", "", account.AuthAPIKey, "平台 OpenAI 不支持 apikey 账号，支持：[oauth]"},
		{"codex", "", account.AuthOAuth, "平台 codex 不在本程序里"},
		{"deepseek", "", account.AuthAPIKey, "平台 DeepSeek 的接口格式须为 chat 或 claude 或 responses，不能是 \"\""},
		{"moonshot", llm.FormatClaude, account.AuthAPIKey, "moonshot-claude"},
		{"zai", llm.FormatResponses, account.AuthAPIKey, "zai-responses"},
		{"minimax", llm.FormatChat, account.AuthAPIKey, "minimax-chat"},
		{"aliyun", llm.FormatClaude, account.AuthAPIKey, "aliyun-claude"},
		{"mystery", "", account.AuthAPIKey, "平台 mystery 不在本程序里"},
	} {
		e, err := converterOf(account.Account{Platform: c.platform, Format: string(c.format), Auth: c.auth})
		got := ""
		if err != nil {
			got = err.Error()
		} else {
			got = e.Name
		}
		if !strings.HasPrefix(got, c.want) {
			t.Errorf("%s/%s/%s 选到 %q，要 %q", c.platform, c.format, c.auth, got, c.want)
		}
	}
}

// 管理接口的内容：每个转换器（上游的、客户端的）一项，有 Schema（object、字段带默认值）和第 1 层默认值。
func TestConverterDocs(t *testing.T) {
	docs, err := converterDocs(&config.Config{})
	if err != nil {
		t.Fatal(err)
	}

	for _, d := range docs {

		var s struct {
			Type       string                    `json:"type"`
			Properties map[string]map[string]any `json:"properties"`
		}
		key := "headers" // 上游转换器都有的选项；客户端转换器（Auth 是空的）都有 paths
		if d.Auth == "" {
			key = "paths"
		}
		if err := json.Unmarshal(d.Schema, &s); err != nil || s.Type != "object" || s.Properties[key] == nil {
			t.Errorf("%s 的 Schema 不对：%v %s", d.Name, err, d.Schema)
		}
		var dv map[string]any
		if err := json.Unmarshal(d.Defaults, &dv); err != nil {
			t.Errorf("%s 的默认值不是 JSON 对象：%v", d.Name, err)
		}
	}
	if len(docs) != len(registry)+len(clientRegistry) {
		t.Errorf("%d 项，登记表有 %d 个上游转换器、%d 个客户端转换器", len(docs), len(registry), len(clientRegistry))
	}
}

func TestClientVersion(t *testing.T) {
	for conf, want := range map[string]map[string]string{
		"": {"openai": "0.180.0", "deepseek": "", "nope": ""},
		"platforms:\n  openai: {client_version: 0.180.0}\n": {"openai": "0.180.0"},
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "rosetta.yaml"), []byte(conf), 0o600); err != nil {
			t.Fatal(err)
		}

		cfg, err := LoadConfig(dir)
		if err != nil {
			t.Fatal(err)
		}
		for name, v := range want {
			if got := clientVersion(cfg, name); got != v { // 平台 oauth 号的转换器前两层的 client_version
				t.Errorf("%s：%q，要 %q", name, got, v)
			}
		}
	}
	if ClientVersion("codex_cli") != "0.180.0" || ClientVersion("antigravity_cli") != "1.5.18" || ClientVersion("nope") != "" {
		t.Errorf("照的客户端版本：Codex %q，agy %q", ClientVersion("codex_cli"), ClientVersion("antigravity_cli"))
	}
}

// checkTitles 查 Schema s 里每个选项（连里层）都有中文名，中文名、说明不太长。
func checkTitles(t *testing.T, conv, path string, s map[string]any) {
	t.Helper()
	props, _ := s["properties"].(map[string]any)
	for k, v := range props {
		p := v.(map[string]any)
		at := conv + " " + path + k
		title, _ := p["title"].(string)
		desc, _ := p["description"].(string)
		switch {
		case title == "":
			t.Errorf("%s 没有中文名", at)
		case utf8.RuneCountInString(title) > 14:
			t.Errorf("%s 的中文名太长：%s", at, title)
		case utf8.RuneCountInString(desc) > 20:
			t.Errorf("%s 的说明超过 20 个字：%s", at, desc)
		}
		for _, sub := range []any{p, p["items"], p["additionalProperties"]} {
			if m, ok := sub.(map[string]any); ok && m["properties"] != nil {
				checkTitles(t, conv, path+k+".", m)
			}
		}
	}
}

// checkGroups 查顶层选项的分组：常用的是 models、model_map、exclude_models、errors、headers，别的是高级。
func checkGroups(t *testing.T, conv string, s map[string]any) {
	t.Helper()
	props := s["properties"].(map[string]any)
	for k, want := range map[string]string{"models": "model", "model_map": "model", "exclude_models": "model", "errors": "error", "headers": "header"} {
		if g := props[k].(map[string]any)["x-section"]; g != want {
			t.Errorf("%s %s 的分组是 %v，要 %s", conv, k, g, want)
		}
	}
}

// clientVersion 是平台 platform 的 oauth 号的转换器在前两层合出的 client_version；没有时是空串。
func clientVersion(cfg *config.Config, platform string) string {
	o, err := platformOptions(cfg, platform)
	if err != nil {
		return ""
	}
	if c, ok := o.(interface{ CommonOptions() *llm.Common }); ok {
		return c.CommonOptions().ClientVersion
	}
	return ""
}
func writeConf(t *testing.T, dir, conf string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "rosetta.yaml"), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
}
