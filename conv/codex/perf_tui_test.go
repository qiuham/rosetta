package codex_test

import (
	"bytes"
	"net/http"
	"os"
	"testing"
	"time"

	"rosetta/conv/codex"
	"rosetta/sdk/testkit"
)

// TestTUIPerf 量交互式比 codex exec 省多少（ROSETTA_PERF=1 才跑）：真实的交互式 Claude Code（指向本机，样本 tui-local）
// 三个主请求 L003、L004、L005 经网关发到本机 TLS 假上游（同 TestOfficialTUILocal）。比第 2、3 个请求：
//   - 交互式：同一条连接、只发增量；
//   - exec（客户端去掉 billing 块）：每个请求新建连接（TCP、TLS、升级）、预热、发完整历史。
//
// 报两样：网关发给上游的消息字节（解压后，不算握手）和客户端从发出到收完回复的时间（每种跑 passes 遍取中位数）。
func TestTUIPerf(t *testing.T) {
	if os.Getenv("ROSETTA_PERF") != "1" {
		t.Skip("ROSETTA_PERF=1 才跑")
	}
	l3, l4, l5 := ccLocal(t, "L003"), ccLocal(t, "L004"), ccLocal(t, "L005")
	tt := tuiSample(t, "tui-unset", "two-turn")
	server := [][][]byte{wsReply([]byte(`"generate":false`)), ccReply(t, l4, "resp_l003"), ccReply(t, l5, "resp_l004"),
		ccReply(t, l5, "resp_l005")}
	o := codex.Defaults()
	o.ModelMap = map[string]string{"claude-*": "gpt-6.2-sol"}
	const passes = 30
	type result struct {
		bytes [3]int
		times [3][]time.Duration
	}
	run := func(tui bool) result {
		var res result
		for range passes {
			r := runner(tt.off, true, &o)
			r.Keep = true
			r.WSReply = replayer(server)
			h := http.Header{"X-Claude-Code-Session-Id": {"tui-local-session-1"}}
			for i, b := range [][]byte{l3, l4, l5} {
				if !tui {
					b = withoutBilling(t, b)
				}
				t0 := time.Now()
				w, st, _ := r.Send(t, "POST /v1/messages", h, b)
				d := time.Since(t0)
				if st != 200 {
					t.Fatalf("客户端收到 %d", st)
				}
				res.times[i] = append(res.times[i], d)
				res.bytes[i] = frameBytes(w)
			}
			r.Close()
		}
		return res
	}
	// 交替跑两遍，取各自更快的那遍。
	var best [2]result
	for round := range 2 {
		for _, tui := range []bool{round == 0, round != 0} {
			k := 0
			if tui {
				k = 1
			}
			res := run(tui)
			if best[k].times[0] == nil || med(res.times[1]) < med(best[k].times[1]) {
				best[k] = res
			}
		}
	}
	for i, name := range []string{"L003（第 1 轮）", "L004（第 2 轮）", "L005（工具结果）"} {
		e, u := best[0], best[1]
		t.Logf("%s：发给上游 exec %d 字节、交互式 %d 字节（省 %.1f%%）；时间中位数 exec %.2f 毫秒、交互式 %.2f 毫秒",
			name, e.bytes[i], u.bytes[i], 100*(1-float64(u.bytes[i])/float64(e.bytes[i])), msOf(med(e.times[i])), msOf(med(u.times[i])))
	}
}

func frameBytes(w *testkit.Wire) int {
	n := 0
	for _, f := range w.Frames {
		n += len(f)
	}
	return n
}

func msOf(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

// withoutBilling 把交互式 Claude Code 的请求改成 claude -p 的（billing 块的 cc_entrypoint 换成 sdk-cli）：网关照 codex exec 发。
func withoutBilling(t *testing.T, b []byte) []byte {
	t.Helper()
	out := bytes.Replace(b, []byte(" cc_entrypoint=cli;"), []byte(" cc_entrypoint=sdk-cli;"), 1)
	if bytes.Equal(out, b) {
		t.Fatal("请求里没有 cc_entrypoint=cli")
	}
	return out
}
