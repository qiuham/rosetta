package app

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"rosetta/core"
)

// 交班（设计稿 5.8 正常排空）时，正在走 WebSocket 上游的长流不被打断：客户端那条连接在请求做完前一直算“忙”，
// 排空等它做完；上游的 WebSocket 是这个请求自己开的，请求做完才关。
func TestDrainKeepsWebSocketStream(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := core.AcceptWebSocket(w, r, true, nil)
		if err != nil {
			return
		}
		defer func() { _ = c.Close() }()
		if _, _, err := c.ReadMessage(); err != nil {
			return
		}
		for i := range n {
			time.Sleep(60 * time.Millisecond)
			if c.WriteMessage(core.WSText, []byte(strconv.Itoa(i))) != nil {
				return
			}
		}
		_ = c.WriteMessage(core.WSText, []byte("done"))
		_, _, _ = c.ReadMessage() // 等核心关
	}))
	defer up.Close()
	drainKeeps(t, up, drainUp{})
}

// 带 TLS 档案的 HTTP/2 上游（utls 握手 + x/net/http2）：交班时长流照样写完，上游连接不被关。
func TestDrainKeepsHTTP2Stream(t *testing.T) {
	up := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 {
			http.Error(w, "要 HTTP/2", http.StatusBadRequest)
			return
		}
		fl := w.(http.Flusher)
		for i := range n {
			time.Sleep(60 * time.Millisecond)
			_, _ = io.WriteString(w, strconv.Itoa(i)+"\n")
			fl.Flush()
		}
		_, _ = io.WriteString(w, "done\n")
	}))
	up.EnableHTTP2 = true
	up.StartTLS()
	defer up.Close()
	drainKeeps(t, up, drainUp{h2: true})
}

const n = 10

func drainKeeps(t *testing.T, up *httptest.Server, conv drainUp) {
	t.Helper()
	cl := up.Client()
	s := core.New(core.Config[int, int]{Clients: map[string]core.Client[int, int]{"x": drainEntry{}},
		Upstreams: map[string]core.Upstream[int, int]{"ws": conv}, Callers: drainCaller{}, Credentials: drainCreds{},
		HTTPClient: func(core.Endpoint) *http.Client { return cl }})
	if err := s.Apply(&core.Snapshot{Pools: []core.Pool{{Name: "p", Retry: core.RetryPolicy{MaxAttempts: 1}}},
		Nodes:   []core.Node{{ID: "a", Pool: "p", Converter: "ws", Weight: 1, Endpoint: core.Endpoint{BaseURL: up.URL}}},
		Entries: []core.Entry{{Path: "POST /x", Client: "x"}}, Routes: []core.Route{{EntryPath: "POST /x", Pool: "p"}}}); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cs := &conns{m: map[net.Conn]connState{}}
	hs := &http.Server{ConnState: cs.hook, Handler: s.Handler()}
	go func() { _ = hs.Serve(ln) }()
	defer hs.Close()

	got := make(chan string, 1)
	var first atomic.Bool
	go func() {
		res, err := http.Post("http://"+ln.Addr().String()+"/x", "application/json", strings.NewReader("{}"))
		if err != nil {
			got <- err.Error()
			return
		}
		defer func() { _ = res.Body.Close() }()
		b := make([]byte, 2)
		if _, err := io.ReadFull(res.Body, b); err == nil {
			first.Store(true)
		}
		rest, _ := io.ReadAll(res.Body)
		got <- string(b) + string(rest)
	}()
	for !first.Load() {
		time.Sleep(10 * time.Millisecond)
	}
	done := make(chan int, 1)
	go func() { done <- cs.drain(ln, 200*time.Millisecond, 5*time.Second) }()
	want := ""
	for i := range n {
		want += strconv.Itoa(i) + "\n"
	}
	if g := <-got; g != want {
		t.Fatalf("交班时流被打断：%q，要 %q", g, want)
	}
	if left := <-done; left != 0 {
		t.Fatalf("还剩 %d 条连接", left)
	}
}

// drainUp 是测试用的上游转换器：WebSocket，或带 TLS 档案的 HTTP/2（h2 为真；回复一行一个事件）。
type drainUp struct{ h2 bool }

