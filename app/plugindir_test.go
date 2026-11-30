package app

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"rosetta/admin"
	"rosetta/config"
	"rosetta/convgen"
)

// fakeSource 建一个假的源码目录：conv/alpha 一个包里有两个插件 alpha、beta（同 conv/anthropic 里有 claude 和 compatible），
// conv/gamma 一个插件，conv/entry 没有登记（同入口转换器 sdk/format/claude）。只给 convgen 读语法树，不编译。
func fakeSource(t *testing.T) string {
	t.Helper()
	src := t.TempDir()
	files := map[string]string{
		"go.mod": "module rosetta\n\ngo 1.26\n\nrequire (\n\tgo.yaml.in/yaml/v3 v3.0.6\n\tgolang.org/x/net v0.60.0\n)\n",
		"conv/alpha/alpha.go": `package alpha

import "rosetta/sdk/llm/reg"

var (
	AlphaPlugin = reg.Plugin{Name: "alpha", Title: "阿尔法", Platforms: []reg.Platform{{Name: "p", Title: "P", Color: "#000000"}}}
	BetaPlugin  = reg.Plugin{Name: "beta", Title: "贝塔", Platforms: []reg.Platform{{Name: "p", Title: "P", Color: "#000000"}}}
	Alpha = reg.Upstream[O]{Name: "alpha", Converter: C{}, Defaults: D, Plugin: "alpha", Executor: "openai", Auth: reg.OAuth, BaseURL: "https://alpha.invalid"}
	Beta  = reg.Upstream[O]{Name: "beta-claude", Converter: C{}, Defaults: D, Plugin: "beta", Executor: "deepseek", Auth: reg.APIKey}
)
`,
		"conv/alpha/official.yaml": "# 照官方 alpha 1.0\nclient_version: 1.0.0\n",
		"conv/gamma/gamma.go": `package gamma

import "rosetta/sdk/llm/reg"

var GammaPlugin = reg.Plugin{Name: "gamma", Title: "伽马", Platforms: []reg.Platform{{Name: "p", Title: "P", Color: "#000000"}}}

var Gamma = reg.Upstream[O]{Name: "gamma", Converter: C{}, Defaults: D, Plugin: "gamma", Executor: "google", Auth: reg.OAuth, BaseURL: "https://gamma.invalid"}
`,
		"conv/entry/entry.go": "package entry\n",
		"app/app.go":          "package app\n",
	}
	for p, s := range files {
		writeFile(t, filepath.Join(src, p), s)
	}
	return src
}

func writeFile(t *testing.T, p, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

// kimiFiles 是一个合规矩的上传插件：一个包，元数据齐全，只导入白名单里的包。
func kimiFiles(pkg, plugin, conv string) map[string]string {
	return map[string]string{
		"conv.go": `package ` + pkg + `

import (
	"slices"
	"strings"

	"rosetta/sdk/llm/reg"
	"rosetta/sdk/opt"
)

const Name = "` + plugin + `"

var KimiPlugin = reg.Plugin{Name: Name, Title: "Kimi", Version: "2.3.0", Client: "Kimi CLI", Platforms: []reg.Platform{{Name: "p", Title: "P", Color: "#000000"}}}

var Kimi = reg.Upstream[Options]{Name: "` + conv + `", Converter: Converter{}, Defaults: Defaults, Plugin: Name, Executor: "deepseek",
	Auth: reg.APIKey, BaseURL: "https://api.moonshot.invalid"}

var _ = strings.TrimSpace
var _ = opt.Load
`,
		"official.yaml":       "# 照 Kimi 官方\nclient_version: 2.0.0\n",
		"conv_test.go":        "package " + pkg + "\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestX(t *testing.T) { _ = os.Getenv }\n",
		"testdata/case1.json": "{}",
	}
}

// tgz 把文件打成 tar.gz，放在顶层目录 top 下（top 为空时不套目录）。
func tgz(t *testing.T, top string, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, body := range files {
		if top != "" {
			name = top + "/" + name
		}
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write([]byte(body))
	}
	_ = tw.Close()
	_ = gz.Close()
	return buf.Bytes()
}

func zipOf(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(body))
	}
	_ = zw.Close()
	return buf.Bytes()
}

