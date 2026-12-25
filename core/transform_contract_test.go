package core

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type contractEntry struct{ decodes *atomic.Int32 }

func (contractEntry) Format() string                { return "e" }
func (contractEntry) Inspect(*Req) (Inspect, error) { return Inspect{ClientStream: true}, nil }
func (e contractEntry) Decode(*Req) (*int, error) {
	if e.decodes != nil {
		e.decodes.Add(1)
	}
	v := 7
	return &v, nil
}
func (contractEntry) Writer(Inspect) ClientWriter[int] { return contractWriter{} }

type contractWriter struct{ lineWriter }

func (contractWriter) WriteRaw(o Out, ev RawEvent) error { return o.Write(ev.Frame) }

type contractUp struct {
	callRequest bool
	headRaw     bool
	emitRaw     bool
	emitEvents  bool
	seen        atomic.Int32
	once        bool
}

func (u *contractUp) Format() string           { return "x" }
func (u *contractUp) Once(string, string) bool { return u.once }
func (u *contractUp) Build(in Input[int], a *Attempt) (*OutRequest, UpstreamReader[int], error) {
	if u.callRequest {
		v, err := in.Request()
		if err != nil {
			return nil, nil, err
		}
		u.seen.Store(int32(*v))
	}
	return &OutRequest{Transport: TransportHTTP, Method: "POST", Path: "/",
			Header: Header{{Name: "authorization", Slot: SlotRequired}}, Body: []byte("{}")},
		&contractReader{raw: u.headRaw, emitRaw: u.emitRaw, emitEvents: u.emitEvents}, nil
}

type contractReader struct {
	raw, emitRaw, emitEvents bool
}

func (r *contractReader) ReadHead(int, Header) Head {
	return Head{Framer: WholeBody, Raw: r.raw}
}
func (r *contractReader) Feed(ev RawEvent, out *Step[int]) {
	if r.emitRaw {
		out.Raw = append(out.Raw, ev)
	}
	if r.emitEvents {
		out.Events = append(out.Events, 1)
	}
	out.Flush, out.Done = true, true
}
func (r *contractReader) Finish(*Step[int]) bool { return true }
func (r *contractReader) Classify(e *ErrReply) Verdict {
	return Verdict{Signal: Signal{Then: RetrySame, Times: 2, EjectUntil: time.Now().Add(time.Hour)},
		Failure: Failure{Status: e.Status, Code: CodeAPI, Message: "x"}}
}

func contractServer(t *testing.T, entry Client[int, int], up Upstream[int, int], reply func(w http.ResponseWriter), nodes ...Node) *httptest.Server {
	t.Helper()
	upSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { reply(w) }))
	t.Cleanup(upSrv.Close)
	for i := range nodes {
		if nodes[i].Endpoint.BaseURL == "" {
			nodes[i].Endpoint.BaseURL = upSrv.URL + "/" + nodes[i].ID
		}
		nodes[i].Pool, nodes[i].Converter, nodes[i].Weight = "p", "conv", 1
	}
	s := New(Config[int, int]{Clients: map[string]Client[int, int]{"POST /x": entry},
		Upstreams: map[string]Upstream[int, int]{"conv": up}, Callers: anyCaller{}, Credentials: tokenCreds{}, Reporter: &ejectLog{}})
	if err := s.Apply(&Snapshot{Pools: []Pool{{Name: "p", Retry: RetryPolicy{MaxAttempts: 4, MaxWait: time.Millisecond}}},
		Entries: entriesFor("POST /x"), Routes: []Route{{EntryPath: "POST /x", Pool: "p"}}, Nodes: nodes}); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(s.CloseIdle)
	return ts
}

func postContract(t *testing.T, ts *httptest.Server) (int, string) {
	t.Helper()
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, ts.URL+"/x", strings.NewReader("{}"))
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

func TestLazyInputAndHeadRawContract(t *testing.T) {
	okReply := func(w http.ResponseWriter) { _, _ = w.Write([]byte("ok")) }
	t.Run("原文路径不 Decode", func(t *testing.T) {
		var dec atomic.Int32
		up := &contractUp{emitRaw: true, headRaw: true}
		ts := contractServer(t, contractEntry{decodes: &dec}, up, okReply, Node{ID: "n1"})
		st, body := postContract(t, ts)
		if st != 200 || body != "ok" || dec.Load() != 0 {
			t.Fatalf("状态 %d 体 %q Decode %d", st, body, dec.Load())
		}
		if up.seen.Load() != 0 {
			t.Fatalf("Build 不该 Request：%d", up.seen.Load())
		}
	})
	t.Run("跨尝试 Request 只解码一次", func(t *testing.T) {
		var dec atomic.Int32
		up := &contractUp{callRequest: true, emitEvents: true}
		n := 0
		ts := contractServer(t, contractEntry{decodes: &dec}, up, func(w http.ResponseWriter) {
			n++
			if n == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"error":{"message":"x"}}`))
				return
			}
			_, _ = w.Write([]byte("ok"))
		}, Node{ID: "n1"}, Node{ID: "n2"})
		st, _ := postContract(t, ts)
		if st != 200 || dec.Load() != 1 || up.seen.Load() != 7 {
			t.Fatalf("状态 %d Decode %d seen %d", st, dec.Load(), up.seen.Load())
		}
	})
	t.Run("Head.Raw 与载荷混用报转换器错", func(t *testing.T) {
		up := &contractUp{headRaw: true, emitEvents: true}
		ts := contractServer(t, contractEntry{}, up, okReply, Node{ID: "n1"})
		st, body := postContract(t, ts)
		if st != http.StatusInternalServerError || !strings.Contains(body, "转换器违规") {
			t.Fatalf("状态 %d 体 %q", st, body)
		}
	})
	t.Run("Once 不重试不摘除", func(t *testing.T) {
		rep := &ejectLog{}
		up := &contractUp{once: true, emitEvents: true}
		upSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":{"message":"x"}}`))
		}))
		defer upSrv.Close()
		s := New(Config[int, int]{Clients: map[string]Client[int, int]{"POST /x": contractEntry{}},
			Upstreams: map[string]Upstream[int, int]{"conv": up}, Callers: anyCaller{}, Credentials: tokenCreds{}, Reporter: rep})
		if err := s.Apply(&Snapshot{Pools: []Pool{{Name: "p", Retry: RetryPolicy{MaxAttempts: 4}}},
			Entries: entriesFor("POST /x"), Routes: []Route{{EntryPath: "POST /x", Pool: "p"}},
			Nodes: []Node{{ID: "n1", Pool: "p", Converter: "conv", Weight: 1, Endpoint: Endpoint{BaseURL: upSrv.URL}},
				{ID: "n2", Pool: "p", Converter: "conv", Weight: 1, Endpoint: Endpoint{BaseURL: upSrv.URL}}}}); err != nil {
			t.Fatal(err)
		}
		ts := httptest.NewServer(s.Handler())
		defer ts.Close()
		defer s.CloseIdle()
		st, _ := postContract(t, ts)
		rep.mu.Lock()
		defer rep.mu.Unlock()
		if st != http.StatusServiceUnavailable || len(rep.recs) != 1 || rep.recs[0].Attempts != 1 || len(rep.nodes) != 0 {
			t.Fatalf("状态 %d 记录 %+v 摘除 %v", st, rep.recs, rep.nodes)
		}
	})
}
