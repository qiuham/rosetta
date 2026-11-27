package main

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// capture 跑 fn，返回它写到标准输出的内容。
func capture(t *testing.T, fn func() error) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	done := make(chan string)
	go func() {
		b, _ := io.ReadAll(r)
		done <- string(b)
	}()
	ferr := fn()
	os.Stdout = old
	_ = w.Close()
	out := <-done
	if ferr != nil {
		t.Fatalf("%v\n%s", ferr, out)
	}
	return out
}

// check 查配置：规则目录、坏的选项报错；参数不对回用法错误。
func TestCheck(t *testing.T) {
	if err := check(nil); !errors.Is(err, errUsage) {
		t.Fatalf("没给目录应回用法错误：%v", err)
	}
	dir := t.TempDir()
	conf := "plugin_settings:\n  openai: {models: [\"gpt-*\"], nope: 1}\n"
	if err := os.WriteFile(filepath.Join(dir, "rosetta.yaml"), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := check([]string{dir}); err == nil || !strings.Contains(err.Error(), "nope") {
		t.Fatalf("选项写错应报错：%v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "rosetta.yaml"), []byte(strings.Replace(conf, ", nope: 1", "", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.MkdirAll(filepath.Join(dir, "rules"), 0o700)
	_ = os.WriteFile(filepath.Join(dir, "rules", "r.yaml"), []byte("rules: []\n"), 0o600)
	if err := check([]string{dir}); err == nil || !strings.Contains(err.Error(), "规则引擎已退役") {
		t.Fatalf("还有规则目录应报错：%v", err)
	}
}
