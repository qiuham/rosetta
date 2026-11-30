package anthropic_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"testing"
	"time"

	"rosetta/conv/anthropic"
	"rosetta/core"
	"rosetta/core/coretest"
	"rosetta/sdk/format/claude"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/testkit/perfcap"
)

// TestPipelinePerf 量 anthropic-sub 的完整管道（Claude 入口）：客户端 → 核心 → anthropic-sub → 内存里的假上游（回一段排好的
// SSE）→ 回复直通写回。不走网络、不带 TLS 档案（档案关掉，用标准库的 http.Client 接内存传输），量 Handler 的总耗时：
// 60 个真实抓包每个跑 ROSETTA_PERF_PASSES 遍（默认 5）取中位数，报中位数的中位数和最大值。ROSETTA_PERF=1 才跑。
// 第 2 步拿它对 step2-tlsopt 交替跑（同一个文件放进两边的源码）。
func TestPipelinePerf(t *testing.T) {
	if os.Getenv("ROSETTA_PERF") != "1" {
		t.Skip("ROSETTA_PERF=1 才跑")
	}
	o := anthropic.SubDefaults()
	o.TLS = nil
	s := core.New(core.Config[ir.Request, ir.Event]{
		Clients:   map[string]core.Client[ir.Request, ir.Event]{"POST /v1/messages": claude.Client{}},
		Upstreams: map[string]core.Upstream[ir.Request, ir.Event]{"sub": anthropic.Sub{}},
		Callers:   perfCallers{}, Credentials: perfCreds{}, Reporter: perfQuiet{},
		HTTPClient: func(core.Endpoint) *http.Client { return &http.Client{Transport: memRT{}} },
	})
	snap := &core.Snapshot{Version: 1, Pools: []core.Pool{{Name: "p", Retry: core.RetryPolicy{MaxAttempts: 1}}},
		Entries: coretest.EntriesFor("POST /v1/messages"),
		Routes:  []core.Route{{EntryPath: "POST /v1/messages", Pool: "p"}},
		Nodes:   []core.Node{{ID: "cc01", Pool: "p", Converter: "sub", Weight: 1, Opts: &o, Endpoint: core.Endpoint{BaseURL: "http://up.invalid"}}}}
	if err := s.Apply(snap); err != nil {
		t.Fatal(err)
	}
	h := s.Handler()
	caps := perfcap.Load(t)
	passes := 5
	var meds []time.Duration
	for _, c := range caps {
		var runs []time.Duration
		for p := 0; p <= passes; p++ {
			req := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(c.Body))
			req.Header.Set("User-Agent", "claude-cli/2.1.331 (external, cli)")
			req.Header.Set("X-Claude-Code-Session-Id", "9444afb1-dd56-4887-aa90-e08b351b6da6")
			req.Header.Set("Anthropic-Beta", "claude-code-20250219,oauth-2025-04-20,interleaved-thinking-2025-05-14")
			rec := httptest.NewRecorder()
			t0 := time.Now()
			h.ServeHTTP(rec, req)
			if d := time.Since(t0); p > 0 {
				runs = append(runs, d)
			}
			if rec.Code != 200 {
				t.Fatalf("%s：%d %.200s", c.Name, rec.Code, rec.Body.Bytes())
			}
		}
		sort.Slice(runs, func(i, j int) bool { return runs[i] < runs[j] })
		meds = append(meds, runs[len(runs)/2])
	}
	sort.Slice(meds, func(i, j int) bool { return meds[i] < meds[j] })
	t.Logf("完整管道（Claude 入口，anthropic-sub）：%d 个抓包，中位数 %.3f 毫秒，最大 %.3f 毫秒", len(meds),
		float64(meds[len(meds)/2].Microseconds())/1e3, float64(meds[len(meds)-1].Microseconds())/1e3)
}

const perfSSE = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_p\",\"model\":\"claude-opus-5-5\",\"usage\":{\"input_tokens\":1}}}\n\n" +
	"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
	"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"391\"}}\n\n" +
	"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
	"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":2}}\n\n" +
	"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"

// memRT 是内存里的假上游：读完请求体，回 perfSSE。
type memRT struct{}

func (memRT) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Body != nil {
		_, _ = io.Copy(io.Discard, r.Body)
		_ = r.Body.Close()
	}
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}, "Request-Id": {"req_p"}},
		Body: io.NopCloser(bytes.NewReader([]byte(perfSSE))), Request: r}, nil
}

type perfCallers struct{}

func (perfCallers) Lookup(*http.Request, *core.Entry) (core.Caller, *core.Failure) {
	return core.Caller{Name: "perf"}, nil
}

type perfCreds struct{}

func (perfCreds) Get(context.Context, string, uint64) (core.Credential, error) {
	return core.Credential{Version: 1, Header: core.Header{{Name: "Authorization", Value: "Bearer t"}}}, nil
}
func (perfCreds) Invalid(context.Context, string, uint64, uint64) core.InvalidResult {
	return core.InvalidResult{Kind: core.NoRefresh}
}

type perfQuiet struct{}

func (perfQuiet) Eject(string, uint64, time.Time, string) {}
func (perfQuiet) Meter(string, uint64, []core.Meter)      {}
func (perfQuiet) Record(core.Record)                      {}
func (perfQuiet) Log(int, string, ...any)                 {}
