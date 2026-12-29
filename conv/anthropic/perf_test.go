package anthropic_test

import (
	"os"
	"runtime"
	"sort"
	"strconv"
	"testing"
	"time"

	"rosetta/conv/anthropic"
	"rosetta/sdk/convert"
	"rosetta/sdk/format/claude"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/testkit/perfcap"
)

// TestBuildPerf 量 anthropic-sub 的纯转换：60 个真实抓包（Claude Code 发给 rosetta 的请求体）+ 合成形状，两条路：
//   - Claude 入口（直通改原文）：Build 的输入是请求原文和 Claude Code 的头；
//   - Responses 入口那条路的上游一半（转换）：Build 的输入是解码好的中间值。
//
// 每个输入的中位数、p99、一遍分配的字节、请求体大小。ROSETTA_PERF=1 才跑。第 2 步拿它对 step2-tlsopt 交替跑
// （同一个文件放进两边的源码）。
func TestBuildPerf(t *testing.T) {
	if os.Getenv("ROSETTA_PERF") != "1" {
		t.Skip("ROSETTA_PERF=1 才跑")
	}
	passes := 20
	if s := os.Getenv("ROSETTA_PERF_PASSES"); s != "" {
		passes, _ = strconv.Atoi(s)
	}
	var bodies [][]byte
	for _, c := range perfcap.Load(t) {
		bodies = append(bodies, c.Body)
	}
	for _, s := range perfcap.Shapes() {
		bodies = append(bodies, s.Body)
	}
	var mids []*ir.Request
	for _, b := range bodies {
		r, err := claude.Client{}.Decode(&convert.Req{Body: b})
		if err != nil {
			t.Fatal(err)
		}
		mids = append(mids, r)
	}
	o := anthropic.SubDefaults()
	at := time.Unix(1795491000, 123456789)
	hdr := convert.Header{{Name: "User-Agent", Value: "claude-cli/2.1.358 (external, sdk-cli)"}, {Name: "X-Claude-Code-Session-Id", Value: "9444afb1-dd56-4887-aa90-e08b351b6da6"},
		{Name: "X-Stainless-Lang", Value: "js"}, {Name: "Anthropic-Beta", Value: "claude-code-20250219,oauth-2025-04-20,interleaved-thinking-2025-05-14"},
		{Name: "Anthropic-Version", Value: "2023-06-01"}, {Name: "X-App", Value: "cli"}}
	for _, entry := range []string{string(llm.FormatClaude), "responses"} {
		a := &convert.Attempt{Node: "cc01", Opts: &o, ClientFormat: entry, Caller: "k1", StickyKey: "0123456789abcdef", N: 1,
			RequestID: "req0123456789abc", Start: at, Now: at}
		per := make([]time.Duration, len(bodies))
		sizes := make([]int, len(bodies))
		build := func(i int) int {
			raw := &convert.Req{Header: hdr, Body: bodies[i]}
			var in convert.Input[ir.Request]
			if entry == string(llm.FormatClaude) {
				in = convert.NewInput[ir.Request](raw, nil)
			} else {
				in = convert.MidInput[ir.Request](raw, mids[i])
			}
			out, _, err := anthropic.Sub{}.Build(in, a)
			if err != nil {
				t.Fatal(err)
			}
			return len(out.Body)
		}
		for i := range bodies {
			var runs []time.Duration
			for p := 0; p <= passes; p++ {
				t0 := time.Now()
				sizes[i] = build(i)
				if d := time.Since(t0); p > 0 {
					runs = append(runs, d)
				}
			}
			sort.Slice(runs, func(x, y int) bool { return runs[x] < runs[y] })
			per[i] = runs[len(runs)/2]
		}
		var m0, m1 runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&m0)
		total := 0
		for i := range bodies {
			total += build(i)
		}
		runtime.ReadMemStats(&m1)
		sorted := append([]time.Duration(nil), per...)
		sort.Slice(sorted, func(x, y int) bool { return sorted[x] < sorted[y] })
		t.Logf("%s 入口：%d 个输入，中位数 %.1f 微秒，p99 %.1f 微秒；一遍分配 %.1f MB；请求体合计 %.2f MB",
			entry, len(bodies), us(sorted[len(sorted)/2]), us(sorted[len(sorted)*99/100]), float64(m1.TotalAlloc-m0.TotalAlloc)/1e6, float64(total)/1e6)
	}
}

func us(d time.Duration) float64 { return float64(d.Nanoseconds()) / 1e3 }
