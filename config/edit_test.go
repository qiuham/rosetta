package config

import (
	"strings"
	"testing"
)

// editSample 是带注释、空行、流写法的配置（同 examples/all 的写法）。
const editSample = `# 文件开头的注释
listen: 127.0.0.1:3000

# 插件设置的说明
plugin_settings:
  # openai 的说明
  openai:
    models: ["gpt-*"]   # 行尾注释

  # google 的说明
  google:
    # base_url: https://cloudcode-pa.googleapis.com   # 注释掉的键
    system_prompt:
      remove:
        - {unit: sentence, prefix: "Dual-use"}
        - {prefix: "x-anthropic-billing-header:"}

limits:
  max_attempts: 4
`

// 改一个键：只有那一行变，注释、空行、别的插件的流写法一字不动。
func TestSetSettingsKeepsComments(t *testing.T) {
	out, err := SetSettings([]byte(editSample), "openai", []byte(`{"models":["gpt-*","o9-*"]}`))
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(editSample, `    models: ["gpt-*"]   # 行尾注释`, "    models: [\"gpt-*\", o9-*] # 行尾注释", 1)
	if string(out) != want {
		t.Fatalf("改后：\n%s\n差异：\n%s", out, TextDiff(want, string(out), 1))
	}
}

// google 加一个键：旧键原样（流写法的列表、注释掉的键都在），新键加在后面写成块写法。
func TestSetSettingsAddKey(t *testing.T) {
	in := `{"system_prompt":{"remove":[{"unit":"sentence","prefix":"Dual-use"},{"prefix":"x-anthropic-billing-header:"}]},"model_map":{"claude-*":"gemini-4-neon-high"}}`
	out, err := SetSettings([]byte(editSample), "google", []byte(in))
	if err != nil {
		t.Fatal(err)
	}
	d := TextDiff(editSample, string(out), 0)
	if d != "+    model_map:\n+      claude-*: gemini-4-neon-high\n" {
		t.Fatalf("差异不对：\n%s\n改后：\n%s", d, out)
	}
	for _, s := range []string{"# 注释掉的键", "# google 的说明", `- {unit: sentence, prefix: "Dual-use"}`, "# 文件开头的注释"} {
		if !strings.Contains(string(out), s) {
			t.Errorf("丢了 %q", s)
		}
	}
	if _, err := parseFile(t.TempDir(), out, Wiring{}); err != nil {
		t.Fatalf("改后的文件加载不了：%v", err)
	}
}

// 新加一个插件的设置、删掉一个插件的设置；删光了 plugin_settings 整段去掉；文件里原来没有 plugin_settings 也能加。
func TestSetSettingsAddRemove(t *testing.T) {
	out, err := SetSettings([]byte(editSample), "deepseek", []byte(`{"models":["deepseek-*"],"count_tokens":"upstream"}`))
	if err != nil {
		t.Fatal(err)
	}
	if d := TextDiff(editSample, string(out), 0); d != "+  deepseek:\n+    models:\n+      - deepseek-*\n+    count_tokens: upstream\n" {
		t.Fatalf("新加的差异不对：\n%s", d)
	}
	out, err = SetSettings([]byte(editSample), "openai", []byte(`null`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "openai:") || !strings.Contains(string(out), "# google 的说明") {
		t.Fatalf("删 openai：\n%s", out)
	}
	out, err = SetSettings(out, "google", []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "plugin_settings") || !strings.Contains(string(out), "max_attempts: 4") {
		t.Fatalf("删光以后：\n%s", out)
	}
	out, err = SetSettings([]byte("listen: :1\n"), "openai", []byte(`{"models":["gpt-*"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != "listen: :1\nplugin_settings:\n  openai:\n    models:\n      - gpt-*\n" {
		t.Fatalf("没有 plugin_settings 时：\n%s", out)
	}
}

// 设置不是映射时报错；SettingsJSON 读出值和这一段的 YAML（带注释，保存前后的对比用）。
func TestSetSettingsBad(t *testing.T) {
	if _, err := SetSettings([]byte(editSample), "openai", []byte(`[1,2]`)); err == nil {
		t.Fatal("设置写成列表应该报错")
	}
	v, raw, err := SettingsJSON([]byte(editSample), "google")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := v.(map[string]any)["system_prompt"]; !ok || !strings.Contains(raw, "# 注释掉的键") {
		t.Fatalf("SettingsJSON：%v\n%s", v, raw)
	}
}
