package app

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"rosetta/devkit"
)

// newPlugin 用 rosetta plugin new 的骨架在临时目录生成插件 name。
func newPlugin(t *testing.T, name string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), name)
	if err := devkit.New(dir, name, "../sdk"); err != nil {
		t.Fatal(err)
	}
	return dir
}

// TestPackPlugin：骨架打包：去掉 go.mod、go.sum、dev/；包里的文件照上传的规矩查得过（同一套 unpack、checkLayout、stage）；
// 同样的内容打出同样的字节。
func TestPackPlugin(t *testing.T) {
	dir := newPlugin(t, "echo")
	p, err := PackPlugin(dir)
	if err != nil {
		t.Fatal(err)
	}
	if p.Version.Plugin != "echo" || strings.Join(p.Version.Converters, ",") != "echo-chat" || p.Replace ||
		p.Version.PluginVersion != "1.0.0" || p.Version.Client != "" {
		t.Fatalf("%+v", p.Version)
	}
	if strings.Join(p.Skipped, ",") != "dev,go.mod,go.sum" {
		t.Fatalf("没打进去的：%v", p.Skipped)
	}
	zr, err := zip.NewReader(bytes.NewReader(p.Zip), int64(len(p.Zip)))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range zr.File {
		names = append(names, f.Name)
	}
	want := "README.md,conv.go,default_system.txt,official.yaml,plugin.go,plugin_test.go,testdata/client/messages.json,testdata/official/allow.yaml," +
		"testdata/official/chat.body.json,testdata/official/chat.headers"
	if strings.Join(names, ",") != want {
		t.Fatalf("包里的文件：%s", strings.Join(names, ","))
	}
	files, err := unpack(p.Zip) // 上传时的第一步：解得开、路径合规矩
	if err != nil || versionID(files) != p.Version.ID {
		t.Fatalf("上传解包：%v；版本 %s / %s", err, versionID(files), p.Version.ID)
	}
	again, err := PackPlugin(dir)
	if err != nil || !bytes.Equal(again.Zip, p.Zip) {
		t.Fatalf("同样的内容打出的包不一样：%v", err)
	}
}

// TestPackRejects：打包照上传的规矩拒：子目录里有 Go 文件、导入了有 IO 的标准库、没有插件元数据、转换器和预置插件重名；
// 同类型的插件程序里已经有时报“会替换”。
func TestPackRejects(t *testing.T) {
	edit := func(t *testing.T, dir, file, old, repl string) {
		t.Helper()
		p := filepath.Join(dir, file)
		b, err := os.ReadFile(p)
		if err != nil || !bytes.Contains(b, []byte(old)) {
			t.Fatalf("%s 里没有 %q", file, old)
		}
		if err := os.WriteFile(p, bytes.Replace(b, []byte(old), []byte(repl), 1), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		name string
		mod  func(t *testing.T, dir string)
		want string
	}{
		{"子目录", func(t *testing.T, dir string) { writeFile(t, filepath.Join(dir, "sub", "x.go"), "package sub\n") }, "在子目录里"},
		{"导入 os", func(t *testing.T, dir string) { edit(t, dir, "conv.go", `"fmt"`, `"fmt"`+"\n\t_ \"os\"") }, "conv.go 导入了 os"},
		{"没有元数据", func(t *testing.T, dir string) {
			edit(t, dir, "plugin.go", "var Plugin = reg.Plugin{", "var Plugin = struct{ Name, Title string; Platforms []reg.Platform }{")
		}, "缺插件元数据"},
		{"没写插件版本", func(t *testing.T, dir string) { edit(t, dir, "plugin.go", `Version: "1.0.0",`, "") }, "reg.Plugin 的 Version"},
		{"转换器重名", func(t *testing.T, dir string) {
			edit(t, dir, "plugin.go", `Name: "echo-chat"`, `Name: "deepseek-chat"`)
		}, "和插件 deepseek 的重名"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := newPlugin(t, "echo")
			c.mod(t, dir)
			if _, err := PackPlugin(dir); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("%v，要“%s”", err, c.want)
			}
		})
	}
	p, err := PackPlugin(newPlugin(t, "deepseek"))
	if err != nil || !p.Replace {
		t.Fatalf("同类型的预置插件：%v %+v", err, p)
	}
}