func newPluginDir(t *testing.T, src string, enabled bool) *pluginDir {
	t.Helper()
	cfg := &config.Config{Dir: t.TempDir(), Compile: config.Compile{Enabled: enabled, Source: src, Plugins: filepath.Join(t.TempDir(), "plugins"),
		Work: t.TempDir()}}
	return &pluginDir{cfg: func() *config.Config { return cfg }, now: func() time.Time { return time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC) }}
}

// idOf 是插件类型 typ 在插件目录里的编号（读一次插件目录：源码目录里的预置插件这时配上编号）。
func idOf(t *testing.T, d *pluginDir, typ string) string {
	t.Helper()
	stateMu.Lock()
	st, _, err := d.load()
	stateMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	id, _ := st.byType(typ)
	if !pluginID.MatchString(id) {
		t.Fatalf("插件 %s 的编号：%q", typ, id)
	}
	return id
}

// typeCfg 是插件编号就是插件类型的配置（单元测试不读插件目录）。
func typeCfg() *config.Config {
	c := &config.Config{PluginTypes: map[string]string{}}
	for t := range plugins {
		c.PluginTypes[t] = t
	}
	return c
}

// fields 把几个值用空格连起来（fmt.Sprint 在两个字符串之间不加空格）。
func fields(a ...any) string { return strings.TrimSpace(fmt.Sprintln(a...)) }

func status(err error) int {
	var pe *admin.PluginError
	if errors.As(err, &pe) {
		return pe.Status
	}
	return 0
}

// 上传：好包收下（zip 和 tar.gz，套不套目录都行）；同名的（预置的也算）先回“已有”，说替换才换；后台编译没开时拒收。
// 每次都记进操作日志。
func TestPluginUpload(t *testing.T) {
	src := fakeSource(t)
	d := newPluginDir(t, src, true)
	ctx := context.Background()
	v, err := d.Upload(ctx, "boss", false, tgz(t, "kimi", kimiFiles("kimi", "kimi", "kimi-chat")))
	if err != nil {
		t.Fatal(err)
	}
	kimi := idOf(t, d, "kimi")
	if got := fields(v.Plugin, v.Package, len(v.ID), v.Files, v.By); got != kimi+" kimi 16 4 boss" {
		t.Fatalf("这一版：%+v", v)
	}
	if _, err := os.Stat(filepath.Join(d.root(), "versions", "kimi", v.ID, "testdata", "case1.json")); err != nil {
		t.Fatalf("版本目录里没有文件：%v", err)
	}
	st, _ := readState(d.root())
	if s := st.Plugins[kimi]; fmt.Sprint(s) != fmt.Sprint(&pluginState{Type: "kimi", Name: "Kimi", Version: v.ID, PluginVersion: "2.3.0"}) {
		t.Fatalf("state：%+v", st.Plugins[kimi])
	}

	if _, err := d.Upload(ctx, "boss", false, []byte("hello")); err == nil {
		t.Fatal("不是压缩包也收了")
	}
	log, _ := d.Log(100)
	if got := fields(len(log), log[0].OK, log[1].OK, log[1].Plugin); got != "2 false true "+kimi || !strings.Contains(log[0].Result, "只收") {
		t.Fatalf("操作日志 %d 条：%+v", len(log), log)
	}
	off := newPluginDir(t, src, false)
	if _, err := off.Upload(ctx, "boss", false, tgz(t, "", kimiFiles("kimi", "kimi", "kimi-chat"))); status(err) != http.StatusConflict {
		t.Fatalf("后台编译没开时要 409：%v", err)
	}
}

