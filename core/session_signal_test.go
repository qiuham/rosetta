package core

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var hookCalls atomic.Int32

// sessModeUp：按请求头 X-Mode 测试 Step.Session 的保存规则：
// 成功记状态、失败默认忘掉、Feed 提前写的 Session 不因截断/失败保存、Signal.Session 失败写入、KeepSession 失败保留。
type sessModeUp struct{}

func (sessModeUp) Format() string { return "s" }
func (sessModeUp) Build(in Input[int], a *Attempt) (*OutRequest, UpstreamReader[int], error) {
	mode := in.Raw.Header.Get("X-Mode")
	prev := "-"
	if a.Session != nil {
		prev = string(a.Session.Data)
	}
	or := &OutRequest{Transport: TransportHTTP, Method: "POST", Path: "/" + mode,
		Header: Header{{Name: "x-prev", Value: prev}, {Name: "authorization", Slot: SlotRequired}}}
	switch mode {
	case "keepfail", "keepnet", "keepclass", "keepearly":
		or.KeepSession = true
	}
	return or, &sessModeReader{mode: mode, prev: prev}, nil
}

type sessModeReader struct {
	mode, prev string
	did        bool
}

func (r *sessModeReader) ReadHead(_ int, _ Header) Head { return Head{} }
func (r *sessModeReader) Feed(_ RawEvent, out *Step[int]) {
	if r.did {
		return
	}
	r.did = true
	switch r.mode {
	case "early", "keepearly":
		out.Session = []byte("partial")
		out.Events, out.Flush = append(out.Events, 1), true
	case "earlyfail":
		out.Session = []byte("partial")
		out.Failure = &Failure{Status: 502, Message: "early fail"}
		out.Signal = Signal{Then: Return, Reason: "earlyfail"}
	case "signal":
		out.Failure = &Failure{Status: 502, Message: "signal fail"}
		out.Signal = Signal{Then: Return, Reason: "signal", Session: []byte("new")}
	case "keepfail", "fail":
		out.Failure = &Failure{Status: 502, Message: "keep fail"}
		out.Signal = Signal{Then: Return, Reason: "keep"}
	case "hook":
		// 截断但无 Failure：核心自己造失败，再由 FailureState 钩子写回状态
	case "hooksig":
		out.Failure = &Failure{Status: 502, Message: "hook sig"}
		out.Signal = Signal{Then: Return, Reason: "sig", Session: []byte("signalstate")}
	case "echo":
		out.Session = []byte(r.prev)
		out.Events, out.Flush = append(out.Events, 1), true
	case "seed":
		out.Session = []byte("old")
		out.Events, out.Flush = append(out.Events, 1), true
	default: // ok
		out.Session = []byte("ok")
		out.Events, out.Flush = append(out.Events, 1), true
	}
}
func (r *sessModeReader) Finish(*Step[int]) bool {
	switch r.mode {
	case "early", "keepearly", "earlyfail", "hook", "hooksig":
		return false
	}
	return true
}

func (r *sessModeReader) FailureSession() []byte {
	hookCalls.Add(1)
	if r.mode == "hook" || r.mode == "hooksig" {
		return []byte("hookstate")
	}
	return nil
}
func (r *sessModeReader) Classify(e *ErrReply) Verdict {
	return Verdict{Signal: Signal{Then: Return, Reason: "classify"}, Failure: Failure{Status: e.Status, Message: "classify"}}
}

// sessSignalCore 建一个节点：/echo 回状态、/seed 成功写 old、/keepclass 回 400（Classify 失败，KeepSession）、
// /keepnet 直接断开连接（sendFailed 失败，KeepSession）；别的路径成功由读者处理。
func sessSignalCore(t *testing.T) (*Server[int, int], *httptest.Server) {
	var mu sync.Mutex
	var modes []string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		modes = append(modes, strings.TrimPrefix(r.URL.Path, "/"))
		mu.Unlock()
		switch r.URL.Path {
		case "/keepclass":
			w.WriteHeader(400)
			_, _ = w.Write([]byte(`bad`))
		case "/keepnet":
			if hj, ok := w.(http.Hijacker); ok {
				if c, _, err := hj.Hijack(); err == nil {
					_ = c.Close()
				}
			}
		default:
			_, _ = w.Write([]byte("ok"))
		}
	}))
	t.Cleanup(up.Close)
	s := New(Config[int, int]{Clients: map[string]Client[int, int]{"POST /x": stickyEntry{}},
		Upstreams: map[string]Upstream[int, int]{"conv": sessModeUp{}}, Callers: anyCaller{}, Credentials: tokenCreds{}})
	snap := &Snapshot{Pools: []Pool{{Name: "p", Retry: RetryPolicy{MaxAttempts: 1}}}, Entries: entriesFor("POST /x"), Routes: []Route{{EntryPath: "POST /x", Pool: "p"}},
		Nodes: []Node{{ID: "n1", Pool: "p", Converter: "conv", Weight: 1, Endpoint: Endpoint{BaseURL: up.URL}}}}
	if err := s.Apply(snap); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	return s, ts
}

