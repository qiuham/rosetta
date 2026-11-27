package app_test

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rosetta/app"
	"rosetta/testsupport/fakeag"
)

// Serve 起来以后，ctx 取消就优雅退出，返回 nil。
func TestServeShutsDown(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "rosetta.yaml"), []byte("listen: 127.0.0.1:0\ndatabase: data/rosetta.db\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if err := app.Serve(ctx, dir, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
}

func TestServeErrors(t *testing.T) {
	for conf, want := range map[string]string{
		"listen: 127.0.0.1:0\n": "没写 database",
		"listen: 127.0.0.1:0\ndatabase: data/rosetta.db\nplugin_settings:\n  nope: {models: [m]}\n":     "插件 nope 不在本程序里",
		"listen: 127.0.0.1:0\ndatabase: data/rosetta.db\nupstreams:\n  - {name: x, executor: openai}\n": "先跑 rosetta migrate",
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "rosetta.yaml"), []byte(conf), 0o600); err != nil {
			t.Fatal(err)
		}
		err := app.Serve(context.Background(), dir, slog.New(slog.DiscardHandler))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%q：错误应该含 %q，得到 %v", conf, want, err)
		}
	}
}

// examples 里的配置都能过（rosetta.yaml 能解析，每个上游的 options 能按它的转换器加载、校验）。
// 都拷到临时目录再加载（加载时在配置目录的插件目录里写插件编号，不往仓库里写）。antigravity 的例子要官方原文的资源
// （私有，不进仓库）：放一份合成的。例子的 plugin_settings 键写插件类型（openai、google……），加载时对上插件编号。
func TestExampleConfigCompiles(t *testing.T) {
	b, err := os.ReadFile("../examples/codex/rosetta.yaml")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "rosetta.yaml"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := app.LoadConfig(dir); err != nil {
		t.Fatalf("codex：%v", err)
	}
	b, err = os.ReadFile("../examples/antigravity/rosetta.yaml")
	if err != nil {
		t.Fatal(err)
	}
	dir = t.TempDir()
	res := filepath.Join(dir, "resources", "agy", "1.5.18")
	if err := os.MkdirAll(res, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "rosetta.yaml"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(res, "prompt.json"), []byte(fakeag.Prompt), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := app.LoadConfig(dir); err != nil {
		t.Fatalf("antigravity：%v", err)
	}
	// all：Claude 订阅号、Codex、Antigravity、DeepSeek 4 个插件，要两份资源（合成的）
	b, err = os.ReadFile("../examples/all/rosetta.yaml")
	if err != nil {
		t.Fatal(err)
	}
	dir = t.TempDir()
	for name, body := range map[string]string{"rosetta.yaml": string(b), "resources/agy/1.5.18/prompt.json": fakeag.Prompt,
		"resources/claude-code/2.1.331/subscriber-extras.json": syntheticExtras} {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfg, err := app.LoadConfig(dir)
	if err != nil {
		t.Fatalf("all：%v", err)
	}
	if _, ok := cfg.Settings[cfg.IDOfType("google")]; !ok {
		t.Fatalf("all 要写 antigravity 的插件设置：%v", cfg.Settings)
	}
}

// 配置目录里还有以前的 rules/ 时报错（规则引擎已退役，不悄悄不生效）；options 写错的键也报错。
func TestLoadConfigRejects(t *testing.T) {
	const base = "listen: 127.0.0.1:0\ndatabase: data/rosetta.db\nplugin_settings:\n  openai: {models: [\"gpt-*\"]"
	for _, c := range []struct {
		name, conf, rule, want string
	}{
		{"rules 目录", base + "}\n", "rules: []\n", "rules/10-inbound.yaml"},
		{"选项的键写错", base + ", model_mapp: {a: b}}\n", "", "model_mapp"},
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "rosetta.yaml"), []byte(c.conf), 0o600); err != nil {
			t.Fatal(err)
		}
		if c.rule != "" {
			if err := os.MkdirAll(filepath.Join(dir, "rules"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "rules", "10-inbound.yaml"), []byte(c.rule), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := app.LoadConfig(dir); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s：错误应该含 %q，得到 %v", c.name, c.want, err)
		}
	}
}
