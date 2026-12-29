package core

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestSessionsTable：取、记、覆盖、忘掉、过期、满了丢最久没用的、粘性键为空时不记。
func TestSessionsTable(t *testing.T) {
	now := time.Date(2026, 11, 24, 10, 0, 0, 0, time.UTC)
	s := newSessions(2, time.Minute, 0, 0)
	k1, k2, k3 := sessionKey("c", "s1", "n1", 0), sessionKey("c", "s2", "n1", 0), sessionKey("c", "s3", "n1", 0)
	if sessionKey("c", "", "n1", 0) != "" {
		t.Fatal("粘性键为空时没有会话")
	}
	s.put("", []byte("x"), now)
	if s.len() != 0 || s.get("", now) != nil {
		t.Fatal("空键不该记")
	}
	s.put(k1, []byte("a"), now)
	if g := s.get(k1, now); g == nil || string(g.Data) != "a" || !g.At.Equal(now) {
		t.Fatalf("取回 %v", g)
	}
	if sessionKey("c", "s1", "n1", 1) == k1 || sessionKey("c", "s1", "n2", 0) == k1 || sessionKey("d", "s1", "n1", 0) == k1 {
		t.Fatal("换节点、换调用方的键应该不同")
	}
	s.put(k1, []byte("b"), now)
	if g := s.get(k1, now); string(g.Data) != "b" {
		t.Fatal("覆盖不对")
	}
	s.put(k2, []byte("c"), now)
	_ = s.get(k1, now) // k1 最近用过
	s.put(k3, []byte("d"), now)
	if s.len() != 2 || s.get(k2, now) != nil || s.get(k1, now) == nil {
		t.Fatal("满了应该丢最久没用的 k2")
	}
	s.forget(k1)
	if s.get(k1, now) != nil {
		t.Fatal("忘掉以后还在")
	}
	if s.get(k3, now.Add(2*time.Minute)) != nil || s.len() != 0 {
		t.Fatal("过期了还在")
	}
	// put 刷新 At：距第一次超过 TTL，但距最近一次 put 没超过。
	s.put(k1, []byte("a"), now)
	s.put(k1, []byte("b"), now.Add(40*time.Second))
	if g := s.get(k1, now.Add(99*time.Second)); g == nil || string(g.Data) != "b" {
		t.Fatal("最近一次 put 应刷新过期时刻")
	}
}

// sessUp 是测会话状态的假上游转换器：请求头 x-prev 写交还的状态，回复成功时把上游回的 x-state 头记成新状态。
type sessUp struct{}

func (sessUp) Format() string { return "s" }
func (sessUp) Build(_ Input[int], a *Attempt) (*OutRequest, UpstreamReader[int], error) {
	prev := "-"
	if a.Session != nil {
		prev = string(a.Session.Data)
	}
	return &OutRequest{Transport: TransportHTTP, Method: "POST", Path: "/up", Header: Header{{Name: "x-prev", Value: prev},
		{Name: "authorization", Slot: SlotRequired}}}, &sessReader{}, nil
}

type sessReader struct{ state string }

func (r *sessReader) ReadHead(_ int, h Header) Head { r.state = h.Get("x-state"); return Head{} }
func (r *sessReader) Feed(_ RawEvent, out *Step[int]) {
	out.Events, out.Flush = append(out.Events, 1), true
	out.Session = []byte(r.state)
}
func (r *sessReader) Finish(*Step[int]) bool { return true }
func (r *sessReader) Classify(e *ErrReply) Verdict {
	return Verdict{Signal: Signal{Then: Return}, Failure: Failure{Status: e.Status, Message: "x"}}
}

type stickyEntry struct{ lineEntry }

func (stickyEntry) Inspect(r *Req) (Inspect, error) {
	return Inspect{ClientStream: true, StickyKey: r.Header.Get("X-Session")}, nil
}

// TestSessionAttempt：成功的尝试记下读者给的状态，下一个同会话的请求在 Attempt.Session 里拿到；失败了忘掉；
// 别的会话、没有粘性键的拿不到。
func TestSessionAttempt(t *testing.T) {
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
		Nodes: []Node{{ID: "n1", Pool: "p", Converter: "conv", Endpoint: Endpoint{BaseURL: up.URL}}}}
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
	send("a") // 没状态
	send("a") // 拿到 st+
	send("b") // 别的会话：没状态
	send("")  // 没粘性键
	send("a") // 拿到 st++（第 2 个请求成功后记的；别的会话、没粘性键的请求不盖它）
	fail = true
	send("a") // 拿到 st+++++，但这次失败：忘掉
	fail = false
	send("a") // 没状态
	want := []string{"-", "st+", "-", "-", "st++", "st+++++", "-"}
	if strings.Join(prevs, ",") != strings.Join(want, ",") {
		t.Fatalf("上游收到的 x-prev %v，要 %v", prevs, want)
	}
}
