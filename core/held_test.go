package core

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// 留着的上游 WebSocket 连接（held.go）的测试：两轮复用同一条连接；上游关了、失败了、空闲到点、交班、满了 → 新开；
// 同一会话并发两个请求 → 第二个新开；转换器不用时放回去；没留着却要复用 → 500。

// heldUp 是测留着的连接的假上游转换器：留着连接时复用（Reuse），每次都要留下（Keep）。请求头 x-mode 是 http 时走 HTTP
// （测“不用时放回去”）；是 reuse 时不管有没有都写 Reuse（测 500）。发的消息是 "msg <请求序号>"；
// 上游回 "end" 算读完；回 "fail" 算流里失败。
type heldUp struct{}

func (heldUp) Format() string                 { return "h" }
func (heldUp) Mode(string, string, bool) Mode { return Mode{} }
func (heldUp) Build(in Input[int], a *Attempt) (*OutRequest, UpstreamReader[int], error) {
	mode := in.Raw.Header.Get("X-Mode")
	if mode == "http" {
		return &OutRequest{Transport: TransportHTTP, Method: "GET", Path: "/http", Header: Header{{Name: "authorization", Slot: SlotRequired}}},
			&heldReader{}, nil
	}
	held := a.Session != nil && a.Session.Held
	or := &OutRequest{Transport: TransportWebSocket, Path: "/ws", Header: append(wsTransportFields(), Field{Name: "authorization", Slot: SlotRequired}),
		Body: []byte("msg " + in.Raw.Header.Get("X-N")), Reuse: held || mode == "reuse", Keep: true}
	return or, &heldReader{}, nil
}

type heldReader struct{ done bool }

func (r *heldReader) ReadHead(int, Header) Head { return Head{} }
func (r *heldReader) Feed(ev RawEvent, out *Step[int]) {
	switch string(ev.Frame) {
	case "end":
		r.done, out.Done = true, true
		out.Events, out.Flush = append(out.Events, 1), true
	case "fail":
		out.Failure = &Failure{Status: 502, Message: "流里失败"}
		out.Signal = Signal{Then: Return}
	}
}
func (r *heldReader) Finish(*Step[int]) bool { return r.done }
func (r *heldReader) Classify(e *ErrReply) Verdict {
	return Verdict{Signal: Signal{Then: Return}, Failure: Failure{Status: e.Status, Message: "x"}}
}

// heldServer 是假上游：每条连接一个编号；每收到一条消息回 "end"（消息里有 "fail" 时回 "fail"）。记下每条消息是哪条连接收的。
type heldServer struct {
	mu     sync.Mutex
	conns  int
	got    []string // "连接编号:消息"
	live   map[int]*WSConn
	closed chan int // 连接关了（读到错误）
	pong   chan string
}

func newHeldServer(t *testing.T) (*heldServer, *httptest.Server) {
	hs := &heldServer{live: map[int]*WSConn{}, closed: make(chan int, 16), pong: make(chan string, 4)}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/http" {
			_, _ = w.Write([]byte("end"))
			return
		}
		c, err := AcceptWebSocket(w, r, false, nil)
		if err != nil {
			return
		}
		hs.mu.Lock()
		hs.conns++
		id := hs.conns
		hs.live[id] = c
		hs.mu.Unlock()
		defer func() { hs.closed <- id }()
		defer func() { _ = c.Close() }()
		for {
			_, p, err := c.readMessageRaw()
			if err != nil {
				return
			}
			if p == nil { // pong
				hs.pong <- "pong"
				continue
			}
			hs.mu.Lock()
			hs.got = append(hs.got, strconv.Itoa(id)+":"+string(p))
			hs.mu.Unlock()
			reply := "end"
			if strings.Contains(string(p), "fail") {
				reply = "fail"
			}
			if err := c.WriteMessage(WSText, []byte(reply)); err != nil {
				return
			}
		}
	}))
	t.Cleanup(ts.Close)
	return hs, ts
}