func sessSend(t *testing.T, url, mode string) int {
	t.Helper()
	req, _ := http.NewRequest("POST", url+"/x", strings.NewReader("{}"))
	req.Header.Set("X-Session", "a")
	req.Header.Set("X-Mode", mode)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, res.Body)
	_ = res.Body.Close()
	return res.StatusCode
}

// TestSessionSignalAndKeep：Step.Session 只在成功时落盘；Feed 提前写的状态截断/失败不保存；
// Signal.Session 失败写新状态；KeepSession 失败保留旧状态（读者失败、HTTP 错误、网络断连）；普通失败忘掉。
func TestSessionSignalAndKeep(t *testing.T) {
	s, ts := sessSignalCore(t)
	prevOf := func() string {
		key := sessionKey("c", "a", "n1")
		if st := s.sessions.get(key, time.Now()); st != nil {
			return string(st.Data)
		}
		return "-"
	}
	seed := func() {
		if st := sessSend(t, ts.URL, "seed"); st != 200 {
			t.Fatalf("seed 状态 %d", st)
		}
		if got := prevOf(); got != "old" {
			t.Fatalf("seed 后状态 %q", got)
		}
	}
	// 成功 Step.Session 落盘。
	seed()
	if st := sessSend(t, ts.URL, "echo"); st != 200 || prevOf() != "old" {
		t.Fatalf("成功状态：%d %q", st, prevOf())
	}
	// Feed 提前写 Session 后截断：不保存。
	seed()
	sessSend(t, ts.URL, "early")
	if prevOf() != "-" {
		t.Fatalf("截断后状态：%q", prevOf())
	}
	// Feed 提前写 Session 后失败：不保存。
	seed()
	sessSend(t, ts.URL, "earlyfail")
	if prevOf() != "-" {
		t.Fatalf("失败后状态：%q", prevOf())
	}
	// Signal.Session 失败写新状态。
	seed()
	sessSend(t, ts.URL, "signal")
	if prevOf() != "new" {
		t.Fatalf("Signal.Session 失败后状态：%q", prevOf())
	}
	// KeepSession 失败保留旧状态。
	seed()
	sessSend(t, ts.URL, "keepfail")
	if prevOf() != "old" {
		t.Fatalf("KeepSession 失败后状态：%q", prevOf())
	}
	// 普通失败忘掉。
	seed()
	sessSend(t, ts.URL, "fail")
	if prevOf() != "-" {
		t.Fatalf("普通失败后状态：%q", prevOf())
	}
	// HTTP 错误 Classify 失败且 KeepSession：保留旧状态。
	seed()
	sessSend(t, ts.URL, "keepclass")
	if prevOf() != "old" {
		t.Fatalf("KeepSession Classify 失败后状态：%q", prevOf())
	}
	// 截断且 KeepSession：保留旧状态，不写入提前给的 partial。
	seed()
	sessSend(t, ts.URL, "keepearly")
	if prevOf() != "old" {
		t.Fatalf("KeepSession 截断后状态：%q", prevOf())
	}
	// 网络断连 sendFailed 且 KeepSession：保留旧状态。
	seed()
	sessSend(t, ts.URL, "keepnet")
	if prevOf() != "old" {
		t.Fatalf("KeepSession 网络失败后状态：%q", prevOf())
	}
	// 普通截断失败：核心 FailureState 钩子写回状态。
	seed()
	hookCalls.Store(0)
	sessSend(t, ts.URL, "hook")
	if prevOf() != "hookstate" || hookCalls.Load() != 1 {
		t.Fatalf("FailureState 钩子状态：%q calls=%d", prevOf(), hookCalls.Load())
	}
	// Signal.Session 优先于 FailureState 钩子（有 Signal.Session 时不调钩子）。
	seed()
	hookCalls.Store(0)
	sessSend(t, ts.URL, "hooksig")
	if prevOf() != "signalstate" || hookCalls.Load() != 0 {
		t.Fatalf("Signal.Session 应优先：%q calls=%d", prevOf(), hookCalls.Load())
	}
	// 成功再次回写状态。
	if st := sessSend(t, ts.URL, "ok"); st != 200 || prevOf() != "ok" {
		t.Fatalf("成功回写：%d %q", st, prevOf())
	}
}

