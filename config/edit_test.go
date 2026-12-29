package config

import (
	"strings"
	"testing"
)

// editSample 是带注释、空行、流写法的配置（同 examples/all 的写法）。
const editSample = `# 文件开头的注释
listen: 127.0.0.1:3000

# 平台默认设置的说明
platforms:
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

// 改一个键：只有那一行变，注释、空行、别的平台的流写法一字不动。
func TestSetSettingsKeepsComments(t *testing.T) {
	out, err := SetSettings([]byte(editSample), "platforms", "openai", []byte(`{"models":["gpt-*","o9-*"]}`))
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
	out, err := SetSettings([]byte(editSample), "platforms", "google", []byte(in))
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

// 新加一个平台的设置、删掉一个平台的设置；删光了 platforms 整段去掉；文件里原来没有 platforms 也能加。
func TestSetSettingsAddRemove(t *testing.T) {
	out, err := SetSettings([]byte(editSample), "platforms", "deepseek", []byte(`{"models":["deepseek-*"],"count_tokens":"upstream"}`))
	if err != nil {
		t.Fatal(err)
	}
	if d := TextDiff(editSample, string(out), 0); d != "+  deepseek:\n+    models:\n+      - deepseek-*\n+    count_tokens: upstream\n" {
		t.Fatalf("新加的差异不对：\n%s", d)
	}
	out, err = SetSettings([]byte(editSample), "platforms", "openai", []byte(`null`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "openai:") || !strings.Contains(string(out), "# google 的说明") {
		t.Fatalf("删 openai：\n%s", out)
	}
	out, err = SetSettings(out, "platforms", "google", []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "plugin_settings") || !strings.Contains(string(out), "max_attempts: 4") {
		t.Fatalf("删光以后：\n%s", out)
	}
	out, err = SetSettings([]byte("listen: :1\n"), "platforms", "openai", []byte(`{"models":["gpt-*"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != "listen: :1\nplatforms:\n  openai:\n    models:\n      - gpt-*\n" {
		t.Fatalf("没有 platforms 时：\n%s", out)
	}
}

// 设置不是映射时报错；SettingsJSON 读出值和这一段的 YAML（带注释，保存前后的对比用）。
func TestSetSettingsBad(t *testing.T) {
	if _, err := SetSettings([]byte(editSample), "platforms", "openai", []byte(`[1,2]`)); err == nil {
		t.Fatal("设置写成列表应该报错")
	}
	v, raw, err := SettingsJSON([]byte(editSample), "platforms", "google")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := v.(map[string]any)["system_prompt"]; !ok || !strings.Contains(raw, "# 注释掉的键") {
		t.Fatalf("SettingsJSON：%v\n%s", v, raw)
	}
}

// 客户端接入设置走同一套：只动 clients.<客户端> 这一段，带注释的原样留着；TopJSON 读、SetTop 改顶层键。
func TestSetClientsAndTop(t *testing.T) {
	in := `listen: :1
platforms:
  openai:
    models: ["gpt-*"]   # 行尾注释

# 接入设置的说明
clients:
  claude_code:
    paths: [/v1/messages]   # 入口
`
	out, err := SetSettings([]byte(in), "clients", "claude_code", []byte(`{"paths":["/v1/messages"],"key_from":["x-api-key","Authorization"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if d := TextDiff(in, string(out), 0); d != "+    key_from:\n+      - x-api-key\n+      - Authorization\n" {
		t.Fatalf("差异不对：\n%s\n改后：\n%s", d, out)
	}
	v, raw, err := SettingsJSON(out, "clients", "claude_code")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := v.(map[string]any)["key_from"]; !ok || !strings.Contains(raw, "# 入口") {
		t.Fatalf("SettingsJSON：%v\n%s", v, raw)
	}
	if v, _, err := SettingsJSON(out, "clients", "codex_cli"); v != nil || err != nil {
		t.Fatalf("没写的客户端是 nil：%v %v", v, err)
	}
	// 删光了 clients 整段去掉，别处一字不动。
	if out, err = SetSettings(out, "clients", "claude_code", []byte(`null`)); err != nil || string(out) != strings.Replace(in,
		"# 接入设置的说明\nclients:\n  claude_code:\n    paths: [/v1/messages]   # 入口\n", "", 1) {
		t.Fatalf("删 claude_code：\n%s %v", out, err)
	}
	if _, err := parseFile(t.TempDir(), out, testWiring()); err != nil {
		t.Fatalf("改后的文件加载不了：%v", err)
	}

	// 顶层键：加 strategy 只在文件末尾加行，别处一字不动；写 null 删掉回到原文；没写时 TopJSON 是 nil。
	top, err := SetTop([]byte(in), "strategy", []byte(`"fill_first"`))
	if err != nil {
		t.Fatal(err)
	}
	if string(top) != in+"strategy: fill_first\n" {
		t.Fatalf("加顶层键：\n%s", top)
	}
	if v, err := TopJSON(top, "strategy"); err != nil || v != "fill_first" {
		t.Fatalf("TopJSON：%v %v", v, err)
	}
	back, err := SetTop(top, "strategy", []byte("null"))
	if err != nil || string(back) != in {
		t.Fatalf("删顶层键要回到原文：%v\n%s", err, back)
	}
	if v, err := TopJSON(back, "strategy"); v != nil || err != nil {
		t.Fatalf("没写时是 nil：%v %v", v, err)
	}
}
