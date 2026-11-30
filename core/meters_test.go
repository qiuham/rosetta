package core

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"rosetta/sdk/testkit/perfcap"
)

// meterUp 是假上游转换器：读者每个事件交 n 个 PerRequest 计量（替换），例：转换器交的 4 个 token 数。
type meterUp struct{ n int }

func (meterUp) Format() string                 { return "m" }
func (meterUp) Mode(string, string, bool) Mode { return Mode{} }
func (u meterUp) Build(Input[int], *Attempt) (*OutRequest, UpstreamReader[int], error) {
	return &OutRequest{Transport: TransportHTTP, Method: "POST", Path: "/up", Header: Header{{Name: "authorization", Slot: SlotRequired}},
		Body: []byte("{}")}, &meterReader{n: u.n}, nil
}

var meterNames = [...]string{"tokens.input", "tokens.cache_read", "tokens.cache_write", "tokens.output"}

type meterReader struct {
	nodeReader
	n, fed int
}

func (r *meterReader) Feed(ev RawEvent, out *Step[int]) {
	r.nodeReader.Feed(ev, out)
	r.fed++
	for i := range r.n {
		out.Meter = append(out.Meter, Meter{Name: meterNames[i], Value: int64(r.fed*10 + i), Scope: PerRequest})
	}
}

// memUp 是内存里的假上游：回固定的几行。
type memUp struct{}

func (memUp) RoundTrip(r *http.Request) (*http.Response, error) {
	_, _ = io.Copy(io.Discard, r.Body)
	_ = r.Body.Close()
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader([]byte("a\nb\n"))), Request: r}, nil
}

func meterServer(t *testing.T, n int, rep Reporter) http.Handler {
	t.Helper()
	s := New(Config[int, int]{Clients: map[string]Client[int, int]{"POST /x": lineEntry{}},
		Upstreams: map[string]Upstream[int, int]{"conv": meterUp{n: n}}, Callers: anyCaller{}, Credentials: tokenCreds{}, Reporter: rep,
		HTTPClient: func(Endpoint) *http.Client { return &http.Client{Transport: memUp{}} }})
	if err := s.Apply(&Snapshot{Pools: []Pool{{Name: "p", Retry: RetryPolicy{MaxAttempts: 1}}}, Entries: entriesFor("POST /x"), Routes: []Route{{EntryPath: "POST /x", Pool: "p"}},
		Nodes: []Node{{ID: "a", Pool: "p", Converter: "conv", Weight: 1, Endpoint: Endpoint{BaseURL: "http://up.invalid"}}}}); err != nil {
		t.Fatal(err)
	}
	return s.Handler()
}

func postMem(h http.Handler) int {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/x", strings.NewReader("{}")))
	return rec.Code
}

// 读者交的 PerRequest 计量（替换）进请求记录，后一个事件的盖前一个的。
func TestRecordMeters(t *testing.T) {
	rep := &ejectLog{}
	if st := postMem(meterServer(t, 4, rep)); st != 200 {
		t.Fatal(st)
	}
	rep.mu.Lock()
	defer rep.mu.Unlock()
	if len(rep.recs) != 1 {
		t.Fatalf("请求记录：%d 条", len(rep.recs))
	}
	got := fmt.Sprint(rep.recs[0].Meters)
	if want := "[{tokens.input 20 false 1} {tokens.cache_read 21 false 1} {tokens.cache_write 22 false 1} {tokens.output 23 false 1}]"; got != want {
		t.Fatalf("请求记录的计量：\n得到 %s\n要   %s", got, want)
	}
}

// 读者交 4 个计量不多分配：和不交计量时，每个请求的分配次数一样（Step.Meter、请求的计量都先用结构里的小数组）。
func TestRecordMetersAllocs(t *testing.T) {
	if perfcap.Race {
		t.Skip("-race 下分配次数不准")
	}
	count := func(n int) float64 {
		h := meterServer(t, n, &ejectLog{})
		return testing.AllocsPerRun(200, func() { postMem(h) })
	}
	with, without := count(4), count(0)
	if with > without {
		t.Fatalf("交 4 个计量时分配 %.0f 次，不交时 %.0f 次：要一样", with, without)
	}
}
