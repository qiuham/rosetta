package convgen

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// tree 在临时目录里建一个最小源码目录：go.mod（模块 m）加 files（相对路径 → 内容）。
func tree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	files["go.mod"] = "module m\n\ngo 1.26\n"
	for p, s := range files {
		full := filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

const goodA = `package a

import "m/sdk/llm/reg"

const Name = "conv-a"

var A = reg.Upstream[Options]{Name: Name, Converter: Converter{}, Defaults: Defaults, Plugin: "x", Executor: "x", Auth: reg.OAuth}
`

// 合约定的包：认出登记（上游转换器、客户端转换器、插件），没有登记的包跳过，按名字排序，导入路径用 go.mod 的模块名；生成的文件可重复。
func TestGenerate(t *testing.T) {
	root := tree(t, map[string]string{
		"conv/a/a.go": goodA,
		"conv/b/b.go": "package bee\n\nimport r \"m/sdk/llm/reg\"\n\nvar (\n\tB1 = r.Upstream[O]{Name: \"b-one\", Converter: C{}, Defaults: D, Plugin: \"x\", Executor: \"x\", Auth: r.APIKey}\n" +
			"\tB0 = r.Upstream[O]{Name: \"aa\", Converter: C{}, Defaults: D, Plugin: \"x\", Executor: \"x\", Auth: r.APIKey}\n)\n",
		"conv/b/b_test.go":     "package bee\n\nimport \"m/sdk/llm/reg\"\n\nvar T = reg.Upstream[O]{}\n", // 测试文件不看
		"conv/entry/entry.go":  "package entry\n\nfunc F() {}\n",
		"conv/testdata/x.go":   "package x\n",
		"conv/a/notes.txt":     "x",
		"conv/a/a_ignored.go":  "//go:build ignore\n\npackage a\n\nimport \"m/sdk/llm/reg\"\n\nvar Z = reg.Upstream[O]{Name: \"z\"}\n",
		"conv/b/other_file.go": "package bee\n\nvar NotReg = struct{}{}\n",
		"conv/b/plugin.go":     "package bee\n\nimport r \"m/sdk/llm/reg\"\n\nvar XPlugin = r.Plugin{Name: \"x\", Title: \"X\", Platforms: nil}\n",
		// 客户端插件：只登记客户端转换器，不用写 Platforms
		"conv/k/k.go": "package k\n\nimport \"m/sdk/llm/reg\"\n\nvar K = reg.Client[O]{Name: \"k\", Client: C{}, Defaults: D, Plugin: \"kp\"}\n\n" +
			"var KPlugin = reg.Plugin{Name: \"kp\", Title: \"K\"}\n",
	})
	cs, err := Scan(root)
	if err != nil {
		t.Fatal(err)
	}
	got := []string{}
	for _, c := range cs {
		got = append(got, c.Name+"="+c.Pkg+"."+c.Var+"@"+c.Path)
	}
	want := "aa=bee.B0@m/conv/b b-one=bee.B1@m/conv/b conv-a=a.A@m/conv/a k=k.K@m/conv/k kp=k.KPlugin@m/conv/k x=bee.XPlugin@m/conv/b"
	if strings.Join(got, " ") != want {
		t.Fatalf("扫到 %v，要 %s", got, want)
	}
	b, err := Generate(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{`"m/conv/a"`, `"m/conv/b"`, `"m/sdk/llm/reg"`, "reg.OfUpstream(bee.B0), // aa", "DO NOT EDIT.",
		"var clientRegistry = []reg.ClientConv{\n\treg.OfClient(k.K), // k\n}",
		"var pluginMeta = []reg.Plugin{\n\tk.KPlugin,   // kp\n\tbee.XPlugin, // x\n}"} {
		if !strings.Contains(string(b), s) {
			t.Errorf("生成的文件缺 %s：\n%s", s, b)
		}
	}
	if err := os.MkdirAll(filepath.Join(root, "app"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, Out), []byte("old"), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := Write(root); err != nil {
		t.Fatal(err)
	}
	if w, _ := os.ReadFile(filepath.Join(root, Out)); string(w) != string(b) {
		t.Errorf("写出的和生成的不同")
	}
}

// 不合约定：一次全报出来，说清哪个包哪个变量缺什么；不写文件。
func TestGenerateRejects(t *testing.T) {
	for _, c := range []struct {
		name  string
		files map[string]string
		want  []string
	}{
		{"缺必填项", map[string]string{"conv/a/a.go": "package a\n\nimport \"m/sdk/llm/reg\"\n\nvar A = reg.Upstream[O]{Name: \"a\", Converter: C{}}\n"},
			[]string{"conv/a 的 A", "缺 Defaults、Plugin、Executor、Auth"}},
		{"名字不是常量", map[string]string{"conv/a/a.go": "package a\n\nimport \"m/sdk/llm/reg\"\n\nvar n = \"a\"\n\nvar A = reg.Upstream[O]{Name: n, Converter: C{}, Defaults: D, Plugin: \"x\", Executor: \"x\", Auth: \"y\"}\n"},
			[]string{"conv/a 的 A", "Name 要是不空的字符串常量"}},
		{"没导出", map[string]string{"conv/a/a.go": "package a\n\nimport \"m/sdk/llm/reg\"\n\nvar a = reg.Upstream[O]{Name: \"a\", Converter: C{}, Defaults: D, Plugin: \"x\", Executor: \"x\", Auth: \"y\"}\n"},
			[]string{"conv/a 的 a", "要导出"}},
		{"没按名字写字段", map[string]string{"conv/a/a.go": "package a\n\nimport \"m/sdk/llm/reg\"\n\nvar A = reg.Upstream[O]{\"a\", C{}, D, \"x\", \"y\", nil, false, \"\"}\n"},
			[]string{"conv/a 的 A", "按名字写"}},
		{"不是字面量", map[string]string{"conv/a/a.go": "package a\n\nimport \"m/sdk/llm/reg\"\n\nvar A reg.Upstream[O] = f()\n"},
			[]string{"conv/a 的 A", "字面量"}},
		{"名字重复", map[string]string{"conv/a/a.go": goodA,
			"conv/b/b.go": "package b\n\nimport \"m/sdk/llm/reg\"\n\nvar B = reg.Upstream[O]{Name: \"conv-a\", Converter: C{}, Defaults: D, Plugin: \"x\", Executor: \"x\", Auth: \"y\"}\n"},
			[]string{"上游转换器名字 conv-a 重复", "m/conv/a 的 A", "m/conv/b 的 B"}},
		{"插件缺必填项", map[string]string{"conv/a/a.go": goodA, "conv/a/p.go": "package a\n\nimport \"m/sdk/llm/reg\"\n\nvar P = reg.Plugin{Name: \"x\"}\n"},
			[]string{"conv/a 的 P", "缺 Title"}},
		{"上游插件缺平台", map[string]string{"conv/a/a.go": goodA, "conv/a/p.go": "package a\n\nimport \"m/sdk/llm/reg\"\n\nvar P = reg.Plugin{Name: \"x\", Title: \"t\"}\n"},
			[]string{"上游插件 x", "缺 Platforms"}},
		{"一个插件两种转换器", map[string]string{"conv/a/a.go": goodA, "conv/a/p.go": "package a\n\nimport \"m/sdk/llm/reg\"\n\nvar P = reg.Plugin{Name: \"x\", Title: \"t\", Platforms: nil}\n\n" +
			"var K = reg.Client[O]{Name: \"k\", Client: C{}, Defaults: D, Plugin: \"x\"}\n"},
			[]string{"插件 x", "既登记了上游转换器又登记了客户端转换器"}},
		{"客户端转换器缺必填项", map[string]string{"conv/a/a.go": goodA, "conv/k/k.go": "package k\n\nimport \"m/sdk/llm/reg\"\n\nvar K = reg.Client[O]{Name: \"k\"}\n"},
			[]string{"conv/k 的 K", "缺 Client、Defaults、Plugin"}},
		{"插件名字重复", map[string]string{"conv/a/a.go": goodA, "conv/a/p.go": "package a\n\nimport \"m/sdk/llm/reg\"\n\nvar P = reg.Plugin{Name: \"x\", Title: \"t\", Platforms: nil}\n\nvar Q = reg.Plugin{Name: \"x\", Title: \"t\", Platforms: nil}\n"},
			[]string{"插件名字 x 重复"}},
		{"一个也没有", map[string]string{"conv/entry/e.go": "package entry\n"}, []string{"没有登记任何转换器"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := tree(t, c.files)
			err := Write(root)
			if err == nil {
				t.Fatal("应该报错")
			}
			for _, w := range c.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("报错里没有 %q：%v", w, err)
				}
			}
			if _, e := os.Stat(filepath.Join(root, Out)); e == nil {
				t.Error("不合约定时不该写文件")
			}
		})
	}
}
