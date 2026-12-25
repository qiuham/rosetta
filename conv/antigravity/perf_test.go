package antigravity_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"sort"
	"testing"
	"time"

	"rosetta/conv/antigravity"
	"rosetta/core"
	"rosetta/core/coretest"
	"rosetta/sdk/format/claude"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/testkit/perfcap"
)

// 性能（设计稿第十节）：ROSETTA_PERF=1 才跑。第 2 步拿同一个文件放进 main 和本分支的源码交替跑。
//   - TestBuildPerf：纯转换。60 个真实抓包（Claude Code 发给 rosetta 的请求体）解码成中间值，量 Build；每个抓包的中位数，
//     报中位数的中位数、最大值、一遍的分配字节、请求体大小的中位数。
//   - TestPipelinePerf：完整管道。客户端 → 核心 → antigravity → 内存里的假上游（回一段排好的 SSE）→ 回复转换写回，
//     量 Handler 的总耗时（不走网络、不带 TLS 档案）。
// 官方原文的资源：环境变量 ROSETTA_AGY_PROMPT 指的文件（照 scripts/agy-prompt.py 生成的真大小），没有时用一段合成的。
// main 上的选项没有资源，接口断言不成立就不交。

const perfPromptName = "agy/1.5.18/prompt.json"

const perfSyntheticPrompt = `{"system":"synthetic {{workspace}} {{home}} {{conversation_id}}","metadata":"T {{time}}","settings_change":"M {{model}}",` +
	`"system_message":"R {{timestamp}}","title":"title","workspace":"/home/user/project","home":"/home/user"}`

func perfOpts(t *testing.T) *antigravity.Options {
	t.Helper()
	o := antigravity.Defaults()
	if v, ok := any(&o).(interface{ Validate() error }); ok {
		if err := v.Validate(); err != nil {
			t.Fatal(err)
		}
	}
	p := []byte(perfSyntheticPrompt)
	if f := os.Getenv("ROSETTA_AGY_PROMPT"); f != "" {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		p = b
	}
	if r, ok := any(&o).(interface {
		SetResources(map[string][]byte) error
	}); ok {
		if err := r.SetResources(map[string][]byte{perfPromptName: p}); err != nil {
			t.Fatal(err)
		}
	}
	o.TLS = nil
	return &o
}

func TestBuildPerf(t *testing.T) {
	if os.Getenv("ROSETTA_PERF") != "1" {
		t.Skip("ROSETTA_PERF=1 才跑")
	}
	o := perfOpts(t)
	var mids []*ir.Request
	for _, c := range perfcap.Load(t) {
		r, err := claude.Client{}.Decode(&core.Req{Body: c.Body})
		if err != nil {
			t.Fatal(err)
		}
		mids = append(mids, r)
	}
	at := time.Unix(1795491000, 0)
	a := &core.Attempt{Node: "ag01", NodeAttrs: core.Attrs{antigravity.AttrProject: "aicode-consumers"}, Opts: o, ClientFormat: "claude",
		Caller: "k1", StickyKey: "0123456789abcdef", N: 1, RequestID: "req0123456789abc", Start: at, Now: at}
	per := make([]time.Duration, len(mids))
	sizes := make([]int, len(mids))
	for i := range mids {
		var runs []time.Duration
		for p := 0; p <= 20; p++ {
			t0 := time.Now()
			out, _, err := antigravity.Converter{}.Build(core.MidInput[ir.Request](nil, mids[i]), a)
			if d := time.Since(t0); p > 0 {
				runs = append(runs, d)
			}
			if err != nil {
				t.Fatal(err)
			}
			sizes[i] = len(out.Body)
		}
		sort.Slice(runs, func(x, y int) bool { return runs[x] < runs[y] })
		per[i] = runs[len(runs)/2]
	}
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	before := ms.TotalAlloc
	for i := range mids {
		_, _, _ = antigravity.Converter{}.Build(core.MidInput[ir.Request](nil, mids[i]), a)
	}
	runtime.ReadMemStats(&ms)
	sort.Slice(per, func(x, y int) bool { return per[x] < per[y] })
	sort.Ints(sizes)
	t.Logf("纯转换（Claude 入口的上游一半）：%d 个抓包，中位数 %.1f 微秒，最大 %.1f 微秒，一遍分配 %.1f MB，请求体中位数 %d 字节",
		len(per), float64(per[len(per)/2].Nanoseconds())/1e3, float64(per[len(per)-1].Nanoseconds())/1e3,
		float64(ms.TotalAlloc-before)/1e6, sizes[len(sizes)/2])
}

func TestPipelinePerf(t *testing.T) {
	if os.Getenv("ROSETTA_PERF") != "1" {
		t.Skip("ROSETTA_PERF=1 才跑")
	}
	o := perfOpts(t)
	s := core.New(core.Config[ir.Request, ir.Event]{
		Clients:   map[string]core.Client[ir.Request, ir.Event]{"POST /v1/messages": claude.Client{}},
		Upstreams: map[string]core.Upstream[ir.Request, ir.Event]{"ag": antigravity.Converter{}},
		Callers:   perfCallers{}, Credentials: perfCreds{}, Reporter: perfQuiet{},
		HTTPClient: func(core.Endpoint) *http.Client { return &http.Client{Transport: memRT{}} },
	})
	snap := &core.Snapshot{Version: 1, Pools: []core.Pool{{Name: "p", Retry: core.RetryPolicy{MaxAttempts: 1}}},
		Entries: coretest.EntriesFor("POST /v1/messages"),
		Routes:  []core.Route{{EntryPath: "POST /v1/messages", Pool: "p"}},
		Nodes: []core.Node{{ID: "ag01", Pool: "p", Converter: "ag", Weight: 1, Opts: o, Endpoint: core.Endpoint{BaseURL: "http://up.invalid"},
			Attrs: core.Attrs{antigravity.AttrProject: "aicode-consumers"}}}}
	if err := s.Apply(snap); err != nil {
		t.Fatal(err)
	}
	h := s.Handler()
	var meds []time.Duration
	for _, c := range perfcap.Load(t) {
		var runs []time.Duration
		for p := 0; p <= 5; p++ {
			req := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(c.Body))
			req.Header.Set("X-Claude-Code-Session-Id", "9444afb1-dd56-4887-aa90-e08b351b6da6")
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
	t.Logf("完整管道（Claude 入口，antigravity）：%d 个抓包，中位数 %.3f 毫秒，最大 %.3f 毫秒", len(meds),
		float64(meds[len(meds)/2].Microseconds())/1e3, float64(meds[len(meds)-1].Microseconds())/1e3)
}

const perfSSE = "data: {\"response\":{\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"391\"}]}}],\"responseId\":\"r1\"}}\n\n" +
	"data: {\"response\":{\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"\",\"thoughtSignature\":\"c2ln\"}]},\"finishReason\":\"STOP\"}]," +
	"\"usageMetadata\":{\"promptTokenCount\":5,\"candidatesTokenCount\":1},\"responseId\":\"r1\"}}\n\n"

// memRT 是内存里的假上游：读完请求体，回 perfSSE。
type memRT struct{}

func (memRT) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Body != nil {
		_, _ = io.Copy(io.Discard, r.Body)
		_ = r.Body.Close()
	}
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}},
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
