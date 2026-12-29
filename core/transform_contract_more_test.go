package core

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

type badDecodeEntry struct{ decodes atomic.Int32 }

func (*badDecodeEntry) Format() string                { return "e" }
func (*badDecodeEntry) Inspect(*Req) (Inspect, error) { return Inspect{ClientStream: true}, nil }
func (e *badDecodeEntry) Decode(*Req) (*int, error) {
	e.decodes.Add(1)
	return nil, errors.New("bad request")
}
func (*badDecodeEntry) Writer(Inspect) ClientWriter[int] { return lineWriter{} }

func TestLazyDecodeError(t *testing.T) {
	var hits atomic.Int32
	up := &contractUp{callRequest: true, emitEvents: true}
	entry := &badDecodeEntry{}
	ts := contractServer(t, entry, up, func(w http.ResponseWriter) { hits.Add(1) }, Node{ID: "n1"}, Node{ID: "n2"})
	st, body := postContract(t, ts)
	if n := entry.decodes.Load(); n != 1 {
		t.Fatalf("Decode 调用 %d 次，要 1 次", n)
	}
	if st != http.StatusBadRequest || !strings.Contains(body, "bad request") || hits.Load() != 0 {
		t.Fatalf("状态 %d 体 %q 上游收到 %d", st, body, hits.Load())
	}
}

type retryOtherReader struct{ contractReader }

func (r *retryOtherReader) Classify(e *ErrReply) Verdict {
	return Verdict{Signal: Signal{Then: RetryOther, Reason: "other"}, Failure: Failure{Status: e.Status, Code: CodeAPI, Message: "x"}}
}

type switchUp2 struct{ requests atomic.Int32 }

func (u *switchUp2) Format() string { return "x" }
func (u *switchUp2) Build(in Input[int], a *Attempt) (*OutRequest, UpstreamReader[int], error) {
	req := &OutRequest{Transport: TransportHTTP, Method: "POST", Path: "/",
		Header: Header{{Name: "authorization", Slot: SlotRequired}}, Body: []byte("{}")}
	if a.N == 1 {
		if _, err := in.Request(); err != nil {
			return nil, nil, err
		}
		u.requests.Add(1)
		return req, &retryOtherReader{contractReader{emitEvents: true}}, nil
	}
	return req, &contractReader{raw: true, emitRaw: true}, nil
}

func TestCrossFormatThenRawKeepsRawPath2(t *testing.T) {
	var dec atomic.Int32
	up := &switchUp2{}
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
	st, body := postContract(t, ts)
	if st != 200 || body != "ok" || dec.Load() != 1 || up.requests.Load() != 1 {
		t.Fatalf("状态 %d 体 %q dec=%d req=%d", st, body, dec.Load(), up.requests.Load())
	}
}

func TestHeadRawReverseMix(t *testing.T) {
	up := &contractUp{headRaw: false, emitRaw: true}
	ts := contractServer(t, contractEntry{}, up, func(w http.ResponseWriter) { _, _ = w.Write([]byte("ok")) }, Node{ID: "n1"})
	st, body := postContract(t, ts)
	if st != http.StatusInternalServerError || !strings.Contains(body, "转换器违规") {
		t.Fatalf("状态 %d 体 %q", st, body)
	}
}

type mixReader struct{ calls int }

func (r *mixReader) ReadHead(int, Header) Head {
	return Head{Framer: func(rd io.Reader) FrameReader { return &lineFrames{r: bufio.NewReader(rd)} }}
}
func (r *mixReader) Feed(ev RawEvent, out *Step[int]) {
	r.calls++
	if r.calls == 1 {
		out.Events, out.Flush = append(out.Events, 1), true
		return
	}
	out.Raw = append(out.Raw, ev)
	out.Flush, out.Done = true, true
}
func (r *mixReader) Finish(*Step[int]) bool { return true }
func (r *mixReader) Classify(e *ErrReply) Verdict {
	return Verdict{Failure: Failure{Status: e.Status}}
}

type mixUp struct{}

func (mixUp) Format() string { return "x" }
func (mixUp) Build(Input[int], *Attempt) (*OutRequest, UpstreamReader[int], error) {
	return &OutRequest{Transport: TransportHTTP, Method: "POST", Path: "/",
		Header: Header{{Name: "authorization", Slot: SlotRequired}}, Body: []byte("{}")}, &mixReader{}, nil
}

func TestCommittedPayloadMixUsesStreamError(t *testing.T) {
	ts := contractServer(t, contractEntry{}, mixUp{}, func(w http.ResponseWriter) { _, _ = w.Write([]byte("a\nb\n")) }, Node{ID: "n1"})
	st, body := postContract(t, ts)
	if st != http.StatusOK || !strings.HasPrefix(body, "1\nERR 转换器违规") {
		t.Fatalf("状态 %d 体 %q", st, body)
	}
}

type failCreds struct{ gets atomic.Int32 }

func (c *failCreds) Get(context.Context, string, uint64) (Credential, error) {
	c.gets.Add(1)
	return Credential{}, errors.New("no credential")
}
func (*failCreds) Invalid(context.Context, string, uint64, uint64) InvalidResult {
	return InvalidResult{Kind: NoRefresh}
}

