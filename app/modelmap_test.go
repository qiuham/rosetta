package app

import (
	"os"
	"path/filepath"
	"testing"

	"rosetta/account"
	"rosetta/sdk/llm"
	"rosetta/testsupport/fakeag"

	"rosetta/testsupport/pluginids"
)

// Antigravity 的模型名映射（用户 11-26 定，照 CPA）：第 1 层默认值（official.yaml）不放映射，不写就原名发；
// 插件设置（第 2 层）写几条用几条，最长的 * 前缀先用；不在映射里的名字原样发；model_map: {}、null 都等于不写。
func TestAntigravityModelMapLayers(t *testing.T) {
	for _, c := range []struct {
		name, options string
		want          map[string]string // 客户端发的 → 发给上游的
	}{
		{"多条", `{model_map: {"claude-*": gemini-4-neon-high, "claude-haiku-*": gemini-3.5-flash-lite}}`,
			map[string]string{"claude-opus-4-6": "gemini-4-neon-high", "claude-haiku-4-5": "gemini-3.5-flash-lite",
				"gpt-6": "gpt-6", "gemini-3.5-flash-lite": "gemini-3.5-flash-lite"}},
		{"不写原名发", `{}`, map[string]string{"claude-haiku-4-5": "claude-haiku-4-5", "gpt-6": "gpt-6",
			"gemini-4-neon-high": "gemini-4-neon-high"}},
		{"空表", `{model_map: {}}`, map[string]string{"claude-haiku-4-5": "claude-haiku-4-5"}},
		{"null", `{model_map: null}`, map[string]string{"claude-haiku-4-5": "claude-haiku-4-5"}},
	} {
		dir := t.TempDir()
		conf := "plugin_settings:\n  google: " + c.options + "\n"
		if err := os.WriteFile(filepath.Join(dir, "rosetta.yaml"), []byte(conf), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(dir, "resources", "agy", "1.5.18"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "resources", "agy", "1.5.18", "prompt.json"), []byte(fakeag.Prompt), 0o600); err != nil {
			t.Fatal(err)
		}
		pluginids.Seed(t, dir)
		cfg, err := LoadConfig(dir)
		if err != nil {
			t.Fatalf("%s：%v", c.name, err)
		}
		o, err := options(cfg, convByName["antigravity"], account.Account{Plugin: pluginids.Google}, resourcesOf(cfg))
		if err != nil {
			t.Fatalf("%s：%v", c.name, err)
		}
		common := o.(interface{ CommonOptions() *llm.Common }).CommonOptions()
		for in, want := range c.want {
			if got := common.MapModel(in); got != want {
				t.Errorf("%s：%s → %s，要 %s", c.name, in, got, want)
			}
		}
	}
}
