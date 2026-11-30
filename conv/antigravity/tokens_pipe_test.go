package antigravity_test

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"rosetta/conv/antigravity"
	"rosetta/core"
	"rosetta/core/coretest"
	"rosetta/sdk/format/claude"
	"rosetta/sdk/llm/ir"
)

// tokenServer 是真的核心（Claude 入口，上游 antigravity），上游是内存里的假服务，回 sse。
func tokenServer(t *testing.T, rep core.Reporter, sse string) http.Handler {
	t.Helper()
	s := core.New(core.Config[ir.Request, ir.Event]{
		Clients:   map[string]core.Client[ir.Request, ir.Event]{"POST /v1/messages": claude.Client{}},
		Upstreams: map[string]core.Upstream[ir.Request, ir.Event]{"ag": antigravity.Converter{}},
		Callers:   perfCallers{}, Credentials: perfCreds{}, Reporter: rep,
		HTTPClient: func(core.Endpoint) *http.Client { return &http.Client{Transport: fixedRT(sse)} },
	})
	snap := &core.Snapshot{Version: 1, Pools: []core.Pool{{Name: "p", Retry: core.RetryPolicy{MaxAttempts: 1}}},
		Entries: coretest.EntriesFor("POST /v1/messages"),
		Routes:  []core.Route{{EntryPath: "POST /v1/messages", Pool: "p"}},
		Nodes: []core.Node{{ID: "ag01", Pool: "p", Converter: "ag", Weight: 1, Opts: perfOpts(t), Endpoint: core.Endpoint{BaseURL: "http://up.invalid"},
			Attrs: core.Attrs{antigravity.AttrProject: "aicode-consumers"}}}}
	if err := s.Apply(snap); err != nil {
		t.Fatal(err)
	}
	return s.Handler()
}

func tokenPost(h http.Handler, stream bool) *httptest.ResponseRecorder {
	body := fmt.Sprintf(`{"model":"claude-opus-5-5","max_tokens":100,"stream":%v,"messages":[{"role":"user","content":"hi"}]}`, stream)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body)))
	return rec
}

// 完整管道，客户端要非流式（上游 antigravity 一律流式，回 perfSSE）：核心把转换器交的 token 计量放进请求记录（core.Record.Meters）。
func TestTokenMetersInRecord(t *testing.T) {
	rep := &recordReporter{}
	rec := tokenPost(tokenServer(t, rep, perfSSE), false)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"input_tokens":5`) {
		t.Fatalf("回复：%d %s", rec.Code, rec.Body.String())
	}
	got := fmt.Sprint(rep.last().Meters)
	if want := fmt.Sprint((&ir.Usage{Input: 5, Output: 1}).AppendMeters(nil)); got != want {
		t.Fatalf("请求记录的计量：\n得到 %s\n要   %s", got, want)
	}
}

// fixedRT 是内存里的假上游：读完请求体，回这段 SSE。
type fixedRT string

func (s fixedRT) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Body != nil {
		_, _ = io.Copy(io.Discard, r.Body)
		_ = r.Body.Close()
	}
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}},
		Body: io.NopCloser(bytes.NewReader([]byte(s))), Request: r}, nil
}

type recordReporter struct {
	perfQuiet
	mu   sync.Mutex
	recs []core.Record
}

func (r *recordReporter) Record(rec core.Record) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.recs = append(r.recs, rec)
}

func (r *recordReporter) last() core.Record {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.recs) == 0 {
		return core.Record{}
	}
	return r.recs[len(r.recs)-1]
}
