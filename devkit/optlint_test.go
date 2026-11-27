package devkit

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// allowFile 是选项检查的白名单（相对本包）。
const allowFile = "optlint-allow.yaml"

// baselineWhy 是重新生成时新行的理由（要改成“结构：…”或“值（暂留，未做成选项）：…”，检查不认这个理由以外的写法也照样过）。
const baselineWhy = "待定：新命中，改成选项或写明理由"

// TestPluginValuesInOptions：插件包里像“值”的字面量（地址、请求头的值、路径、时长常量）要么是选项，要么在白名单里写了理由。
// 重新生成白名单（已有的理由留着）：OPTLINT_UPDATE=1 go test ./devkit -run TestPluginValuesInOptions。
func TestPluginValuesInOptions(t *testing.T) {
	root, _ := filepath.Abs("..")
	dirs, err := PluginDirs(root)
	if err != nil {
		t.Fatal(err)
	}
	hits, err := Scan(root, dirs)
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv("OPTLINT_UPDATE") != "" {
		old, _ := LoadAllow(allowFile)
		writeAllow(t, Baseline(hits, old, baselineWhy))
		return
	}
	allow, err := LoadAllow(allowFile)
	if err != nil {
		t.Fatal(err)
	}
	missing, unused := Check(hits, allow)
	for _, h := range missing {
		t.Errorf("%s:%d 写死了 %s %q：改成选项（默认值写进 official.yaml），或加进 devkit/%s 并写明为什么是结构", h.File, h.Line, h.Kind, h.Text, allowFile)
	}
	for _, a := range unused {
		t.Errorf("devkit/%s 里 %s 的 %s %q 没用上了：删掉这一行", allowFile, a.File, a.Kind, a.Text)
	}
}

func writeAllow(t *testing.T, as []Allow) {
	t.Helper()
	b, err := yaml.Marshal(as)
	if err != nil {
		t.Fatal(err)
	}
	head := "# 选项检查的白名单（devkit/optlint.go）：插件包里允许写死的字面量，每行写明为什么是“结构”。\n" +
		"# 理由以“结构：”开头的是真的结构（换了请求就坏、换单位、只在测试里用）；以“值（暂留，未做成选项）：”开头的是还没做成\n" +
		"# 选项的值（v4-integ 合并 v4-options 后收紧，11-27），以后改成选项就删掉那一行。重新生成时新命中的行写“" + baselineWhy + "”。\n" +
		"# 重新生成（已有的理由留着）：OPTLINT_UPDATE=1 go test ./devkit -run TestPluginValuesInOptions\n"
	if err := os.WriteFile(allowFile, append([]byte(head), b...), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("写了 %d 行", len(as))
}

// TestScanCatchesNewURL：反例。插件里新写一个地址、一个请求头的值、一个路径、一个时长常量，检查都要报出来；
// 变量换单位、头名不报。
func TestScanCatchesNewURL(t *testing.T) {
	root := t.TempDir()
	src := `package foo

import (
	"time"

	"rosetta/sdk/opt"
	"rosetta/sdk/plugin"
)

const tokenURL = "https://auth.example.com/oauth/token"

func build(h plugin.Header, secs int) (*plugin.OutRequest, time.Duration) {
	h = append(h, plugin.Field{Name: "X-Client", Value: "foo/1.0"}, plugin.Field{Name: "Authorization", Slot: plugin.SlotRequired})
	h = opt.Set(h, "Accept", "text/event-stream")
	wait := time.Duration(secs) * time.Second
	return &plugin.OutRequest{Path: "/v1/chat", Header: h}, wait + 5*time.Minute
}
`
	if err := os.MkdirAll(filepath.Join(root, "conv", "foo"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "conv", "foo", "foo.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	hits, err := Scan(root, []string{"conv/foo"})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, h := range hits {
		got = append(got, fmt.Sprintf("%s %s", h.Kind, h.Text))
	}
	want := []string{"duration 5 * time.Minute", "header Accept: text/event-stream", "header X-Client: foo/1.0", "path /v1/chat",
		"url https://auth.example.com/oauth/token"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("查出：\n%s\n要：\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	missing, unused := Check(hits, []Allow{{File: "conv/foo/foo.go", Kind: "path", Text: "/v1/chat", Why: "测试"},
		{File: "conv/foo/foo.go", Kind: "url", Text: "https://old.example.com", Why: "测试"}})
	if len(missing) != 4 || len(unused) != 1 {
		t.Fatalf("白名单外 %d 处（要 4）、没用上 %d 行（要 1）", len(missing), len(unused))
	}
}