// 替换：zip、没有外层目录也是好包。预置的 gamma 已有：没说替换回“已有”（带显示名），说替换才换；再换一版，旧版的文件删掉。
func TestPluginReplace(t *testing.T) {
	d := newPluginDir(t, fakeSource(t), true)
	ctx := context.Background()
	var ee *admin.ExistsError
	if _, err := d.Upload(ctx, "boss", false, zipOf(t, kimiFiles("gamma", "gamma", "gamma"))); !errors.As(err, &ee) || ee.Name != idOf(t, d, "gamma") || ee.Title != "伽马" {
		t.Fatalf("同名没说替换要回已有：%v", err)
	}
	g1, err := d.Upload(ctx, "boss", true, zipOf(t, kimiFiles("gamma", "gamma", "gamma")))
	if err != nil {
		t.Fatalf("替换 gamma：%v", err)
	}
	// 再换一版：旧版的文件删掉（没有换回）
	g2, err := d.Upload(ctx, "boss", true, tgz(t, "", kimiFiles("gamma", "gamma", "gamma2")))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(d.root(), "versions", "gamma", g1.ID)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("旧版 %s 还在：%v", g1.ID, err)
	}
	if _, err := os.Stat(filepath.Join(d.root(), "versions", "gamma", g2.ID)); err != nil {
		t.Fatalf("新版不在：%v", err)
	}
	if g2.Plugin != idOf(t, d, "gamma") || g1.Plugin != g2.Plugin {
		t.Fatalf("升级同一个插件，编号不变：%s %s", g1.Plugin, g2.Plugin)
	}
}

// badFiles 是合规矩的插件 kimi2 改几个文件。
func badFiles(f map[string]string) map[string]string {
	out := kimiFiles("kimi2", "kimi2", "kimi2-chat")
	for k, v := range f {
		out[k] = v
	}
	return out
}

// 上传的反例：带 go.mod、导入不在白名单、缺元数据、插件名已有、转换器重名、子目录里的包、同一版再传、不是压缩包、路径带 ..。
func TestPluginUploadRejects(t *testing.T) {
	d := newPluginDir(t, fakeSource(t), true)
	ctx := context.Background()
	if _, err := d.Upload(ctx, "boss", false, tgz(t, "kimi", kimiFiles("kimi", "kimi", "kimi-chat"))); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name    string
		data    []byte
		replace bool
		status  int
		msg     string
	}{
		{"带 go.mod", tgz(t, "", badFiles(map[string]string{"go.mod": "module x\n"})), false, 400, "不许带 go.mod"},
		{"导入 os", tgz(t, "", badFiles(map[string]string{"extra.go": "package kimi2\n\nimport \"os\"\n\nvar _ = os.Getenv\n"})), false, 400, "extra.go 导入了 os"},
		{"导入别的插件", tgz(t, "", badFiles(map[string]string{"extra.go": "package kimi2\n\nimport \"rosetta/conv/codex\"\n\nvar _ = codex.Name\n"})), false, 400, "rosetta/conv/codex"},
		{"导入没依赖的模块", tgz(t, "", badFiles(map[string]string{"extra.go": "package kimi2\n\nimport \"github.com/evil/x\"\n"})), false, 400, "github.com/evil/x"},
		{"缺元数据", tgz(t, "", badFiles(map[string]string{"conv.go": strings.Replace(kimiFiles("kimi2", "kimi2", "x")["conv.go"],
			`var KimiPlugin = reg.Plugin{Name: Name, Title: "Kimi", Version: "2.3.0", Client: "Kimi CLI", Platforms: []reg.Platform{{Name: "p", Title: "P", Color: "#000000"}}}`, "", 1)})), false, 400, "缺插件元数据"},
		{"缺显示名", tgz(t, "", badFiles(map[string]string{"conv.go": strings.Replace(kimiFiles("kimi2", "kimi2", "x")["conv.go"],
			`Title: "Kimi", `, "", 1)})), false, 400, "缺"},
		{"缺默认地址", tgz(t, "", badFiles(map[string]string{"conv.go": strings.Replace(kimiFiles("kimi2", "kimi2", "x")["conv.go"],
			`BaseURL: "https://api.moonshot.invalid"`, "", 1)})), false, 400, "默认地址 BaseURL"},
		{"插件已有", tgz(t, "", kimiFiles("gamma", "gamma", "gamma2")), false, 409, "插件 伽马 已存在"},
		{"转换器重名", tgz(t, "", kimiFiles("kimi3", "kimi3", "alpha")), false, 409, "转换器名 alpha 和插件 alpha 的重名"},
		{"子目录", tgz(t, "", badFiles(map[string]string{"sub/x.go": "package sub\n"})), false, 400, "子目录"},
		{"同一版再传", tgz(t, "kimi", kimiFiles("kimi", "kimi", "kimi-chat")), true, 409, "现在用的就是这一版"},
		{"不是压缩包", []byte("hello"), false, 400, "只收 zip 或 tar.gz"},
		{"路径带 ..", tgz(t, "", map[string]string{"../x.go": "package x\n"}), false, 400, "不合规矩"},
	}
	for _, c := range cases {
		_, err := d.Upload(ctx, "boss", c.replace, c.data)
		var ee *admin.ExistsError
		if errors.As(err, &ee) {
			err = &admin.PluginError{Status: http.StatusConflict, Msg: ee.Error()}
		}
		if status(err) != c.status || err == nil || !strings.Contains(err.Error(), c.msg) {
			t.Errorf("%s：要 %d、含 %q，得 %d %v", c.name, c.status, c.msg, status(err), err)
		}
	}
	if log, _ := d.Log(100); len(log) != len(cases)+1 || log[0].OK {
		t.Fatalf("拒收没记进操作日志：%d 条", len(log))
	}
}