// drainTLS 是测试用的 TLS 档案（形状照 Codex：rustls 的套件、打乱扩展、报 h2）；谈成 h2 时跑 x/net/http2。
var drainTLS = &core.TLSProfile{SupportedVersions: []uint16{0x0304, 0x0303}, CipherSuites: []uint16{0x1302, 0x1301, 0x1303, 0xc02c, 0xc02b},
	Extensions: []uint16{43, 10, 0, 51, 45, 11, 23, 13, 16}, ShuffleExtensions: true, Curves: []uint16{0x11ec, 0x001d, 0x0017},
	KeyShareGroups: []uint16{0x11ec, 0x001d}, SignatureAlgorithms: []uint16{0x0503, 0x0403, 0x0804, 0x0401},
	ALPNProtocols: []string{"h2", "http/1.1"}, PointFormats: []uint16{0}, PSKModes: []uint16{1}}

func (drainUp) Format() string                      { return "ws" }
func (drainUp) Mode(string, string, bool) core.Mode { return core.Mode{} }
func (u drainUp) Build(core.Input[int], *core.Attempt) (*core.OutRequest, core.UpstreamReader[int], error) {
	h := core.Header{{Name: "authorization", Slot: core.SlotRequired}}
	if u.h2 {
		return &core.OutRequest{Transport: core.TransportHTTP, Method: "POST", Path: "/", Body: []byte("go"), Header: h,
			TLS: drainTLS}, &drainReader{lines: true}, nil
	}
	return &core.OutRequest{Transport: core.TransportWebSocket, Path: "/", Body: []byte("go"), Header: h}, &drainReader{}, nil
}

type drainReader struct{ done, lines bool }

func (r *drainReader) ReadHead(int, core.Header) core.Head {
	if r.lines {
		return core.Head{Framer: lineFrames}
	}
	return core.Head{}
}

// lineFrames 一行一个事件（不含换行）。
func lineFrames(rd io.Reader) core.FrameReader { return &lineReader{br: bufio.NewReader(rd)} }

type lineReader struct{ br *bufio.Reader }

func (l *lineReader) Next() (core.RawEvent, error) {
	s, err := l.br.ReadString('\n')
	if err != nil {
		return core.RawEvent{}, err
	}
	return core.RawEvent{Frame: []byte(strings.TrimSuffix(s, "\n"))}, nil
}
func (r *drainReader) Feed(ev core.RawEvent, out *core.Step[int]) {
	if string(ev.Frame) == "done" {
		r.done, out.Done = true, true
		return
	}
	v, _ := strconv.Atoi(string(ev.Frame))
	out.Events, out.Flush = append(out.Events, v), true
}
func (r *drainReader) Finish(*core.Step[int]) bool { return r.done }
func (r *drainReader) Classify(e *core.ErrReply) core.Verdict {
	return core.Verdict{Failure: core.Failure{Status: e.Status}}
}

type drainEntry struct{}

func (drainEntry) Format() string { return "x" }
func (drainEntry) Inspect(*core.Req) (core.Inspect, error) {
	return core.Inspect{ClientStream: true}, nil
}
func (drainEntry) Decode(*core.Req) (*int, error)             { v := 0; return &v, nil }
func (drainEntry) Writer(core.Inspect) core.ClientWriter[int] { return drainWriter{} }

type drainWriter struct{}

func (drainWriter) Head(core.Out, int, core.Header) error { return nil }
func (drainWriter) Write(o core.Out, evs []int) error {
	var b []byte
	for _, e := range evs {
		b = append(strconv.AppendInt(b, int64(e), 10), '\n')
	}
	return o.Write(b)
}
func (drainWriter) WriteRaw(core.Out, core.RawEvent) error { return nil }
func (drainWriter) Fail(o core.Out, f core.Failure) error {
	o.Head(f.Status, nil)
	return o.Write([]byte(f.Message))
}
func (drainWriter) StreamError(o core.Out, f core.Failure) error {
	return o.Write([]byte("ERR " + f.Message))
}
func (drainWriter) Finish(core.Out) error { return nil }

type drainCaller struct{}

func (drainCaller) Lookup(*http.Request, *core.Entry) (core.Caller, *core.Failure) {
	return core.Caller{Name: "c"}, nil
}

type drainCreds struct{}

func (drainCreds) Get(context.Context, string, uint64) (core.Credential, error) {
	return core.Credential{Version: 1, Header: core.Header{{Name: "authorization", Value: "Bearer t"}}}, nil
}
func (drainCreds) Invalid(context.Context, string, uint64, uint64) core.InvalidResult {
	return core.InvalidResult{Kind: core.NoRefresh}
}