// sessHeldUp 是 held 连接的测试上游：每次 Reuse（有借出的连接时）、Keep；失败模式按 X-Mode 配置 KeepSession/Signal.Session。
type sessHeldUp struct{}

func (sessHeldUp) Format() string { return "s" }
func (sessHeldUp) Build(in Input[int], a *Attempt) (*OutRequest, UpstreamReader[int], error) {
	mode := in.Raw.Header.Get("X-Mode")
	or := &OutRequest{Transport: TransportWebSocket, Path: "/ws",
		Header: append(wsTransportFields(), Field{Name: "authorization", Slot: SlotRequired}),
		Body:   []byte("msg " + mode), Reuse: a.Session != nil && a.Session.Held, Keep: true}
	rd := &sessHeldReader{mode: mode}
	switch mode {
	case "failkeep", "failnew":
		or.KeepSession = true
	case "failsig":
		rd.sigSession = []byte("new")
	}
	if mode == "failnew" {
		or.Reuse = false // 借了主会话的 held 但不用，新开连接；失败时 settle 也要关掉借出的 held
	}
	return or, rd, nil
}

type sessHeldReader struct {
	mode       string
	sigSession []byte
	done       bool
}

func (r *sessHeldReader) ReadHead(int, Header) Head { return Head{} }
func (r *sessHeldReader) Feed(ev RawEvent, out *Step[int]) {
	if string(ev.Frame) == "end" {
		r.done = true
		out.Done = true
		out.Events, out.Flush = append(out.Events, 1), true
		return
	}
	out.Failure = &Failure{Status: 502, Message: "fail"}
	out.Signal = Signal{Then: Return, Reason: "fail", Session: r.sigSession}
}
func (r *sessHeldReader) Finish(*Step[int]) bool { return r.done }
func (r *sessHeldReader) Classify(e *ErrReply) Verdict {
	return Verdict{Signal: Signal{Then: Return}, Failure: Failure{Status: e.Status, Message: "x"}}
}

func sessHeldCore(t *testing.T, base string) (*Server[int, int], *httptest.Server) {
	s := New(Config[int, int]{Clients: map[string]Client[int, int]{"POST /x": stickyEntry{}},
		Upstreams: map[string]Upstream[int, int]{"conv": sessHeldUp{}}, Callers: anyCaller{}, Credentials: tokenCreds{}})
	snap := &Snapshot{Pools: []Pool{{Name: "p", Retry: RetryPolicy{MaxAttempts: 1}}}, Entries: entriesFor("POST /x"), Routes: []Route{{EntryPath: "POST /x", Pool: "p"}},
		Nodes: []Node{{ID: "n1", Pool: "p", Converter: "conv", Weight: 1, Endpoint: Endpoint{BaseURL: base}}}}
	if err := s.Apply(snap); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	return s, ts
}

