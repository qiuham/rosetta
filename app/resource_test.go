package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"rosetta/config"
)

// 选项里的资源（anthropic-sub 的 subscriber_extras）缺文件时：写了这个插件的插件设置就加载配置报错，报出资源名；
// 没写插件设置时配置照样能加载（没用这个插件的人不用放它的资源）。资源名不许出配置目录。
func TestResourceMissing(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "rosetta.yaml"), []byte("listen: 127.0.0.1:0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := config.NewLoader(dir, Wiring, checkOptions, nil); err != nil {
		t.Fatalf("没写插件设置时缺资源不报错：%v", err)
	}
	conf := "listen: 127.0.0.1:0\ndatabase: data/rosetta.db\nplugin_settings:\n  anthropic: {models: [\"claude-*\"]}\n"
	if err := os.WriteFile(filepath.Join(dir, "rosetta.yaml"), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := config.NewLoader(dir, Wiring, checkOptions, nil); err == nil ||
		!strings.Contains(err.Error(), "缺资源 claude-code/2.1.331/subscriber-extras.json") {
		t.Fatalf("要报缺哪个资源：%v", err)
	}
	if _, err := config.ReadResource(dir, "../rosetta.yaml"); err == nil {
		t.Fatal("资源名不许出配置目录")
	}
}
