// Package devkit（名字暂定）是插件开发者的工具：rosetta plugin new 生成插件骨架（New），
// 选项不遗漏的检查（optlint.go）。打包检查在组装根（app.PackPlugin），它和上传共用一套规矩。见 docs/plugin-dev.md。
package devkit

import (
	"bytes"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"text/template"
)

//go:embed all:template all:template_client
var tmplFS embed.FS

// nameRe 是插件名的写法（同上传的规矩）：小写字母开头，小写字母、数字、下划线，最多 32 个字符。
var nameRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

// vars 是模板里能用的值。
type vars struct {
	Name     string   // 插件类型，例 echo
	Pkg      string   // Go 包名，同 Name
	Title    string   // 显示名，例 Echo
	Module   string   // 开发用的模块路径，例 rosetta-plugin/echo
	Go       string   // go 版本，同 SDK 的 go.mod
	SDK      string   // 本机 SDK 目录（绝对路径）
	Requires []string // SDK 的依赖（“模块 版本”），写成 indirect
}

// New 在 dir 生成上游插件 name 的骨架。sdk 是本机的 SDK 目录（有 go.mod，module rosetta/sdk）。dir 已有文件时不写。
// 生成的文件：plugin.go、conv.go、official.yaml、plugin_test.go、testdata/、dev/、README.md、go.mod、go.sum（抄 SDK 的）。
func New(dir, name, sdk string) error { return generate(dir, name, sdk, "template") }

// NewClient 在 dir 生成客户端插件 name 的骨架（docs/plan-inbound.md）：plugin.go、official.yaml、plugin_test.go、README.md、
// go.mod、go.sum。其余同 New。
func NewClient(dir, name, sdk string) error { return generate(dir, name, sdk, "template_client") }

// generate 照模板目录 root 生成骨架；go.mod 两种插件共用（template/go.mod.tmpl）。
func generate(dir, name, sdk, root string) error {
	if !nameRe.MatchString(name) {
		return fmt.Errorf("插件名 %q 不合规矩：小写字母开头，只用小写字母、数字、下划线，最多 32 个字符", name)
	}
	if es, err := os.ReadDir(dir); err == nil && len(es) > 0 {
		return fmt.Errorf("%s 已经有文件了：换一个空目录", dir)
	}
	sdk, err := filepath.Abs(sdk)
	if err != nil {
		return err
	}
	gomod, err := os.ReadFile(filepath.Join(sdk, "go.mod"))
	if err != nil {
		return fmt.Errorf("读 SDK 的 go.mod：%w（用 --sdk 写 rosetta 源码里 sdk 目录的路径）", err)
	}
	mod, goVer, reqs := parseMod(gomod)
	if mod != "rosetta/sdk" {
		return fmt.Errorf("%s 不是 rosetta 的 SDK（go.mod 的 module 是 %q）", sdk, mod)
	}
	gosum, err := os.ReadFile(filepath.Join(sdk, "go.sum"))
	if err != nil {
		return fmt.Errorf("读 SDK 的 go.sum：%w", err)
	}
	v := vars{Name: name, Pkg: name, Title: strings.ToUpper(name[:1]) + name[1:], Module: "rosetta-plugin/" + name, Go: goVer, SDK: sdk, Requires: reqs}
	err = fs.WalkDir(tmplFS, root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		return render(dir, p, strings.TrimPrefix(p, root+"/"), v)
	})
	if err == nil && root != "template" {
		err = render(dir, "template/go.mod.tmpl", "go.mod.tmpl", v)
	}
	if err != nil {
		return err
	}
	return write(filepath.Join(dir, "go.sum"), gosum)
}

// render 把模板文件 p 写成 dir 下的 rel（.tmpl 结尾的按 v 填好、去掉后缀，别的原样抄）。
func render(dir, p, rel string, v vars) error {
	b, err := tmplFS.ReadFile(p)
	if err != nil {
		return err
	}
	if strings.HasSuffix(rel, ".tmpl") {
		rel = strings.TrimSuffix(rel, ".tmpl")
		t, err := template.New(rel).Delims("<%", "%>").Option("missingkey=error").Parse(string(b))
		if err != nil {
			return fmt.Errorf("模板 %s：%w", rel, err)
		}
		var buf bytes.Buffer
		if err := t.Execute(&buf, v); err != nil {
			return fmt.Errorf("模板 %s：%w", rel, err)
		}
		b = buf.Bytes()
	}
	return write(filepath.Join(dir, filepath.FromSlash(rel)), b)
}

func write(p string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	return os.WriteFile(p, b, 0o644)
}

// parseMod 读 go.mod 的 module、go 版本和 require 的“模块 版本”（只认这几行，够读 SDK 的 go.mod）。
func parseMod(b []byte) (mod, goVer string, reqs []string) {
	in := false
	for l := range strings.SplitSeq(string(b), "\n") {
		l = strings.TrimSpace(l)
		if i := strings.Index(l, "//"); i >= 0 {
			l = strings.TrimSpace(l[:i])
		}
		f := strings.Fields(l)
		switch {
		case len(f) == 2 && f[0] == "module":
			mod = f[1]
		case len(f) == 2 && f[0] == "go":
			goVer = f[1]
		case l == "require (":
			in = true
		case in && l == ")":
			in = false
		case in && len(f) == 2:
			reqs = append(reqs, f[0]+" "+f[1])
		case len(f) == 3 && f[0] == "require":
			reqs = append(reqs, f[1]+" "+f[2])
		}
	}
	return mod, goVer, reqs
}

// FindSDK 找本机的 SDK 目录：从 start 往上找 sdk/go.mod（module rosetta/sdk），例：在 rosetta 源码里跑时找到 <源码>/sdk。
// 找不到返回错误，要用 --sdk 写。
func FindSDK(start string) (string, error) {
	d, err := filepath.Abs(start)
	if err != nil {
		return "", err
	}
	for {
		for _, c := range []string{filepath.Join(d, "sdk"), d} {
			if b, err := os.ReadFile(filepath.Join(c, "go.mod")); err == nil {
				if m, _, _ := parseMod(b); m == "rosetta/sdk" {
					return c, nil
				}
			}
		}
		up := filepath.Dir(d)
		if up == d {
			return "", errors.New("找不到 rosetta 的 SDK：用 --sdk 写 rosetta 源码里 sdk 目录的路径（或设环境变量 ROSETTA_SDK）")
		}
		d = up
	}
}
