package core

import (
	"bufio"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// 不同节点不共用上游连接（Server.client 按节点 + 世代分客户端）。下面的假上游、假 Reporter 也给 nocontent_test.go 用。

// nodeUp 是假上游转换器：请求头 x-node 写节点编号；tls 不为 nil 时走带档案的连接池（conns）；once 时 Mode.Once。
type nodeUp struct {
	tls  *TLSProfile
	once bool
}

func (nodeUp) Format() string                   { return "n" }
func (u nodeUp) Mode(string, string, bool) Mode { return Mode{Once: u.once} }
func (u nodeUp) Build(_ Input[int], a *Attempt) (*OutRequest, UpstreamReader[int], error) {
	h := Header{{Name: "x-node", Value: a.Node}, {Name: "authorization", Slot: SlotRequired}}
	if u.tls != nil {
		h = append(h, Field{Name: "host", Slot: SlotTransport}, Field{Name: "content-length", Slot: SlotTransport})
	}
	return &OutRequest{Transport: TransportHTTP, Method: "POST", Path: "/up", Header: h, Body: []byte("{}"), TLS: u.tls}, &nodeReader{}, nil
}

// nodeReader：回复按行切（lineFrames），每个非空的行算一个可写出的事件；空回复不报可写出。
type nodeReader struct{}

func (nodeReader) ReadHead(int, Header) Head {
	return Head{Framer: func(r io.Reader) FrameReader { return &lineFrames{r: bufio.NewReader(r)} }}
}

// lineFrames 一行一个事件；最后没有换行的半行也交出。
type lineFrames struct{ r *bufio.Reader }

func (f *lineFrames) Next() (RawEvent, error) {
	b, err := f.r.ReadBytes('\n')
	if len(b) > 0 && (err == nil || errors.Is(err, io.EOF)) {
		return RawEvent{Frame: b}, nil
	}
	return RawEvent{}, err
}
func (nodeReader) Feed(ev RawEvent, out *Step[int]) {
	if len(ev.Frame) > 0 {
		out.Events, out.Flush = append(out.Events, 1), true
	}
}
func (nodeReader) Finish(*Step[int]) bool { return true }
func (nodeReader) Classify(e *ErrReply) Verdict {
	return Verdict{Signal: Signal{Then: Return}, Failure: Failure{Status: e.Status, Message: "x"}}
}

// ejectLog 是只记摘除的 Reporter。
type ejectLog struct {
	mu    sync.Mutex
	nodes []string
	recs  []Record
}

func (r *ejectLog) Eject(node string, _ uint64, _ time.Time, _ string) {
	r.mu.Lock()
	r.nodes = append(r.nodes, node)
	r.mu.Unlock()
}
func (*ejectLog) Meter(string, uint64, []Meter) {}
func (r *ejectLog) Record(rec Record) {
	r.mu.Lock()
	r.recs = append(r.recs, rec)
	r.mu.Unlock()
}
func (*ejectLog) Log(int, string, ...any) {}

func nodeServer(t *testing.T, up Upstream[int, int], rep Reporter, pool Pool, nodes ...Node) *httptest.Server {
	t.Helper()
	s := New(Config[int, int]{Clients: map[string]Client[int, int]{"POST /x": lineEntry{}},
		Upstreams: map[string]Upstream[int, int]{"conv": up}, Callers: anyCaller{}, Credentials: tokenCreds{}, Reporter: rep})
	for i := range nodes {
		nodes[i].Pool, nodes[i].Converter, nodes[i].Weight = "p", "conv", 1
	}
	pool.Name = "p"
	if err := s.Apply(&Snapshot{Pools: []Pool{pool}, Entries: entriesFor("POST /x"), Routes: []Route{{EntryPath: "POST /x", Pool: "p"}}, Nodes: nodes}); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(s.CloseIdle)
	return ts
}

func postX(t *testing.T, url string) (int, string) {
	t.Helper()
	res, err := http.Post(url+"/x", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

// TestNodesOwnConns：两个节点连同一个上游地址，各用各的连接（不带档案走标准库、带档案走 conns 都这样）；
// 同一个节点的连接照样复用。以前所有节点共用一个客户端，4 个请求只用 1 条连接。
func TestNodesOwnConns(t *testing.T) {
	for _, c := range []struct {
		name string
		tls  *TLSProfile
	}{{"标准库", nil}, {"带档案", h1Profile}} {
		t.Run(c.name, func(t *testing.T) {
			var mu sync.Mutex
			byNode := map[string]map[string]bool{} // 节点 → 用过的连接（对方地址）
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				n := r.Header.Get("x-node")
				if byNode[n] == nil {
					byNode[n] = map[string]bool{}
				}
				byNode[n][r.RemoteAddr] = true
				mu.Unlock()
				_, _ = w.Write([]byte("ok"))
			}))
			defer up.Close()
			ts := nodeServer(t, nodeUp{tls: c.tls}, nil, Pool{Retry: RetryPolicy{MaxAttempts: 1}},
				Node{ID: "a", Gen: 1, Endpoint: Endpoint{BaseURL: up.URL}}, Node{ID: "b", Gen: 1, Endpoint: Endpoint{BaseURL: up.URL}})
			for range 6 {
				if st, _ := postX(t, ts.URL); st != 200 {
					t.Fatalf("状态 %d", st)
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if len(byNode["a"]) != 1 || len(byNode["b"]) != 1 {
				t.Fatalf("每个节点要各复用 1 条连接：%v", byNode)
			}
			for addr := range byNode["a"] {
				if byNode["b"][addr] {
					t.Fatalf("节点 a、b 共用了连接 %s", addr)
				}
			}
		})
	}
}

// TestNodeGoneClosesConns：节点从快照里拿掉（或世代变了）以后，它的空闲连接关掉。
func TestNodeGoneClosesConns(t *testing.T) {
	var closed atomic.Int32
	up := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }))
	up.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateClosed {
			closed.Add(1)
		}
	}
	up.Start()
	defer up.Close()
	s := New(Config[int, int]{Clients: map[string]Client[int, int]{"POST /x": lineEntry{}},
		Upstreams: map[string]Upstream[int, int]{"conv": nodeUp{}}, Callers: anyCaller{}, Credentials: tokenCreds{}})
	snap := func(gen uint64) *Snapshot {
		return &Snapshot{Pools: []Pool{{Name: "p", Retry: RetryPolicy{MaxAttempts: 1}}}, Entries: entriesFor("POST /x"), Routes: []Route{{EntryPath: "POST /x", Pool: "p"}},
			Nodes: []Node{{ID: "a", Gen: gen, Pool: "p", Converter: "conv", Weight: 1, Endpoint: Endpoint{BaseURL: up.URL}}}}
	}
	if err := s.Apply(snap(1)); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	if st, _ := postX(t, ts.URL); st != 200 {
		t.Fatal(st)
	}
	if err := s.Apply(snap(1)); err != nil { // 同一个节点：连接留着
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if closed.Load() != 0 {
		t.Fatal("节点还在，连接不该关")
	}
	if err := s.Apply(snap(2)); err != nil { // 删了重建：旧世代的连接关掉
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for closed.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if closed.Load() != 1 {
		t.Fatalf("旧世代的空闲连接要关掉，关了 %d 条", closed.Load())
	}
}

// TestNodeClient：NodeClient 给的就是这个节点的对话请求用的客户端——对话请求用过的连接，业务包拿它发的请求接着复用；
// 别的节点拿到的是另一个。
func TestNodeClient(t *testing.T) {
	var mu sync.Mutex
	var addrs []string // 每个请求的连接（对方地址），按先后
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		addrs = append(addrs, r.RemoteAddr)
		mu.Unlock()
		_, _ = w.Write([]byte("ok"))
	}))
	defer up.Close()
	s := newNodeClientServer()
	if err := s.Apply(nodeClientSnap(up.URL, 1, "a", "b")); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	if st, _ := postX(t, ts.URL); st != 200 { // 对话请求：挑到 a 或 b
		t.Fatal(st)
	}
	mu.Lock()
	first := addrs[0]
	mu.Unlock()
	get := func(id string) *http.Client {
		c, ok := s.NodeClient(id)
		if !ok {
			t.Fatalf("节点 %s 在快照里", id)
		}
		res, err := c.Get(up.URL + "/side")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, res.Body)
		_ = res.Body.Close()
		return c
	}
	ca, cb := get("a"), get("b")
	mu.Lock()
	defer mu.Unlock()
	if ca == cb || len(addrs) != 3 || addrs[1] == addrs[2] || (addrs[1] != first && addrs[2] != first) {
		t.Fatalf("对话请求的那个节点的 NodeClient 要复用它的连接，另一个节点另一条：%v", addrs)
	}
}

