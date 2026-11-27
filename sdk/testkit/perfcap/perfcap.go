// Package perfcap 是性能测试共用的小工具：读真实抓包、造合成的大请求、按统一口径计时。
//
// 计时口径（docs/host.md 第十七节）：每个抓包跑 10 遍取最快，再取 60 个最快值的中位数和最大值。
// 真实抓包只在 testdata/private/cap/（不提交）。没有时 Load 让测试跳过。
package perfcap

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"
)

// Passes 是每个抓包跑的遍数，取最快的一遍。
const Passes = 10

// Capture 是一个真实抓包：Claude Code 发来的请求体原文。
type Capture struct {
	Name string // 文件名去掉 .json，例如 req42
	Body []byte
}

// Root 返回仓库根目录的绝对路径（本文件在 sdk/testkit/perfcap）。
func Root() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", "..", ".."))
}

// PrivateDir 返回 testdata/private 下的一个目录，例如 PrivateDir("cap")。
func PrivateDir(name string) string { return filepath.Join(Root(), "testdata", "private", name) }

// Load 读 testdata/private/cap/ 的全部抓包，按文件名排序。没有抓包时 tb.Skip。
func Load(tb testing.TB) []Capture {
	tb.Helper()
	files, _ := filepath.Glob(filepath.Join(PrivateDir("cap"), "*.json"))
	if len(files) == 0 {
		tb.Skipf("没有真实抓包（%s），跳过", PrivateDir("cap"))
	}
	sort.Strings(files)
	out := make([]Capture, 0, len(files))
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			tb.Fatal(err)
		}
		out = append(out, Capture{Name: strings.TrimSuffix(filepath.Base(f), ".json"), Body: b})
	}
	return out
}

// Best 跑 n 遍 f，返回最快一遍的耗时。
func Best(n int, f func()) time.Duration {
	best := time.Duration(1<<63 - 1)
	for range n {
		t0 := time.Now()
		f()
		best = min(best, time.Since(t0))
	}
	return best
}

