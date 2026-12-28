package core

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"rosetta/sdk/sse"
)

type ftEntry struct{ stream bool }

func (ftEntry) Format() string                   { return "x" }
func (e ftEntry) Inspect(*Req) (Inspect, error)  { return Inspect{ClientStream: e.stream}, nil }
func (ftEntry) Decode(*Req) (*int, error)        { v := 1; return &v, nil }
func (ftEntry) Writer(Inspect) ClientWriter[int] { return lineWriter{} }

type ftReader struct {
	now, base *atomic.Int64
	oneFrame  bool
	n         int
}

func (r *ftReader) ReadHead(int, Header) Head { return Head{Framer: sse.Framer} }
func (r *ftReader) Feed(_ RawEvent, out *Step[int]) {
	r.n++
	if r.oneFrame {
		r.now.Store(r.base.Load() + int64(250*time.Millisecond))
		out.Content, out.Flush, out.Done = true, true, true
		out.Events = append(out.Events, 1)
		return
	}
	if r.n == 1 { // 有语义输出但还不能写出（Chat 工具调用攒着）
		r.now.Store(r.base.Load() + int64(120*time.Millisecond))
		out.Content = true
		return
	}
	r.now.Store(r.base.Load() + int64(300*time.Millisecond))
	out.Flush, out.Done = true, true
	out.Events = append(out.Events, 2)
}
func (*ftReader) Finish(*Step[int]) bool { return true }
func (*ftReader) Classify(e *ErrReply) Verdict {
	return Verdict{Failure: Failure{Status: e.Status}}
}

type ftUp struct {
	now, base *atomic.Int64
	oneFrame  bool
}

func (ftUp) Format() string { return "x" }
func (u ftUp) Build(Input[int], *Attempt) (*OutRequest, UpstreamReader[int], error) {
	return &OutRequest{Transport: TransportHTTP, Method: "POST", Path: "/",
			Header: Header{{Name: "authorization", Slot: SlotRequired}}, Body: []byte("{}")},
		&ftReader{now: u.now, base: u.base, oneFrame: u.oneFrame}, nil
}

func ftServer(t *testing.T, stream, oneFrame bool, frames int) (*httptest.Server, *ejectLog) {
	t.Helper()
	var base, now atomic.Int64
	base.Store(time.Date(2026, 11, 20, 2, 30, 0, 0, time.UTC).UnixNano())
	now.Store(base.Load())
	upSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for range frames {
			_, _ = w.Write([]byte("data: x\n\n"))
		}
	}))
	t.Cleanup(upSrv.Close)
	rep := &ejectLog{}
	s := New(Config[int, int]{Clients: map[string]Client[int, int]{"POST /x": ftEntry{stream: stream}},
		Upstreams: map[string]Upstream[int, int]{"conv": ftUp{now: &now, base: &base, oneFrame: oneFrame}},
		Callers:   anyCaller{}, Credentials: tokenCreds{}, Reporter: rep, Now: func() time.Time { return time.Unix(0, now.Load()) }})
	if err := s.Apply(&Snapshot{Pools: []Pool{{Name: "p", Retry: RetryPolicy{MaxAttempts: 1}}},
		Entries: entriesFor("POST /x"), Routes: []Route{{EntryPath: "POST /x", Pool: "p"}},
		Nodes: []Node{{ID: "n1", Pool: "p", Converter: "conv", Weight: 1, Endpoint: Endpoint{BaseURL: upSrv.URL}}}}); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(s.CloseIdle)
	return ts, rep
}

func TestFirstToken(t *testing.T) {
	t.Run("流式成功记首字", func(t *testing.T) {
		ts, rep := ftServer(t, true, true, 1)
		if st, body := postContract(t, ts); st != 200 {
			t.Fatalf("状态 %d 体 %s", st, body)
		}
		if len(rep.recs) != 1 || rep.recs[0].FirstTokenMS == nil || *rep.recs[0].FirstTokenMS != 250 {
			t.Fatalf("记录：%+v", rep.recs)
		}
	})
	t.Run("非流式不记", func(t *testing.T) {
		ts, rep := ftServer(t, false, true, 1)
		if st, body := postContract(t, ts); st != 200 {
			t.Fatalf("状态 %d 体 %s", st, body)
		}
		if len(rep.recs) != 1 || rep.recs[0].FirstTokenMS != nil {
			t.Fatalf("记录：%+v", rep.recs)
		}
	})
	t.Run("有语义内容还不能写出时也记（Chat 工具调用）", func(t *testing.T) {
		ts, rep := ftServer(t, true, false, 2)
		if st, body := postContract(t, ts); st != 200 {
			t.Fatalf("状态 %d 体 %s", st, body)
		}
		if len(rep.recs) != 1 || rep.recs[0].FirstTokenMS == nil || *rep.recs[0].FirstTokenMS != 120 {
			t.Fatalf("记录：%+v", rep.recs)
		}
	})
}
