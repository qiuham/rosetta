package core

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// slowUp 的 Build 卡 d（模拟转换器死循环），或者 panic。
type slowUp struct {
	d     time.Duration
	panic bool
}

func (slowUp) Format() string { return "x" }
func (u slowUp) Build(Input[int], *Attempt) (*OutRequest, UpstreamReader[int], error) {
	if u.panic {
		panic("转换器出错")
	}
	time.Sleep(u.d)
	return nil, nil, errors.New("不发")
}

type okEntry struct{}

func (okEntry) Format() string                   { return "x" }
func (okEntry) Inspect(*Req) (Inspect, error)    { return Inspect{}, nil }
func (okEntry) Decode(*Req) (*int, error)        { v := 1; return &v, nil }
func (okEntry) Writer(Inspect) ClientWriter[int] { return failWriter{} }

type failWriter struct{}

func (failWriter) Head(Out, int, Header) error  { return nil }
func (failWriter) Write(Out, []int) error       { return nil }
func (failWriter) WriteRaw(Out, RawEvent) error { return nil }
func (failWriter) Fail(o Out, f Failure) error {
	o.Head(f.Status, nil)
	return o.Write([]byte(f.Message))
}
func (failWriter) StreamError(Out, Failure) error { return nil }
func (failWriter) Finish(Out) error               { return nil }

type anyCaller struct{}

func (anyCaller) Lookup(*http.Request, *Entry) (Caller, *Failure) { return Caller{Name: "c"}, nil }

type emptyCreds struct{}

func (emptyCreds) Get(context.Context, string, uint64) (Credential, error) { return Credential{}, nil }
func (emptyCreds) Invalid(context.Context, string, uint64, uint64) InvalidResult {
	return InvalidResult{Kind: NoRefresh}
}

func guardServer(t *testing.T, up Upstream[int, int], stuck func(string, time.Duration)) *httptest.Server {
	s := New(Config[int, int]{Clients: map[string]Client[int, int]{"POST /x": okEntry{}},
		Upstreams: map[string]Upstream[int, int]{"conv": up}, Callers: anyCaller{}, Credentials: emptyCreds{},
		Stuck: stuck, ConverterLimit: 300 * time.Millisecond})
	if err := s.Apply(&Snapshot{Pools: []Pool{{Name: "p", Retry: RetryPolicy{MaxAttempts: 1}}},
		Nodes:   []Node{{ID: "a", Pool: "p", Converter: "conv", Weight: 1, Endpoint: Endpoint{BaseURL: "http://127.0.0.1:1"}}},
		Entries: entriesFor("POST /x"), Routes: []Route{{EntryPath: "POST /x", Pool: "p"}}}); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	return ts
}

// 一个请求在转换器里超过上限：看门狗只报一次（业务包报主进程“工作进程卡死”）。
func TestGuardReportsStuck(t *testing.T) {
	var n atomic.Int32
	var id atomic.Value
	ts := guardServer(t, slowUp{d: 900 * time.Millisecond}, func(req string, d time.Duration) {
		n.Add(1)
		id.Store(req)
		if d < 300*time.Millisecond {
			t.Errorf("报早了：%v", d)
		}
	})
	res, err := http.Post(ts.URL+"/x", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if n.Load() != 1 || id.Load() == "" {
		t.Fatalf("要报 1 次，报了 %d 次", n.Load())
	}
}

// 在转换器里不超过上限的不报。
func TestGuardQuiet(t *testing.T) {
	var n atomic.Int32
	ts := guardServer(t, slowUp{d: 50 * time.Millisecond}, func(string, time.Duration) { n.Add(1) })
	res, err := http.Post(ts.URL+"/x", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	time.Sleep(500 * time.Millisecond)
	if n.Load() != 0 {
		t.Fatalf("不该报：%d", n.Load())
	}
}

// 转换器 panic：本请求回 500，进程不退，下一个请求照常。
func TestPanicReturns500(t *testing.T) {
	ts := guardServer(t, slowUp{panic: true}, func(string, time.Duration) {})
	for range 2 {
		res, err := http.Post(ts.URL+"/x", "application/json", strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != http.StatusInternalServerError {
			t.Fatalf("状态码 %d，要 500", res.StatusCode)
		}
	}
}

// 懒解析在 Build 内卡住：看门狗照样抓到（懒解码闭包不能再写 guard，外层 Build 的保护要留着）。
func TestGuardCoversLazyDecode(t *testing.T) {
	var n atomic.Int32
	entry := slowDecodeEntry{d: 700 * time.Millisecond}
	s := New(Config[int, int]{Clients: map[string]Client[int, int]{"POST /x": entry},
		Upstreams: map[string]Upstream[int, int]{"conv": &contractUp{callRequest: true, emitEvents: true}}, Callers: anyCaller{},
		Credentials: emptyCreds{}, Stuck: func(string, time.Duration) { n.Add(1) }, ConverterLimit: 200 * time.Millisecond})
	if err := s.Apply(&Snapshot{Pools: []Pool{{Name: "p", Retry: RetryPolicy{MaxAttempts: 1}}},
		Nodes:   []Node{{ID: "a", Pool: "p", Converter: "conv", Weight: 1, Endpoint: Endpoint{BaseURL: "http://127.0.0.1:1"}}},
		Entries: entriesFor("POST /x"), Routes: []Route{{EntryPath: "POST /x", Pool: "p"}}}); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	defer s.CloseIdle()
	res, err := http.Post(ts.URL+"/x", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if n.Load() != 1 {
		t.Fatalf("看门狗应报 1 次，报了 %d 次", n.Load())
	}
}

type slowDecodeEntry struct{ d time.Duration }

func (slowDecodeEntry) Format() string                { return "e" }
func (slowDecodeEntry) Inspect(*Req) (Inspect, error) { return Inspect{}, nil }
func (e slowDecodeEntry) Decode(*Req) (*int, error) {
	time.Sleep(e.d)
	v := 1
	return &v, nil
}
func (slowDecodeEntry) Writer(Inspect) ClientWriter[int] { return failWriter{} }
