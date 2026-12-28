package core

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"rosetta/sdk/plugin"
)

// bindReader 把上游非 2xx 回成 RetryOther 信号：429 是限流（要改绑），5xx 是容量（临时换号不改绑）。
type bindReader struct{ status int }

func (r *bindReader) ReadHead(status int, _ Header) Head { r.status = status; return Head{} }
func (r *bindReader) Feed(_ RawEvent, out *Step[int]) {
	out.Events, out.Flush = append(out.Events, 1), true
}
func (r *bindReader) Finish(*Step[int]) bool { return true }
func (r *bindReader) Classify(e *ErrReply) Verdict {
	switch {
	case e.Status == http.StatusTooManyRequests:
		return Verdict{Signal: Signal{Then: RetryOther, Kind: plugin.KindRateLimit}, Failure: Failure{Status: e.Status}}
	case e.Status >= 500:
		return Verdict{Signal: Signal{Then: RetryOther, Kind: plugin.KindCapacity}, Failure: Failure{Status: e.Status}}
	}
	return Verdict{Signal: Signal{Then: Return}, Failure: Failure{Status: e.Status, Message: "x"}}
}

type bindUp struct{}

func (bindUp) Format() string { return "b" }
func (bindUp) Build(Input[int], *Attempt) (*OutRequest, UpstreamReader[int], error) {
	return &OutRequest{Transport: TransportHTTP, Method: "POST", Path: "/up",
		Header: Header{{Name: "authorization", Slot: SlotRequired}}}, &bindReader{}, nil
}

// TestBindingTable：绑定的取、覆盖、过期、满了丢最久没用的、解绑。
func TestBindingTable(t *testing.T) {
	now := time.Date(2026, 11, 24, 10, 0, 0, 0, time.UTC)
	s := newSessions(2, time.Minute, 0, 0)
	s.bindSticky("", "n1", now)
	if s.bound("", now) != "" {
		t.Fatal("空粘性键不该绑定")
	}
	s.bindSticky("a", "n1", now)
	if got := s.bound("a", now); got != "n1" {
		t.Fatalf("绑定得到 %q", got)
	}
	s.bindSticky("a", "n2", now.Add(time.Second))
	if got := s.bound("a", now.Add(time.Second)); got != "n2" {
		t.Fatalf("覆盖后得到 %q", got)
	}
	s.bindSticky("b", "n3", now.Add(2*time.Second))
	_ = s.bound("a", now.Add(2*time.Second)) // a 最近用过
	s.bindSticky("c", "n4", now.Add(3*time.Second))
	if s.bound("b", now.Add(3*time.Second)) != "" || s.bound("a", now.Add(3*time.Second)) != "n2" {
		t.Fatal("满了应该丢最久没用的 b")
	}
	s.unbindSticky("a")
	if s.bound("a", now.Add(4*time.Second)) != "" {
		t.Fatal("解绑后还在")
	}
	if s.bound("c", now.Add(2*time.Minute)) != "" {
		t.Fatal("过期后还在")
	}
}

// TestStickyBinding：成功后绑定账号；层级变了仍优先绑定的号；429 改绑，5xx 临时换号但不改绑。
func TestStickyBinding(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	fail := map[string]int{}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		node := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/"), "/up")
		mu.Lock()
		paths = append(paths, node)
		st := fail[node]
		mu.Unlock()
		if st != 0 {
			w.WriteHeader(st)
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer up.Close()
	s := New(Config[int, int]{Clients: map[string]Client[int, int]{"POST /x": stickyEntry{}},
		Upstreams: map[string]Upstream[int, int]{"conv": bindUp{}}, Callers: anyCaller{}, Credentials: tokenCreds{}})
	apply := func(t1, t2 int) {
		t.Helper()
		snap := &Snapshot{Pools: []Pool{{Name: "p", Retry: RetryPolicy{MaxAttempts: 2, MaxWait: time.Millisecond}}},
			Entries: entriesFor("POST /x"), Routes: []Route{{EntryPath: "POST /x", Pool: "p"}},
			Nodes: []Node{{ID: "n1", Pool: "p", Converter: "conv", Weight: 1, Tier: t1, Endpoint: Endpoint{BaseURL: up.URL + "/n1"}},
				{ID: "n2", Pool: "p", Converter: "conv", Weight: 1, Tier: t2, Endpoint: Endpoint{BaseURL: up.URL + "/n2"}}}}
		if err := s.Apply(snap); err != nil {
			t.Fatal(err)
		}
	}
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	send := func(sess string) int {
		t.Helper()
		req, _ := http.NewRequest("POST", ts.URL+"/x", strings.NewReader("{}"))
		req.Header.Set("X-Session", sess)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.ReadAll(res.Body)
		_ = res.Body.Close()
		return res.StatusCode
	}
	take := func() string {
		mu.Lock()
		defer mu.Unlock()
		out := strings.Join(paths, ",")
		paths = nil
		return out
	}

	apply(0, 1)
	if code := send("s"); code != 200 || take() != "n1" {
		t.Fatalf("首次成功应走 n1：%d", code)
	}
	// 层级反过来（n2 优先级更高），绑定的 n1 仍优先，保护缓存。
	apply(1, 0)
	if code := send("s"); code != 200 || take() != "n1" {
		t.Fatalf("绑定的 n1 应优先于更高层：%d", code)
	}
	// 5xx：本次换到 n2，但不改绑；下次还回 n1。
	fail["n1"] = 503
	if code := send("s"); code != 200 || take() != "n1,n2" {
		t.Fatalf("503 应临时换号 n2：%d", code)
	}
	delete(fail, "n1")
	if code := send("s"); code != 200 || take() != "n1" {
		t.Fatalf("5xx 不改绑，下次应回 n1：%d", code)
	}
	// 429：改绑到 n2；下次即使 n1 层级更高也走 n2。
	fail["n1"] = 429
	if code := send("s"); code != 200 || take() != "n1,n2" {
		t.Fatalf("429 应改绑到 n2：%d", code)
	}
	delete(fail, "n1")
	apply(0, 1)
	if code := send("s"); code != 200 || take() != "n2" {
		t.Fatalf("429 改绑后应走 n2：%d", code)
	}
}