// TestNodeClientGone：不在当前快照里（还没有快照、没有这个节点、拿掉了）时给 false；世代变了换一个新的客户端。
func TestNodeClientGone(t *testing.T) {
	s := newNodeClientServer()
	if _, ok := s.NodeClient("a"); ok {
		t.Fatal("还没有快照时要给 false")
	}
	if err := s.Apply(nodeClientSnap("http://127.0.0.1:1", 1, "a", "b")); err != nil {
		t.Fatal(err)
	}
	ca, ok := s.NodeClient("a")
	if !ok {
		t.Fatal("节点 a 在快照里")
	}
	if c, _ := s.NodeClient("a"); c != ca {
		t.Fatal("同一个节点要给同一个客户端")
	}
	if _, ok := s.NodeClient("nope"); ok {
		t.Fatal("不在快照里的节点要给 false")
	}
	if err := s.Apply(nodeClientSnap("http://127.0.0.1:1", 2, "a")); err != nil {
		t.Fatal(err)
	}
	if c, ok := s.NodeClient("a"); !ok || c == ca {
		t.Fatal("世代变了要换一个客户端")
	}
	if _, ok := s.NodeClient("b"); ok {
		t.Fatal("拿掉的节点要给 false")
	}
}

func newNodeClientServer() *Server[int, int] {
	return New(Config[int, int]{Clients: map[string]Client[int, int]{"POST /x": lineEntry{}},
		Upstreams: map[string]Upstream[int, int]{"conv": nodeUp{}}, Callers: anyCaller{}, Credentials: tokenCreds{}})
}

func nodeClientSnap(base string, gen uint64, ids ...string) *Snapshot {
	sn := &Snapshot{Pools: []Pool{{Name: "p", Retry: RetryPolicy{MaxAttempts: 1}}}, Entries: entriesFor("POST /x"), Routes: []Route{{EntryPath: "POST /x", Pool: "p"}}}
	for _, id := range ids {
		sn.Nodes = append(sn.Nodes, Node{ID: id, Gen: gen, Pool: "p", Converter: "conv", Weight: 1, Endpoint: Endpoint{BaseURL: base}})
	}
	return sn
}