// readMessageRaw 是测试里的服务端读：pong 帧报成 p == nil（看客户端在留着时回不回 ping）。
func (w *WSConn) readMessageRaw() (WSKind, []byte, error) {
	for {
		fin, rsv1, op, p, err := w.readFrame()
		if err != nil {
			return 0, nil, err
		}
		if op == opPong {
			return 0, nil, nil
		}
		if op >= opClose {
			if err := w.control(op, p); err != nil {
				return 0, nil, err
			}
			continue
		}
		msg, err := w.whole(WSKind(op), p, rsv1)
		_ = fin
		return WSKind(op), msg, err
	}
}

func (hs *heldServer) log() string {
	hs.mu.Lock()
	defer hs.mu.Unlock()
	return strings.Join(hs.got, ",")
}

// heldCore 建核心：一个节点或两个节点（换号）。
func heldCore(t *testing.T, base string, idle time.Duration, limit int, nodes ...string) (*Server[int, int], *httptest.Server) {
	if len(nodes) == 0 {
		nodes = []string{"n1"}
	}
	s := New(Config[int, int]{Clients: map[string]Client[int, int]{"POST /x": stickyEntry{}},
		Upstreams: map[string]Upstream[int, int]{"conv": heldUp{}}, Callers: anyCaller{}, Credentials: tokenCreds{}, HeldIdle: idle, HeldMax: limit, Reporter: &logRec{}})
	snap := &Snapshot{Pools: []Pool{{Name: "p", Retry: RetryPolicy{MaxAttempts: 1}}}, Entries: entriesFor("POST /x"), Routes: []Route{{EntryPath: "POST /x", Pool: "p"}}}
	for _, n := range nodes {
		snap.Nodes = append(snap.Nodes, Node{ID: n, Pool: "p", Converter: "conv", Weight: 1, Endpoint: Endpoint{BaseURL: base}})
	}
	if err := s.Apply(snap); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	return s, ts
}

var heldN atomic.Int64

// heldSend 发一个请求：会话 sess，x-mode mode，消息带 body。返回状态码和回复。
func heldSend(t *testing.T, url, sess, mode, body string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest("POST", url+"/x", strings.NewReader("{}"))
	req.Header.Set("X-Session", sess)
	req.Header.Set("X-Mode", mode)
	req.Header.Set("X-N", body)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	b, _ := io.ReadAll(res.Body)
	heldN.Add(1)
	return res.StatusCode, string(b)
}