func TestOnceCredentialFailureNoRetryNoEject(t *testing.T) {
	rep := &ejectLog{}
	creds := &failCreds{}
	up := &contractUp{once: true, emitEvents: true}
	s := New(Config[int, int]{Clients: map[string]Client[int, int]{"POST /x": contractEntry{}},
		Upstreams: map[string]Upstream[int, int]{"conv": up}, Callers: anyCaller{}, Credentials: creds, Reporter: rep})
	if err := s.Apply(&Snapshot{Pools: []Pool{{Name: "p", Retry: RetryPolicy{MaxAttempts: 4}}},
		Entries: entriesFor("POST /x"), Routes: []Route{{EntryPath: "POST /x", Pool: "p"}},
		Nodes: []Node{{ID: "n1", Pool: "p", Converter: "conv", Endpoint: Endpoint{BaseURL: "http://127.0.0.1:1"}},
			{ID: "n2", Pool: "p", Converter: "conv", Endpoint: Endpoint{BaseURL: "http://127.0.0.1:1"}}}}); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	defer s.CloseIdle()
	st, body := postContract(t, ts)
	rep.mu.Lock()
	defer rep.mu.Unlock()
	if st != http.StatusServiceUnavailable || !strings.Contains(body, "凭据") || creds.gets.Load() != 1 || len(rep.nodes) != 0 {
		t.Fatalf("状态 %d 体 %q gets %d 摘除 %v", st, body, creds.gets.Load(), rep.nodes)
	}
}

// retryWriter 是非流式缓冲写者：未调 Finish 前不提交。
type retryWriter struct{ buf bytes.Buffer }

func (w *retryWriter) Head(o Out, status int, h Header) error { o.Head(status, h); return nil }
func (w *retryWriter) Write(_ Out, evs []int) error {
	for _, e := range evs {
		fmt.Fprintln(&w.buf, e)
	}
	return nil
}
func (w *retryWriter) WriteRaw(_ Out, ev RawEvent) error { _, _ = w.buf.Write(ev.Frame); return nil }
func (w *retryWriter) Fail(_ Out, f Failure) error {
	_, _ = io.WriteString(&w.buf, f.Message)
	return nil
}
func (w *retryWriter) StreamError(_ Out, f Failure) error {
	_, _ = io.WriteString(&w.buf, "ERR "+f.Message)
	return nil
}
func (w *retryWriter) Finish(o Out) error { return o.Write(w.buf.Bytes()) }

type retryEntry struct{}

func (retryEntry) Format() string                { return "e" }
func (retryEntry) Inspect(*Req) (Inspect, error) { return Inspect{ClientStream: false}, nil }
func (retryEntry) Decode(*Req) (*int, error)     { v := 1; return &v, nil }
func (retryEntry) Writer(Inspect) ClientWriter[int] {
	return &retryWriter{}
}

type retryReader struct{ calls int }

func (r *retryReader) ReadHead(int, Header) Head {
	return Head{Framer: func(rd io.Reader) FrameReader { return &lineFrames{r: bufio.NewReader(rd)} }}
}
func (r *retryReader) Feed(ev RawEvent, out *Step[int]) {
	r.calls++
	if r.calls == 1 {
		out.Events, out.Flush = append(out.Events, 1), true
		return
	}
	out.Failure = &Failure{Status: http.StatusBadGateway, Code: CodeAPI, Message: "retry"}
	out.Signal = Signal{Then: RetryOther, Reason: "retry"}
}
func (r *retryReader) Finish(*Step[int]) bool { return true }
func (r *retryReader) Classify(e *ErrReply) Verdict {
	return Verdict{Failure: Failure{Status: e.Status}}
}

type retryUp struct{}

func (retryUp) Format() string { return "x" }
func (u retryUp) Build(Input[int], *Attempt) (*OutRequest, UpstreamReader[int], error) {
	return &OutRequest{Transport: TransportHTTP, Method: "POST", Path: "/",
		Header: Header{{Name: "authorization", Slot: SlotRequired}}, Body: []byte("{}")}, &retryReader{}, nil
}

func TestRetryDropsUncommittedWriterState(t *testing.T) {
	var n int
	ts := contractServer(t, retryEntry{}, retryUp{}, func(w http.ResponseWriter) {
		n++
		if n == 1 {
			_, _ = w.Write([]byte("a\nb\n"))
			return
		}
		_, _ = w.Write([]byte("c\n"))
	}, Node{ID: "n1"}, Node{ID: "n2"})
	st, body := postContract(t, ts)
	if st != 200 || body != "1\n" {
		t.Fatalf("状态 %d 体 %q", st, body)
	}
}

type sideUp struct{ got atomic.Int32 }

func (u *sideUp) Format() string { return "x" }
func (u *sideUp) Build(in Input[int], a *Attempt) (*OutRequest, UpstreamReader[int], error) {
	v, err := in.Request()
	if err != nil {
		return nil, nil, err
	}
	u.got.Store(int32(*v))
	return &OutRequest{Transport: TransportHTTP, Method: "POST", Path: "/",
		Header: Header{{Name: "authorization", Slot: SlotRequired}}, Body: []byte("{}")}, &contractReader{emitEvents: true}, nil
}

func TestSidePreloadedMidInput(t *testing.T) {
	up := &sideUp{}
	upSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	defer upSrv.Close()
	s := New(Config[int, int]{Upstreams: map[string]Upstream[int, int]{"conv": up}, Callers: anyCaller{}, Credentials: tokenCreds{}})
	if err := s.Apply(&Snapshot{Pools: []Pool{{Name: "p"}}, Nodes: []Node{{ID: "n1", Pool: "p", Converter: "conv",
		Endpoint: Endpoint{BaseURL: upSrv.URL}}}}); err != nil {
		t.Fatal(err)
	}
	mid := 9
	res, err := s.Send(context.Background(), Side[int, int]{Node: "n1", Mid: &mid})
	if err != nil || res.Status != http.StatusOK || up.got.Load() != 9 {
		t.Fatalf("res=%+v err=%v got=%d", res, err, up.got.Load())
	}
}