// Median 返回中位数（偶数个时取靠后的一个）。
func Median(ds []time.Duration) time.Duration {
	s := append([]time.Duration(nil), ds...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	return s[len(s)/2]
}

// Max 返回最大值。
func Max(ds []time.Duration) time.Duration {
	m := time.Duration(0)
	for _, d := range ds {
		m = max(m, d)
	}
	return m
}

// Ms 把耗时写成毫秒，保留两位小数。
func Ms(d time.Duration) string { return fmt.Sprintf("%.2f", float64(d.Nanoseconds())/1e6) }

// Synthetic 造一个至少 size 字节的 claude 格式请求（合成内容，可以提交）。
// 结构照 Claude Code：30 个工具（带嵌套 schema，一半带 $schema 要整理）、系统提示 2 段，
// 然后一轮一轮地加对话：用户文字、助手文字加工具调用、工具结果（约 2 KB 文字），直到够大。
func Synthetic(size int) []byte {
	var b strings.Builder
	b.Grow(size + 64*1024)
	b.WriteString(`{"model":"claude-opus-4-5","max_tokens":32000,"stream":true,`)
	b.WriteString(`"metadata":{"user_id":"{\"session_id\":\"5f1d2c3b-0000-4000-8000-000000000001\"}"},`)
	b.WriteString(`"thinking":{"type":"adaptive"},"output_config":{"effort":"high"},`)
	b.WriteString(`"system":[{"type":"text","text":"You are a synthetic assistant used for benchmarks."},`)
	b.WriteString(`{"type":"text","text":"` + strings.Repeat("Follow the rules. ", 200) + `","cache_control":{"type":"ephemeral"}}],`)
	b.WriteString(`"tools":[`)
	for i := range 30 {
		if i > 0 {
			b.WriteByte(',')
		}
		dialect := ""
		if i%2 == 0 {
			dialect = `"$schema":"https://json-schema.org/draft/2020-12/schema",`
		}
		fmt.Fprintf(&b, `{"name":"tool_%02d","description":"%s","input_schema":{%s"type":"object",`+
			`"properties":{"path":{"type":"string","description":"%s"},"limit":{"type":"integer","minimum":1},`+
			`"mode":{"type":"string","enum":["a","b","c"]},"opts":{"type":"object","properties":{"deep":{"type":"boolean"}}}},`+
			`"required":["path"],"additionalProperties":false}}`,
			i, strings.Repeat("Does a synthetic thing. ", 40), dialect, strings.Repeat("A path. ", 20))
	}
	b.WriteString(`],"messages":[`)
	result := strings.Repeat("line of synthetic tool output\\n", 70)
	for turn := 0; b.Len() < size; turn++ {
		if turn > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"role":"user","content":[{"type":"text","text":"Please do step %d of the synthetic task."}]},`, turn)
		fmt.Fprintf(&b, `{"role":"assistant","content":[{"type":"text","text":"Running step %d."},`+
			`{"type":"tool_use","id":"toolu_%06d","name":"tool_%02d","input":{"path":"/tmp/f%d","limit":%d}}]},`,
			turn, turn, turn%30, turn, turn+1)
		fmt.Fprintf(&b, `{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_%06d","content":"%s"}]}`, turn, result)
	}
	b.WriteString(`]}`)
	return []byte(b.String())
}

// Shape 是一种固定形状的合成请求，给分配次数闸门用（没有私有抓包的地方也能跑）。
type Shape struct {
	Name string
	Body []byte
}

// Shapes 返回 4 种形状：只有一句话的小请求、30 个工具加一轮对话、256 KB 的长对话、1 MB 的长对话。
// 分开定上限，免得只看 1 MB 的总数，小请求涨几倍也看不出来。
func Shapes() []Shape {
	return []Shape{
		{"small", []byte(`{"model":"claude-opus-4-5","max_tokens":1024,"stream":true,` +
			`"system":"You are a helpful assistant.","messages":[{"role":"user","content":"hi"}]}`)},
		{"tools", Synthetic(1)},
		{"history256k", Synthetic(256 << 10)},
		{"1mb", Synthetic(1 << 20)},
	}
}

// Headroom 是分配次数上限比量到的多留的比例：上限 = 量到的 × 1.2。
const Headroom = 1.2

// AllocLimit 是一个抓包的分配次数上限：Headroom × (base + perKB × 抓包的 KB 数)。
// base、perKB 是 60 个抓包（47 到 92 KB）量到的分配次数对大小的直线拟合，各包的测试里写常量。
// 每个抓包按自己的大小比，一个小抓包的分配次数翻几倍也会报出来。
func AllocLimit(base, perKB float64, size int) float64 {
	return Headroom * (base + perKB*float64(size)/1024)
}

// CheckCaptureAllocs 对每个抓包量一次 measure 的分配次数，和 AllocLimit 比，超了就报错。日志给最紧的一个。
func CheckCaptureAllocs(t *testing.T, what string, base, perKB float64, measure func(Capture) float64) {
	t.Helper()
	worst, worstName, worstN, worstLim := 0.0, "", 0.0, 0.0
	var xs, ys []float64
	for _, c := range Load(t) {
		n := measure(c)
		xs, ys = append(xs, float64(len(c.Body))/1024), append(ys, n)
		lim := AllocLimit(base, perKB, len(c.Body))
		if n > lim {
			t.Errorf("%s %s：%.0f 次分配，上限 %.0f", what, c.Name, n, lim)
		}
		if r := n / lim; r > worst {
			worst, worstName, worstN, worstLim = r, c.Name, n, lim
		}
	}
	t.Logf("%s：最紧的是 %s，%.0f 次分配，上限 %.0f（用了 %.0f%%）", what, worstName, worstN, worstLim, worst*100)
	a, b, dev := fit(xs, ys)
	t.Logf("%s：%d 个抓包量到 %.0f 到 %.0f 次，拟合 %.1f + %.3f × KB，最大偏差 %.1f%%（重定上限时用）",
		what, len(ys), slices.Min(ys), slices.Max(ys), a, b, dev*100)
}

// fit 是最小二乘的直线 y = a + b × x，dev 是各点相对拟合值的最大偏差。
func fit(xs, ys []float64) (a, b, dev float64) {
	n := float64(len(xs))
	var sx, sy, sxx, sxy float64
	for i := range xs {
		sx, sy, sxx, sxy = sx+xs[i], sy+ys[i], sxx+xs[i]*xs[i], sxy+xs[i]*ys[i]
	}
	if d := n*sxx - sx*sx; d != 0 {
		b = (n*sxy - sx*sy) / d
	}
	a = (sy - b*sx) / n
	for i := range xs {
		if f := a + b*xs[i]; f > 0 {
			dev = max(dev, math.Abs(ys[i]-f)/f)
		}
	}
	return a, b, dev
}

// CheckShapeAllocs 对每种合成形状量一次 measure 的分配次数，和 limits 里同名的上限比。
func CheckShapeAllocs(t *testing.T, what string, limits map[string]float64, measure func(Shape) float64) {
	t.Helper()
	for _, s := range Shapes() {
		lim, ok := limits[s.Name]
		if !ok {
			t.Fatalf("%s：形状 %s 没有上限", what, s.Name)
		}
		n := measure(s)
		t.Logf("%s %s：%.0f 次分配，上限 %.0f", what, s.Name, n, lim)
		if n > lim {
			t.Errorf("%s %s：%.0f 次分配，超过上限 %.0f", what, s.Name, n, lim)
		}
	}
}