// waitHeld 等表里留着的连接数是 n（留下发生在回复写完之后）。
func waitHeld(t *testing.T, s *Server[int, int], n int) {
	t.Helper()
	for i := 0; i < 200; i++ {
		if s.sessions.heldLen() == n {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("留着的连接 %d 条，要 %d 条", s.sessions.heldLen(), n)
}

func TestHeldReuse(t *testing.T) {
	hs, up := newHeldServer(t)
	s, ts := heldCore(t, up.URL, time.Minute, 0)
	if st, _ := heldSend(t, ts.URL, "a", "", "1"); st != 200 {
		t.Fatal(st)
	}
	waitHeld(t, s, 1)
	if st, _ := heldSend(t, ts.URL, "a", "", "2"); st != 200 {
		t.Fatal(st)
	}
	if st, _ := heldSend(t, ts.URL, "b", "", "3"); st != 200 { // 别的会话：新开
		t.Fatal(st)
	}
	if st, _ := heldSend(t, ts.URL, "", "", "4"); st != 200 { // 没粘性键：新开，用完关掉
		t.Fatal(st)
	}
	if got := hs.log(); got != "1:msg 1,1:msg 2,2:msg 3,3:msg 4" {
		t.Fatalf("上游收到 %s", got)
	}
	waitHeld(t, s, 2)
	select {
	case id := <-hs.closed:
		if id != 3 {
			t.Fatalf("关掉的是连接 %d，要 3（没粘性键的）", id)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("没粘性键的连接没关")
	}
}

// TestHeldUpstreamClosed：留着时上游关了连接 → 下一个请求新开。
func TestHeldUpstreamClosed(t *testing.T) {
	hs, up := newHeldServer(t)
	s, ts := heldCore(t, up.URL, time.Minute, 0)
	heldSend(t, ts.URL, "a", "", "1")
	waitHeld(t, s, 1)
	hs.mu.Lock()
	_ = hs.live[1].CloseWith(1001, "going away")
	hs.mu.Unlock()
	waitHeld(t, s, 0) // 看门协程看到关闭帧，丢掉
	heldSend(t, ts.URL, "a", "", "2")
	if got := hs.log(); got != "1:msg 1,2:msg 2" {
		t.Fatalf("上游收到 %s", got)
	}
	if l := s.cfg.Reporter.(*logRec).find("留着的上游 WebSocket 断了"); len(l) != 1 || !strings.Contains(l[0], "close_code 1001") ||
		!strings.Contains(l[0], "node n1") || strings.Contains(l[0], "\x00") {
		t.Fatalf("断开的日志：%v", l)
	}
}

// TestHeldFailure：流里失败 → 连接关掉、状态忘掉；下一个请求新开。
func TestHeldFailure(t *testing.T) {
	hs, up := newHeldServer(t)
	s, ts := heldCore(t, up.URL, time.Minute, 0)
	heldSend(t, ts.URL, "a", "", "1")
	waitHeld(t, s, 1)
	if st, _ := heldSend(t, ts.URL, "a", "", "fail"); st != 502 {
		t.Fatalf("要 502，得 %d", st)
	}
	waitHeld(t, s, 0)
	heldSend(t, ts.URL, "a", "", "3")
	if got := hs.log(); got != "1:msg 1,1:msg fail,2:msg 3" {
		t.Fatalf("上游收到 %s", got)
	}
}

// TestHeldIdle：空闲到点关掉（发关闭帧），下一个请求新开。
func TestHeldIdle(t *testing.T) {
	hs, up := newHeldServer(t)
	s, ts := heldCore(t, up.URL, 50*time.Millisecond, 0)
	heldSend(t, ts.URL, "a", "", "1")
	select {
	case id := <-hs.closed:
		if id != 1 {
			t.Fatal(id)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("空闲到点没关")
	}
	waitHeld(t, s, 0)
	heldSend(t, ts.URL, "a", "", "2")
	if got := hs.log(); got != "1:msg 1,2:msg 2" {
		t.Fatalf("上游收到 %s", got)
	}
	if l := s.cfg.Reporter.(*logRec).find("空闲到点"); len(l) != 1 {
		t.Fatalf("空闲的日志：%v", l)
	}
}

// TestHeldPing：留着时上游发 ping，核心回 pong（照官方 Codex 的读协程），连接还能用。
func TestHeldPing(t *testing.T) {
	hs, up := newHeldServer(t)
	s, ts := heldCore(t, up.URL, time.Minute, 0)
	heldSend(t, ts.URL, "a", "", "1")
	waitHeld(t, s, 1)
	hs.mu.Lock()
	err := hs.live[1].writeFrame(opPing, []byte("p"), false)
	hs.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-hs.pong:
	case <-time.After(2 * time.Second):
		t.Fatal("留着时没回 pong")
	}
	heldSend(t, ts.URL, "a", "", "2")
	if got := hs.log(); got != "1:msg 1,1:msg 2" {
		t.Fatalf("上游收到 %s", got)
	}
}

// TestHeldConcurrent：同一会话两个请求同时在跑：第一个借走连接，第二个新开（照官方：借走以后缓存是空的）；
// 都做完后只留一条（后做完的）。
func TestHeldConcurrent(t *testing.T) {
	hs, up := newHeldServer(t)
	s, ts := heldCore(t, up.URL, time.Minute, 0)
	heldSend(t, ts.URL, "a", "", "1")
	waitHeld(t, s, 1)
	h := s.sessions.takeHeld(sessionKey("c", "a", "n1")) // 模拟第一个请求正借着
	if h == nil {
		t.Fatal("没留着")
	}
	heldSend(t, ts.URL, "a", "", "2") // 第二个：借不到，新开
	s.sessions.putHeld(sessionKey("c", "a", "n1"), h)
	waitHeld(t, s, 1)
	if got := hs.log(); got != "1:msg 1,2:msg 2" {
		t.Fatalf("上游收到 %s", got)
	}
	select {
	case id := <-hs.closed: // 后放回的（连接 1）盖掉连接 2
		if id != 2 {
			t.Fatalf("关掉的是 %d", id)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("被盖掉的连接没关")
	}
	// 真的并发：两个请求同时发，都成功。
	var wg sync.WaitGroup
	for i := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if st, _ := heldSend(t, ts.URL, "c", "", "p"+strconv.Itoa(i)); st != 200 {
				t.Errorf("并发请求 %d", st)
			}
		}()
	}
	wg.Wait()
	waitHeld(t, s, 2)
}

// TestHeldNodes：换节点（换号）拿不到别的节点留着的连接。
func TestHeldNodes(t *testing.T) {
	hs, up := newHeldServer(t)
	s, ts := heldCore(t, up.URL, time.Minute, 0, "n1")
	heldSend(t, ts.URL, "a", "", "1")
	waitHeld(t, s, 1)
	snap := &Snapshot{Version: 2, Pools: []Pool{{Name: "p", Retry: RetryPolicy{MaxAttempts: 1}}}, Entries: entriesFor("POST /x"), Routes: []Route{{EntryPath: "POST /x", Pool: "p"}},
		Nodes: []Node{{ID: "n2", Pool: "p", Converter: "conv", Weight: 1, Endpoint: Endpoint{BaseURL: up.URL}}}}
	if err := s.Apply(snap); err != nil {
		t.Fatal(err)
	}
	heldSend(t, ts.URL, "a", "", "2")
	if got := hs.log(); got != "1:msg 1,2:msg 2" {
		t.Fatalf("上游收到 %s", got)
	}
}

// TestHeldPutBack：转换器这次不用留着的连接（走 HTTP）：核心放回去，下一个请求还能用。
func TestHeldPutBack(t *testing.T) {
	hs, up := newHeldServer(t)
	s, ts := heldCore(t, up.URL, time.Minute, 0)
	heldSend(t, ts.URL, "a", "", "1")
	waitHeld(t, s, 1)
	if st, _ := heldSend(t, ts.URL, "a", "http", "x"); st != 200 {
		t.Fatal(st)
	}
	waitHeld(t, s, 1)
	heldSend(t, ts.URL, "a", "", "2")
	if got := hs.log(); got != "1:msg 1,1:msg 2" {
		t.Fatalf("上游收到 %s", got)
	}
}

// TestHeldReuseWithout：没留着却要复用 → 500。
func TestHeldReuseWithout(t *testing.T) {
	_, up := newHeldServer(t)
	_, ts := heldCore(t, up.URL, time.Minute, 0)
	if st, body := heldSend(t, ts.URL, "a", "reuse", "1"); st != 500 || !strings.Contains(body, "Reuse") {
		t.Fatalf("%d %s", st, body)
	}
}

// TestHeldMax：满了关最久没用的。
func TestHeldMax(t *testing.T) {
	hs, up := newHeldServer(t)
	s, ts := heldCore(t, up.URL, time.Minute, 1)
	heldSend(t, ts.URL, "a", "", "1")
	waitHeld(t, s, 1)
	heldSend(t, ts.URL, "b", "", "2")
	select {
	case id := <-hs.closed:
		if id != 1 {
			t.Fatal(id)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("满了没关最久没用的")
	}
	heldSend(t, ts.URL, "a", "", "3")
	if got := hs.log(); got != "1:msg 1,2:msg 2,3:msg 3" {
		t.Fatalf("上游收到 %s", got)
	}
}

// TestHeldCloseHeld：交班（CloseHeld）关掉全部留着的连接，之后成功的尝试也不留；新进程（新的核心）第一次请求新开。
func TestHeldCloseHeld(t *testing.T) {
	hs, up := newHeldServer(t)
	s, ts := heldCore(t, up.URL, time.Minute, 0)
	heldSend(t, ts.URL, "a", "", "1")
	waitHeld(t, s, 1)
	s.CloseHeld()
	select {
	case <-hs.closed:
	case <-time.After(2 * time.Second):
		t.Fatal("交班没关")
	}
	heldSend(t, ts.URL, "a", "", "2")
	waitHeld(t, s, 0)
	_, ts2 := heldCore(t, up.URL, time.Minute, 0) // 换进程：状态不迁移
	heldSend(t, ts2.URL, "a", "", "3")
	if got := hs.log(); got != "1:msg 1,2:msg 2,3:msg 3" {
		t.Fatalf("上游收到 %s", got)
	}
}