// genRegistry 做一次快照（叠上插件目录），返回生成的登记表和每个插件的版本。
func genRegistry(t *testing.T, src string, d *pluginDir) (string, map[string]string) {
	t.Helper()
	snap := filepath.Join(t.TempDir(), "snap")
	var vers map[string]string
	s, err := snapshot(src, snap, func(dir string) error {
		keep, v, err := overlay(d.root(), dir)
		if err != nil {
			return err
		}
		vers = v
		return convgen.WriteKeep(dir, keep)
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = removeTree(snap) })
	b, err := os.ReadFile(filepath.Join(s.Snapshot, "app", "registry_gen.go"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b), vers
}

// hasAll 查登记表里有 want 里的每一个、没有 not 里的任何一个。
func hasAll(t *testing.T, reg string, want, not []string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(reg, w) {
			t.Errorf("登记表里没有 %q：\n%s", w, reg)
		}
	}
	for _, w := range not {
		if strings.Contains(reg, w) {
			t.Errorf("登记表里不该有 %q：\n%s", w, reg)
		}
	}
}

// 一视同仁：预置的、上传的插件都能卸载、替换；预置的卸载了能装回；快照里登记表跟着变（convgen 生成的 registry_gen.go），
// 同一个包里的另一个插件不受影响；构建清单记每个插件的版本。
func TestPluginOverlay(t *testing.T) {
	src := fakeSource(t)
	d := newPluginDir(t, src, true)
	ctx := context.Background()
	reg, vers := genRegistry(t, src, d)
	hasAll(t, reg, []string{"alpha.AlphaPlugin", "alpha.BetaPlugin", "gamma.Gamma"}, []string{"up_"})
	if vers["alpha"] != "preset" || len(vers) != 3 {
		t.Fatalf("版本：%v", vers)
	}

	kimi, err := d.Upload(ctx, "boss", false, tgz(t, "", kimiFiles("kimi", "kimi", "kimi-chat")))
	if err != nil {
		t.Fatal(err)
	}
	newAlpha, err := d.Upload(ctx, "boss", true, tgz(t, "", kimiFiles("alpha", "alpha", "alpha")))
	if err != nil {
		t.Fatal(err)
	}
	beta := idOf(t, d, "beta")
	if err := d.Remove(ctx, "boss", beta); err != nil { // 预置的也能卸载
		t.Fatal(err)
	}
	reg, vers = genRegistry(t, src, d)
	hasAll(t, reg, []string{`up_kimi "rosetta/conv/up_kimi"`, "reg.OfUpstream(up_kimi.Kimi)", `up_alpha "rosetta/conv/up_alpha"`, "up_alpha.KimiPlugin", "gamma.Gamma"},
		[]string{"alpha.AlphaPlugin", "alpha.BetaPlugin", `"rosetta/conv/alpha"`})
	if got := fmt.Sprint(vers); got != fmt.Sprint(map[string]string{"kimi": kimi.ID, "alpha": newAlpha.ID, "gamma": "preset"}) {
		t.Fatalf("版本：%v", vers)
	}
	if err := d.Remove(ctx, "boss", beta); status(err) != http.StatusConflict {
		t.Fatalf("卸载两次要 409：%v", err)
	}
	if err := d.Remove(ctx, "boss", "nope"); status(err) != http.StatusNotFound {
		t.Fatalf("没有的插件要 404：%v", err)
	}
}

