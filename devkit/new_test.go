package devkit

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestNewCompiles：rosetta plugin new 生成的骨架能编译、自带的测试（对照样本、调试宿主一圈）都过。
// 在生成的目录里真跑 go vet、go test（断网：依赖从本机的模块缓存读），要十几秒；-short 时跳过。
func TestNewCompiles(t *testing.T) {
	if testing.Short() {
		t.Skip("-short：不跑 go test 子进程")
	}
	dir := filepath.Join(t.TempDir(), "echo")
	if err := New(dir, "echo", "../sdk"); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"go.mod", "go.sum", "plugin.go", "conv.go", "official.yaml", "default_system.txt", "plugin_test.go", "dev/main.go", "dev/cred.json",
		"testdata/official/chat.headers", "README.md"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Errorf("没生成 %s", f)
		}
	}
	gomod, _ := os.ReadFile(filepath.Join(dir, "go.mod"))
	if !strings.Contains(string(gomod), "replace rosetta/sdk => /") {
		t.Fatalf("go.mod 没 replace 到 SDK 的绝对路径：\n%s", gomod)
	}
	for _, args := range [][]string{{"vet", "./..."}, {"test", "-count=1", "./..."}} {
		cmd := exec.Command("go", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GOPROXY=off", "GOFLAGS=-mod=mod", "GOWORK=off")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go %s：%v\n%s", strings.Join(args, " "), err, out)
		}
	}
}

// TestNewClientCompiles：rosetta plugin new --kind client 生成的客户端插件骨架能编译、自带的测试过。-short 时跳过。
func TestNewClientCompiles(t *testing.T) {
	if testing.Short() {
		t.Skip("-short：不跑 go test 子进程")
	}
	dir := filepath.Join(t.TempDir(), "pi")
	if err := NewClient(dir, "pi", "../sdk"); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"go.mod", "go.sum", "plugin.go", "official.yaml", "plugin_test.go", "README.md"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Errorf("没生成 %s", f)
		}
	}
	for _, args := range [][]string{{"vet", "./..."}, {"test", "-count=1", "./..."}} {
		cmd := exec.Command("go", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GOPROXY=off", "GOFLAGS=-mod=mod", "GOWORK=off")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go %s：%v\n%s", strings.Join(args, " "), err, out)
		}
	}
}

// TestNewRejects：插件名不合规矩、目录不空、SDK 目录不对都不生成。
func TestNewRejects(t *testing.T) {
	for _, c := range []struct{ name, dir, sdk, want string }{
		{"Echo", t.TempDir() + "/a", "../sdk", "不合规矩"},
		{"echo", ".", "../sdk", "已经有文件了"},
		{"echo", t.TempDir() + "/b", "..", "不是 rosetta 的 SDK"},
	} {
		if err := New(c.dir, c.name, c.sdk); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s %s：%v，要“%s”", c.name, c.sdk, err, c.want)
		}
	}
	if d, err := FindSDK("."); err != nil || filepath.Base(d) != "sdk" {
		t.Fatalf("FindSDK：%s %v", d, err)
	}
}