// TestSessionSignalKeepClosesHeld：KeepSession 和 Signal.Session 的失败也关掉借出/留着的 held 连接（forgetHeld）；
// KeepSession 保留旧状态，Signal.Session 写新状态。
func TestSessionSignalKeepClosesHeld(t *testing.T) {
	hs, up := newHeldServer(t)
	s, ts := sessHeldCore(t, up.URL)
	key := sessionKey("c", "a", "n1")
	seedOld := func() {
		s.sessions.put(key, []byte("old"), time.Now())
	}
	// 先成功留一条连接。
	if st := sessSend(t, ts.URL, "1"); st != 200 {
		t.Fatalf("第一轮 %d", st)
	}
	waitHeld(t, s, 1)
	seedOld()
	// KeepSession 失败：借出的连接关掉、表里清掉、状态保留 old。
	if st := sessSend(t, ts.URL, "failkeep"); st != 502 {
		t.Fatalf("keep 失败 %d", st)
	}
	waitHeld(t, s, 0)
	if st := s.sessions.get(key, time.Now()); st == nil || string(st.Data) != "old" {
		t.Fatalf("KeepSession 应保留旧状态：%v", st)
	}
	select {
	case <-hs.closed:
	case <-time.After(2 * time.Second):
		t.Fatal("KeepSession 失败后借出的连接没关")
	}
	// 再成功留一条，Signal.Session 失败：连接关掉、状态写 new。
	if st := sessSend(t, ts.URL, "2"); st != 200 {
		t.Fatalf("第二轮 %d", st)
	}
	waitHeld(t, s, 1)
	seedOld()
	if st := sessSend(t, ts.URL, "failsig"); st != 502 {
		t.Fatalf("signal 失败 %d", st)
	}
	waitHeld(t, s, 0)
	if st := s.sessions.get(key, time.Now()); st == nil || string(st.Data) != "new" {
		t.Fatalf("Signal.Session 应写新状态：%v", st)
	}
	select {
	case <-hs.closed:
	case <-time.After(2 * time.Second):
		t.Fatal("Signal.Session 失败后借出的连接没关")
	}
	// 再成功留一条，这次借了 held 但不用（Reuse=false）、KeepSession 失败：借出的连接也要关掉、状态保留。
	if st := sessSend(t, ts.URL, "3"); st != 200 {
		t.Fatalf("第三轮 %d", st)
	}
	waitHeld(t, s, 1)
	seedOld()
	if st := sessSend(t, ts.URL, "failnew"); st != 502 {
		t.Fatalf("failnew %d", st)
	}
	waitHeld(t, s, 0)
	if st := s.sessions.get(key, time.Now()); st == nil || string(st.Data) != "old" {
		t.Fatalf("KeepSession 新连接失败应保留旧状态：%v", st)
	}
	closed := map[int]bool{}
	for range 2 { // 新开的连接和借出未用的 held 都会关
		select {
		case id := <-hs.closed:
			closed[id] = true
		case <-time.After(2 * time.Second):
			t.Fatalf("failnew 后连接没关：%v", closed)
		}
	}
	if !closed[3] {
		t.Fatalf("借出的 held 连接 3 没关：%v", closed)
	}
}

// TestSettleCanceled：客户端取消时 Signal.Session 不写、KeepSession 保留旧状态；没有 KeepSession 忘掉；
// 失败步里提前写的 Step.Session（c.session）不落盘。
func TestSettleCanceled(t *testing.T) {
	s := New(Config[int, int]{Now: time.Now})
	c := &call[int, int]{s: s}
	key := sessionKey("c", "a", "n1")
	get := func() string {
		if st := s.sessions.get(key, time.Now()); st != nil {
			return string(st.Data)
		}
		return "-"
	}
	// 取消 + Signal.Session + KeepSession：不写新状态，保留旧状态。
	s.sessions.put(key, []byte("old"), time.Now())
	c.session = []byte("partial")
	var held *heldWS
	c.settle(key, &failure{canceled: true, sig: Signal{Session: []byte("new")}}, &held, true)
	if get() != "old" {
		t.Fatalf("取消且有 KeepSession 应保留旧状态：%q", get())
	}
	// 取消、没有 KeepSession：忘掉旧状态，Signal.Session 仍不写。
	s.sessions.put(key, []byte("old"), time.Now())
	c.session = []byte("partial")
	c.settle(key, &failure{canceled: true, sig: Signal{Session: []byte("new")}}, &held, false)
	if get() != "-" {
		t.Fatalf("取消且无 KeepSession 应忘掉：%q", get())
	}
	// 非取消 + Signal.Session：写新状态（KeepSession 不改变它）。
	s.sessions.put(key, []byte("old"), time.Now())
	c.session = []byte("partial")
	c.settle(key, &failure{sig: Signal{Session: []byte("new")}}, &held, true)
	if get() != "new" {
		t.Fatalf("非取消有 Signal.Session 应写新状态：%q", get())
	}
}
