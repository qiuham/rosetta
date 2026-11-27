package accept_test

import (
	"net/http"
	"os"
	"sort"
	"strconv"
	"testing"
	"time"

	"rosetta/sdk/jsonv"
	"rosetta/testsupport/fakecodex"
)

// 验收第 6 条：60 个抓包走整条链路，rosetta 自己花的时间。
//
// 不走网络：客户端用 httptest.ResponseRecorder 直接调 Handler；发上游的连接是内存管道（memTransport），
// 另一头的假上游回排好的 SSE 字节。量的是 Handler 总耗时：含上游请求写成 HTTP/1.1 字节、读回复（第 2 步之前的口径
// 是标准库 RoundTripper 直接回，不写字节；带 TLS 档案的请求由核心自己写 HTTP/1.1，口径改了，两边用同一个测试比）。
// 每个抓包先跑 1 遍预热，再跑 ROSETTA_PERF_PASSES 遍（默认 3）取中位数；报 60 个中位数的中位数和最大值。
func TestOverhead(t *testing.T) {
	caps := loadCaptures(t)
	passes := 3
	if s := os.Getenv("ROSETTA_PERF_PASSES"); s != "" {
		if n, err := strconv.Atoi(s); err == nil && n > 0 {
			passes = n
		}
	}
	med, mx, size := overhead(t, caps, passes)
	t.Logf("每个请求 rosetta 自己花 中位数 %.2f 毫秒，最大 %.2f 毫秒（%d 个抓包，每个 %d 遍取中位数；请求体中位数 %d 字节）",
		ms(med), ms(mx), len(caps), passes, size)
}

func overhead(t *testing.T, caps []capture, passes int) (med, mx time.Duration, size int) {
	t.Helper()
	tr := &memTransport{}
	// 内存里的假上游只能走 HTTP（transport: http）；WebSocket 每请求建连的开销另外量（TestOverheadWS）。
	e := newEnv(t, envOpt{accounts: []string{"cx01"}, client: tr.client(), options: "transport: http"})
	bodies := make([][]byte, len(caps))
	sizes := make([]int, len(caps))
	for i, c := range caps {
		bodies[i] = withModel(t, c.Raw, "claude-opus-4-5")
		sizes[i] = len(bodies[i])
	}
	reply := sseBytes(fakecodex.Stream("resp_p",
		fakecodex.ReasoningItem("rs_p", summary, "enc-p"),
		fakecodex.MessageItem("msg_p", say),
		fakecodex.CallItem("fc_p", "call_p", "Read", args)))
	per := make([]time.Duration, len(caps))
	for i := range caps {
		var runs []time.Duration
		for p := 0; p <= passes; p++ {
			tr.push(reply)
			t0 := time.Now()
			r := e.post(bodies[i])
			d := time.Since(t0)
			if r.Status != http.StatusOK {
				t.Fatalf("%s：%d %s", caps[i].Name, r.Status, short(r.Body))
			}
			if p > 0 { // 第 0 遍是预热
				runs = append(runs, d)
			}
		}
		per[i] = median(runs)
	}
	sort.Ints(sizes)
	return median(per), maxOf(per), sizes[len(sizes)/2]
}

// withModel 只改请求体的 model，别的字节照抓包原文（审查意见：不要用 encoding/json 重写一遍，
// 那样键会排序、<>& 会转义，量的就不是客户端真实发来的字节）。
func withModel(t *testing.T, raw []byte, model string) []byte {
	t.Helper()
	n, err := jsonv.Parse(append([]byte(nil), raw...))
	if err != nil {
		t.Fatal(err)
	}
	return n.SetKey("model", jsonv.NewString(model)).Encode(nil)
}

func median(ds []time.Duration) time.Duration {
	s := append([]time.Duration(nil), ds...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	return s[len(s)/2]
}

func maxOf(ds []time.Duration) time.Duration {
	m := time.Duration(0)
	for _, d := range ds {
		m = max(m, d)
	}
	return m
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

// TestOverheadWS 量 WebSocket 每个请求多出的开销（ROSETTA_PERF=1 才跑）：同样的 60 个抓包、同样的回复，经本机回环
// 发给假 Codex（fakecodex），一边 transport: http（一个 POST），一边 transport: websocket（每请求新建连接、握手、
// 预热一来一回、permessage-deflate），比客户端看到的总时间。差值就是 WebSocket 每请求的开销（本机，不含真实网络往返）。
func TestOverheadWS(t *testing.T) {
	if os.Getenv("ROSETTA_PERF") != "1" {
		t.Skip("ROSETTA_PERF=1 才跑")
	}
	caps := loadCaptures(t)
	passes := 5
	reply := fakecodex.Stream("resp_p", fakecodex.ReasoningItem("rs_p", summary, "enc-p"),
		fakecodex.MessageItem("msg_p", say), fakecodex.CallItem("fc_p", "call_p", "Read", args))
	res := map[string]time.Duration{}
	for round := range 3 { // 两边交替跑，每轮先后对调
		order := []string{"http", "websocket"}
		if round%2 == 1 {
			order[0], order[1] = order[1], order[0]
		}
		for _, tr := range order {
			e := newEnv(t, envOpt{accounts: []string{"cx01"}, options: "transport: " + tr})
			var per []time.Duration
			for _, c := range caps {
				body := withModel(t, c.Raw, "claude-opus-4-5")
				var runs []time.Duration
				for p := 0; p <= passes; p++ {
					e.fc.Push(reply)
					t0 := time.Now()
					r := e.post(body)
					d := time.Since(t0)
					if r.Status != http.StatusOK {
						t.Fatalf("%s %s：%d %s", tr, c.Name, r.Status, short(r.Body))
					}
					if p > 0 {
						runs = append(runs, d)
					}
				}
				per = append(per, median(runs))
			}
			if m := median(per); res[tr] == 0 || m < res[tr] {
				res[tr] = m
			}
		}
	}
	t.Logf("本机回环、%d 个抓包的中位数（3 轮取最好）：HTTP %.2f 毫秒，WebSocket %.2f 毫秒，WebSocket 每请求多 %.2f 毫秒",
		len(caps), ms(res["http"]), ms(res["websocket"]), ms(res["websocket"]-res["http"]))
}