// 装回：只对预置的。先卸载 alpha（换成了上传的）、beta，上传 kimi 再卸载；beta、alpha 装回是预置那份。
func TestPluginInstall(t *testing.T) {
	src := fakeSource(t)
	d := newPluginDir(t, src, true)
	ctx := context.Background()
	if _, err := d.Upload(ctx, "boss", false, tgz(t, "", kimiFiles("kimi", "kimi", "kimi-chat"))); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Upload(ctx, "boss", true, tgz(t, "", kimiFiles("alpha", "alpha", "alpha"))); err != nil {
		t.Fatal(err)
	}
	if err := d.Remove(ctx, "boss", idOf(t, d, "beta")); err != nil {
		t.Fatal(err)
	}
	// 安装随程序带的：beta 装回来；alpha（换成了上传的）卸载后再安装是源码目录那份；kimi 是上传的，卸载了就没了，要再上传。
	ids := map[string]string{}
	for _, n := range []string{"alpha", "beta", "gamma", "kimi"} {
		ids[n] = idOf(t, d, n)
	}
	for _, n := range []string{"alpha", "kimi"} {
		if err := d.Remove(ctx, "boss", ids[n]); err != nil {
			t.Fatal(n, err)
		}
	}
	for _, n := range []string{"beta", "alpha"} {
		if err := d.Install(ctx, "boss", ids[n]); err != nil {
			t.Fatal(n, err)
		}
	}
	for _, n := range []string{"alpha", "beta"} { // 再安装编号不变
		if got := idOf(t, d, n); got != ids[n] {
			t.Fatalf("%s 再安装后编号变了：%s → %s", n, ids[n], got)
		}
	}
	if err := d.Install(ctx, "boss", ids["kimi"]); status(err) != http.StatusNotFound {
		t.Fatalf("上传的插件不能这样安装，要 404：%v", err)
	}
	if err := d.Install(ctx, "boss", ids["gamma"]); status(err) != http.StatusConflict {
		t.Fatalf("没卸载的要 409：%v", err)
	}
	if ms, _ := filepath.Glob(filepath.Join(d.root(), "versions", "kimi", "*")); len(ms) > 0 {
		t.Fatalf("卸载了的上传插件文件还在：%v", ms)
	}
	reg, vers := genRegistry(t, src, d)
	hasAll(t, reg, []string{"alpha.AlphaPlugin", "alpha.BetaPlugin", "gamma.Gamma"}, []string{"up_"})
	if len(vers) != 3 {
		t.Fatalf("版本：%v", vers)
	}
}

