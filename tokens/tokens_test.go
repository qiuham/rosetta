package tokens

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"rosetta/core"
	"rosetta/sdk/format/claude"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/testkit/perfcap"
)

func TestCount(t *testing.T) {
	text := func(s string) ir.Block { return ir.Block{Kind: ir.KindText, Text: ir.S(s)} }
	r := &ir.Request{System: []ir.Block{text("You are a helpful assistant.")},
		Messages: []ir.Message{{Role: ir.RoleUser, Blocks: []ir.Block{text("hello world")}}}}
	n, err := Count(r)
	if err != nil || n < 5 || n > 20 {
		t.Fatalf("纯文字：%d %v", n, err)
	}
	r.Messages[0].Blocks = append(r.Messages[0].Blocks, ir.Block{Kind: ir.KindImage, Media: &ir.Media{URL: "https://example.com/a.png"}},
		ir.Block{Kind: ir.KindToolUse, ToolUse: &ir.ToolUse{Name: "Read", Input: json.RawMessage(`{"path":"/a"}`)}},
		ir.Block{Kind: ir.KindToolResult, ToolResult: &ir.ToolResult{Content: []ir.Block{text("file content here")}}})
	r.Tools = []ir.Tool{{Kind: ir.ToolFunction, Name: "Read", Description: ir.S("读文件"), Schema: json.RawMessage(`{"type":"object"}`)}}
	m, err := Count(r)
	if err != nil || m < n+ImageTokens+10 || m > n+ImageTokens+60 {
		t.Fatalf("加图片、工具调用、工具结果、工具定义：%d（纯文字 %d）", m, n)
	}
}

// TestCaptures：60 个真实抓包都能数，打印数出来的中位数和耗时（testdata/private/cap，没有就跳过）。
func TestCaptures(t *testing.T) {
	files, _ := filepath.Glob("../testdata/private/cap/*.json")
	if len(files) == 0 {
		t.Skip("没有 testdata/private/cap/ 抓包")
	}
	var ns []int
	var ds []time.Duration
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		r, err := claude.Client{}.Decode(&core.Req{Method: http.MethodPost, Body: b})
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		n, err := Count(r)
		ds = append(ds, time.Since(start))
		if err != nil || n <= 0 {
			t.Fatalf("%s：%d %v", filepath.Base(f), n, err)
		}
		ns = append(ns, n)
	}
	sort.Ints(ns)
	sort.Slice(ds, func(i, j int) bool { return ds[i] < ds[j] })
	t.Logf("%d 个抓包：token 数中位数 %d、最大 %d；数一次中位数 %s、最大 %s", len(ns), ns[len(ns)/2], ns[len(ns)-1], ds[len(ds)/2], ds[len(ds)-1])
}

// maxCountAllocs 是数一个小请求（系统提示、一句话、一个工具）的分配次数上限：分词库每段文字都要切词、查表。
// 2026-11-20 量：40 次。60 个真实抓包（约 2.1 万 token）数一次中位数约 5 毫秒、最大约 12 毫秒（本机，TestCaptures 的日志）。
const maxCountAllocs = 40

func TestCountAllocs(t *testing.T) {
	if perfcap.Race {
		t.Skip("-race 下分配次数不准；check.sh 另跑不带 -race 的闸门")
	}
	r := &ir.Request{System: []ir.Block{{Kind: ir.KindText, Text: ir.S("You are Claude Code.")}},
		Messages: []ir.Message{{Role: ir.RoleUser, Blocks: []ir.Block{{Kind: ir.KindText, Text: ir.S("列出当前目录")}}}},
		Tools:    []ir.Tool{{Kind: ir.ToolFunction, Name: "Bash", Description: ir.S("运行命令"), Schema: json.RawMessage(`{"type":"object"}`)}}}
	_, _ = Count(r)
	n := testing.AllocsPerRun(50, func() { _, _ = Count(r) })
	t.Logf("数一个小请求 %.1f 次分配，上限 %d", n, maxCountAllocs)
	if n > maxCountAllocs {
		t.Fatal("超过上限")
	}
}
