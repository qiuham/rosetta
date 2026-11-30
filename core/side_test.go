package core

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// TestSend：Send 在指定节点上发、走转换器，不读也不改会话状态；节点不在快照里时报 ErrNoNode。
func TestSend(t *testing.T) {
	var mu sync.Mutex
	var prevs []string
	fail := false
	n := 0
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		prevs = append(prevs, r.Header.Get("x-prev"))
		n++
		if fail {
			w.WriteHeader(500)
			return
		}
		w.Header().Set("x-state", "st"+strings.Repeat("+", n))
		_, _ = w.Write([]byte("ok"))
	}))
	defer up.Close()
	s := New(Config[int, int]{Clients: map[string]Client[int, int]{"POST /x": stickyEntry{}},
		Upstreams: map[string]Upstream[int, int]{"conv": sessUp{}}, Callers: anyCaller{}, Credentials: tokenCreds{}})
	snap := &Snapshot{Pools: []Pool{{Name: "p", Retry: RetryPolicy{MaxAttempts: 1}}}, Entries: entriesFor("POST /x"), Routes: []Route{{EntryPath: "POST /x", Pool: "p"}},
		Nodes: []Node{{ID: "n1", Pool: "p", Converter: "conv", Weight: 1, Endpoint: Endpoint{BaseURL: up.URL}}}}
	if err := s.Apply(snap); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	send := func(sess string) {
		req, _ := http.NewRequest("POST", ts.URL+"/x", strings.NewReader("{}"))
		if sess != "" {
			req.Header.Set("X-Session", sess)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.ReadAll(res.Body)
		_ = res.Body.Close()
	}
	send("a")
	send("a") // 拿到 st+
	send("")
	if res, err := s.Send(context.Background(), Side[int, int]{Node: "n1", Mid: new(int), StickyKey: "a", Caller: Caller{Name: "c"}}); err != nil || res.Status != 200 {
		t.Fatalf("Send：%d %v", res.Status, err)
	}
	if _, err := s.Send(context.Background(), Side[int, int]{Node: "nx"}); err != ErrNoNode {
		t.Fatalf("没有的节点：%v", err)
	}
	send("a") // 拿到第 2 个请求记的 st++（Send 收到的是 "-"，也没盖掉它）
	fail = true
	send("a") // 拿到 st+++++；失败了忘掉
	fail = false
	send("a") // 没状态
	if want := "-,st+,-,-,st++,st+++++,-"; strings.Join(prevs, ",") != want {
		t.Fatalf("上游收到的 x-prev %v，要 %s", prevs, want)
	}
}

// countWriter 数 Send 交给它的事件。
type countWriter struct{ n int }

func (w *countWriter) Head(Out, int, Header) error    { return nil }
func (w *countWriter) Write(_ Out, evs []int) error   { w.n += len(evs); return nil }
func (w *countWriter) WriteRaw(Out, RawEvent) error   { return nil }
func (w *countWriter) Fail(Out, Failure) error        { return nil }
func (w *countWriter) StreamError(Out, Failure) error { return nil }
func (w *countWriter) Finish(Out) error               { return nil }

// TestSendWriter：Send 把回复交给 Side.Writer，结果带请求编号；失败时结果带转换器的信号。
func TestSendWriter(t *testing.T) {
	fail := false
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if fail {
			w.WriteHeader(500)
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer up.Close()
	s := New(Config[int, int]{Clients: map[string]Client[int, int]{"POST /x": stickyEntry{}},
		Upstreams: map[string]Upstream[int, int]{"conv": sessUp{}}, Callers: anyCaller{}, Credentials: tokenCreds{}})
	snap := &Snapshot{Pools: []Pool{{Name: "p", Retry: RetryPolicy{MaxAttempts: 1}}}, Entries: entriesFor("POST /x"), Routes: []Route{{EntryPath: "POST /x", Pool: "p"}},
		Nodes: []Node{{ID: "n1", Pool: "p", Converter: "conv", Weight: 1, Endpoint: Endpoint{BaseURL: up.URL}}}}
	if err := s.Apply(snap); err != nil {
		t.Fatal(err)
	}
	w := &countWriter{}
	res, err := s.Send(context.Background(), Side[int, int]{Node: "n1", Mid: new(int), Writer: w})
	if err != nil || res.Status != 200 || w.n == 0 || res.RequestID == "" {
		t.Fatalf("Send：%+v %v，写者收到 %d 个事件", res, err, w.n)
	}
	fail = true
	res, err = s.Send(context.Background(), Side[int, int]{Node: "n1", Mid: new(int)})
	if err == nil || res.Status != 500 || res.Signal.Then != Return {
		t.Fatalf("失败：%+v %v", res, err)
	}
}