// 列表：预置的、上传的都在；状态按正在跑的程序（这里没有构建清单：程序里的插件都算 preset）；
// 卸载完的上传插件不列，卸载了的随程序带的插件列着（网页“可安装”）。
func TestPluginStates(t *testing.T) {
	d := newPluginDir(t, fakeSource(t), true)
	ctx := context.Background()
	if _, err := d.Upload(ctx, "boss", false, tgz(t, "", kimiFiles("kimi", "kimi", "kimi-chat"))); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Upload(ctx, "boss", false, tgz(t, "", kimiFiles("moon", "moon", "moon-chat"))); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"moon", "beta"} {
		if err := d.Remove(ctx, "boss", idOf(t, d, n)); err != nil {
			t.Fatal(n, err)
		}
	}
	sts, err := d.States()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]admin.PluginState{}
	for _, s := range sts {
		got[s.Name] = s
		if !pluginID.MatchString(s.ID) {
			t.Errorf("编号 %q", s.ID)
		}
	}
	if s := got["Kimi"]; fields(s.Origin, s.Status, s.ID, s.PluginVersion, s.Client) != "upload pending "+idOf(t, d, "kimi")+" 2.3.0 Kimi CLI" {
		t.Errorf("kimi：%+v", s)
	}
	if s := got["阿尔法"]; fields(s.Origin, s.Version) != "preset preset" {
		t.Errorf("alpha：%+v", s)
	}
	if s, ok := got["Kimi"]; ok && s.ID == idOf(t, d, "moon") {
		t.Errorf("卸载完的上传插件不该列：%+v", s)
	}
	if s := got["贝塔"]; fields(s.Origin, s.Status) != "preset removed" {
		t.Errorf("卸载了的预置插件要列着：%+v", s)
	}
	if sig := pluginsSig(d.root()); sig == "" {
		t.Error("插件目录的签名是空的")
	}
}

// clientFiles 是一个客户端插件的包（例：接 pi 这个客户端，发 Responses 格式）：插件 plugin、客户端转换器 conv。
func clientFiles(pkg, plugin, conv string) map[string]string {
	return map[string]string{
		"conv.go": `package ` + pkg + `

import (
	"slices"
	"rosetta/sdk/format/responses"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/reg"
)

const Name = "` + plugin + `"

var PiPlugin = reg.Plugin{Name: Name, Title: "Pi", Version: "0.1.0"}

var Pi = reg.Client[Options]{Name: "` + conv + `", Client: responses.Client{}, Defaults: Defaults, Plugin: Name}

type Options struct {
	llm.ClientCommon ` + "`yaml:\",inline\"`" + `
}

func Defaults() Options {
	return Options{ClientCommon: llm.ClientCommon{Paths: []string{"POST /pi/v1/responses"}}}
}
`,
	}
}

// 客户端插件也能上传：不用写适用平台、默认地址；插件页的种类是 client。上游、客户端转换器混在一个包里不收。
func TestClientPluginUpload(t *testing.T) {
	d := newPluginDir(t, fakeSource(t), true)
	ctx := context.Background()
	v, err := d.Upload(ctx, "boss", false, tgz(t, "", clientFiles("pi", "pi", "pi")))
	if err != nil {
		t.Fatal(err)
	}
	if v.Kind != admin.KindClient {
		t.Fatalf("这一版的种类：%+v", v)
	}
	sts, err := d.States()
	if err != nil {
		t.Fatal(err)
	}
	if i := slices.IndexFunc(sts, func(s admin.PluginState) bool { return s.ID == idOf(t, d, "pi") }); i < 0 || sts[i].Kind != admin.KindClient {
		t.Fatalf("插件页的种类：%+v", sts)
	}
	mixed := clientFiles("pi2", "pi2", "pi2")
	mixed["conv.go"] += "\nvar Up = reg.Upstream[Options]{Name: \"pi2-up\", Converter: nil, Defaults: Defaults, Plugin: Name, Executor: \"deepseek\", Auth: reg.APIKey, BaseURL: \"\"}\n"
	if _, err := d.Upload(ctx, "boss", false, tgz(t, "", mixed)); status(err) != http.StatusBadRequest || !strings.Contains(err.Error(), "既登记了上游转换器又登记了客户端转换器") {
		t.Fatalf("混在一起：%v", err)
	}
}
