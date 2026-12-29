package codex_test

import (
	"os"
	"runtime"
	"sort"
	"strconv"
	"testing"
	"time"

	"rosetta/conv/codex"
	"rosetta/sdk/convert"
	"rosetta/sdk/format/claude"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/testkit/perfcap"
)

// TestBuildPerf 量纯转换：Claude 请求（60 个真实抓包 + 合成形状）解码好的中间值 → codex 的 Build，每个输入的中位数。
// ROSETTA_PERF=1 才跑。第 2 步拿它对 step1c 交替跑（同一个文件放进两边的源码；step1c 那边没有 BaseURL，只跑一种）。
// 两种形状各报一行：chatgpt.com（WebSocket：预热帧 + 正式请求帧）和别的地址（HTTP）。
func TestBuildPerf(t *testing.T) {
	if os.Getenv("ROSETTA_PERF") != "1" {
		t.Skip("ROSETTA_PERF=1 才跑")
	}
	passes := 20
	if s := os.Getenv("ROSETTA_PERF_PASSES"); s != "" {
		passes, _ = strconv.Atoi(s)
	}
	var mids []*ir.Request
	for _, c := range perfcap.Load(t) {
		r, err := claude.Client{}.Decode(&convert.Req{Body: c.Body})
		if err != nil {
			t.Fatal(err)
		}
		mids = append(mids, r)
	}
	for _, s := range perfcap.Shapes() {
		r, err := claude.Client{}.Decode(&convert.Req{Body: s.Body})
		if err != nil {
			t.Fatal(err)
		}
		mids = append(mids, r)
	}
	o := codex.Defaults()
	o.ModelMap = map[string]string{"*": "gpt-6.1-sol"}
	_ = o.Validate()
	at := time.Unix(1795491000, 123456789)
	for _, base := range []string{"https://chatgpt.com/backend-api/codex", "https://relay.example.com/codex"} {
		a := &convert.Attempt{Node: "cx01", Opts: &o, ClientFormat: string(llm.FormatClaude), Caller: "k1", StickyKey: "0123456789abcdef", N: 1,
			RequestID: "req0123456789abc", Start: at, Now: at, BaseURL: base}
		buildPerf(t, mids, a, passes)
	}
}

// buildPerf 量一种形状：Build（WebSocket 时连同读者交出正式请求帧）每个输入的中位数、p99、一遍分配的字节、请求体大小。
func buildPerf(t *testing.T, mids []*ir.Request, a *convert.Attempt, passes int) {
	per := make([]time.Duration, len(mids))
	sizes := make([]int, len(mids))
	build := func(m *ir.Request) int {
		out, rd, err := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, m), a)
		if err != nil {
			t.Fatal(err)
		}
		if out.Transport != convert.TransportWebSocket {
			return len(out.Body)
		}
		var s convert.Step[ir.Event]
		rd.Feed(convert.RawEvent{Frame: []byte(`{"type":"response.completed","response":{"id":"resp_prewarm"}}`)}, &s)
		return len(out.Body) + len(s.Send[0])
	}
	for i, m := range mids {
		var runs []time.Duration
		for p := 0; p <= passes; p++ {
			t0 := time.Now()
			sizes[i] = build(m)
			if d := time.Since(t0); p > 0 {
				runs = append(runs, d)
			}
		}
		per[i] = med(runs)
	}
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	before := ms.TotalAlloc
	for _, m := range mids {
		build(m)
	}
	runtime.ReadMemStats(&ms)
	size := 0
	for _, n := range sizes {
		size += n
	}
	t.Logf("纯转换 Build（%s）：%d 个输入，中位数 %.1f 微秒，p99 %.1f 微秒；一遍分配 %d 字节；请求体共 %d 字节",
		a.BaseURL, len(mids), us(med(per)), us(p99(per)), ms.TotalAlloc-before, size)
}

func med(ds []time.Duration) time.Duration {
	s := append([]time.Duration(nil), ds...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	return s[len(s)/2]
}

func p99(ds []time.Duration) time.Duration {
	s := append([]time.Duration(nil), ds...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	return s[len(s)*99/100]
}

func us(d time.Duration) float64 { return float64(d) / float64(time.Microsecond) }
