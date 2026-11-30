package core

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// ---- 连接本身：收发、压缩、分片、ping、关闭 ----

// wsEcho 是一个 WebSocket 回声服务：收到什么回什么；收到 "ping-me" 先发一个 ping 再回；收到 "frag" 回一条分三片的消息。
func wsEcho(t *testing.T, deflate bool) *httptest.Server {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := AcceptWebSocket(w, r, deflate, Header{{Name: "x-srv", Value: "1"}})
		if err != nil {
			return
		}
		defer func() { _ = c.Close() }()
		for {
			k, p, err := c.ReadMessage()
			if err != nil {
				return
			}
			switch string(p) {
			case "ping-me":
				if err := c.writeFrame(opPing, []byte("x"), false); err != nil {
					return
				}
			case "frag":
				// 三片：文本 "ab"（FIN=0）、ping（夹在中间）、续片 "cd"（FIN=0）、续片 "ef"（FIN=1）；服务端不加掩码。
				raw := []byte{0x01, 2, 'a', 'b', 0x89, 0, 0x00, 2, 'c', 'd', 0x80, 2, 'e', 'f'}
				if _, err := c.NetConn().Write(raw); err != nil {
					return
				}
				continue
			}
			if err := c.WriteMessage(k, p); err != nil {
				return
			}
		}
	}))
	t.Cleanup(ts.Close)
	return ts
}

func wsTransportFields() Header {
	return Header{{Name: "Host", Slot: SlotTransport}, {Name: "Connection", Slot: SlotTransport}, {Name: "Upgrade", Slot: SlotTransport},
		{Name: "Sec-WebSocket-Version", Slot: SlotTransport}, {Name: "Sec-WebSocket-Key", Slot: SlotTransport}}
}

func TestWSRoundTrip(t *testing.T) {
	for _, deflate := range []bool{false, true} {
		wsRoundTrip(t, deflate)
	}
}

func wsRoundTrip(t *testing.T, deflate bool) {
	{
		ts := wsEcho(t, deflate)
		h := append(wsTransportFields(), Field{Name: "sec-websocket-extensions", Value: "permessage-deflate; client_max_window_bits"})
		c, res, err := dialerOf(nil).dialWS(context.Background(), ts.URL+"/x", h, nil)
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != 101 || res.Header.Get("x-srv") != "1" || c.deflate != deflate {
			t.Fatalf("握手：%d %v 压缩 %v", res.Status, res.Header, c.deflate)
		}
		big := bytes.Repeat([]byte(`{"type":"response.output_text.delta","delta":"你好"}`), 4000) // 约 200 KB
		msgs := [][]byte{[]byte("one"), big, []byte(""), []byte("two"), big}
		for _, m := range msgs {
			if err := c.WriteMessage(WSText, m); err != nil {
				t.Fatal(err)
			}
			k, p, err := c.ReadMessage()
			if err != nil || k != WSText || !bytes.Equal(p, m) {
				t.Fatalf("压缩 %v：回声不对（%d 字节，%v）", deflate, len(p), err)
			}
		}
		if err := c.WriteMessage(WSBinary, []byte{0, 1, 2}); err != nil {
			t.Fatal(err)
		}
		if k, p, err := c.ReadMessage(); err != nil || k != WSBinary || !bytes.Equal(p, []byte{0, 1, 2}) {
			t.Fatalf("二进制回声不对：%v", err)
		}
		wsControlChecks(t, c)
		_ = c.Close()
	}
}

// wsControlChecks：ping 自动回 pong；分片拼起来；消息上限。
func wsControlChecks(t *testing.T, c *WSConn) {
	{
		// ping 自动回 pong，不交给调用方。
		_ = c.WriteMessage(WSText, []byte("ping-me"))
		if _, p, err := c.ReadMessage(); err != nil || string(p) != "ping-me" {
			t.Fatalf("ping 以后的消息不对：%q %v", p, err)
		}
		// 分片的消息拼起来，中间的 ping 不打断。
		_ = c.WriteMessage(WSText, []byte("frag"))
		if _, p, err := c.ReadMessage(); err != nil || string(p) != "abcdef" {
			t.Fatalf("分片拼不对：%q %v", p, err)
		}
		// 消息上限。
		c.SetMaxMessage(10)
		_ = c.WriteMessage(WSText, []byte("0123456789abc"))
		if _, _, err := c.ReadMessage(); err == nil {
			t.Fatal("超过上限的消息应该报错")
		}
	}
}

// 对方发关闭帧：ReadMessage 回 *WSCloseError，并回一个关闭帧。
func TestWSCloseFrame(t *testing.T) {
	got := make(chan int, 1)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := AcceptWebSocket(w, r, false, nil)
		if err != nil {
			return
		}
		_ = c.writeClose(4000, "bye")
		_, _, err = c.ReadMessage()
		var ce *WSCloseError
		if errors.As(err, &ce) {
			got <- ce.Code
		} else {
			got <- -1
		}
		_ = c.Close()
	}))
	defer ts.Close()
	c, _, err := dialerOf(nil).dialWS(context.Background(), ts.URL, wsTransportFields(), nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = c.ReadMessage()
	var ce *WSCloseError
	if !errors.As(err, &ce) || ce.Code != 4000 || ce.Reason != "bye" {
		t.Fatalf("要关闭帧 4000 bye，得到 %v", err)
	}
	if code := <-got; code != 4000 {
		t.Fatalf("回的关闭帧 %d，要照原样回 4000", code)
	}
}

// ---- 握手：头的顺序、经代理、TLS 不带 ALPN ----

// rawWSServer 收握手的原始字节，回 101，之后照回声。返回收到的握手字节。
func rawWSServer(t *testing.T) (string, <-chan []byte) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	got := make(chan []byte, 4)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer func() { _ = c.Close() }()
				br := bufio.NewReader(c)
				var raw bytes.Buffer
				key := ""
				for {
					l, err := br.ReadString('\n')
					if err != nil {
						return
					}
					raw.WriteString(l)
					if l == "\r\n" {
						break
					}
					if k, v, ok := strings.Cut(strings.TrimRight(l, "\r\n"), ":"); ok && strings.EqualFold(k, "Sec-WebSocket-Key") {
						key = strings.TrimSpace(v)
					}
				}
				got <- raw.Bytes()
				_, _ = io.WriteString(c, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: "+wsAccept(key)+"\r\n\r\n")
				ws := newWSConn(c, br, false, wsExt{})
				for {
					k, p, err := ws.ReadMessage()
					if err != nil {
						return
					}
					_ = ws.WriteMessage(k, p)
				}
			}(c)
		}
	}()
	return ln.Addr().String(), got
}

// 握手的头照转换器给的顺序和大小写写；传输头的值由核心填；Host 不带默认端口。
func TestWSHandshakeOrder(t *testing.T) {
	addr, got := rawWSServer(t)
	h := Header{{Name: "Host", Slot: SlotTransport}, {Name: "Connection", Slot: SlotTransport}, {Name: "Upgrade", Slot: SlotTransport},
		{Name: "Sec-WebSocket-Version", Slot: SlotTransport}, {Name: "Sec-WebSocket-Key", Slot: SlotTransport},
		{Name: "authorization", Value: "Bearer t"}, {Name: "user-agent", Value: "ua/1"}, {Name: "x-b", Value: "2"},
		{Name: "openai-beta", Value: "b"}, {Name: "sec-websocket-extensions", Value: "permessage-deflate; client_max_window_bits"}}
	c, _, err := dialerOf(nil).dialWS(context.Background(), "http://"+addr+"/backend-api/codex/responses", h, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	raw := string(<-got)
	lines := strings.Split(strings.TrimSuffix(raw, "\r\n\r\n"), "\r\n")
	want := []string{"GET /backend-api/codex/responses HTTP/1.1", "Host: " + addr, "Connection: Upgrade", "Upgrade: websocket",
		"Sec-WebSocket-Version: 13", "Sec-WebSocket-Key: ", "authorization: Bearer t", "user-agent: ua/1", "x-b: 2", "openai-beta: b",
		"sec-websocket-extensions: permessage-deflate; client_max_window_bits"}
	if len(lines) != len(want) {
		t.Fatalf("头的行数 %d，要 %d：\n%s", len(lines), len(want), raw)
	}
	for i := range want {
		if !strings.HasPrefix(lines[i], want[i]) {
			t.Errorf("第 %d 行 %q，要 %q", i, lines[i], want[i])
		}
	}
	// 没占位的传输头排在最前（标准顺序）。
	_, _, err = dialerOf(nil).dialWS(context.Background(), "http://"+addr+"/", Header{{Name: "x-a", Value: "1"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	raw = string(<-got)
	if !strings.HasPrefix(raw, "GET / HTTP/1.1\r\nHost: "+addr+"\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: ") ||
		!strings.HasSuffix(raw, "x-a: 1\r\n\r\n") {
		t.Fatalf("没占位时的顺序不对：\n%s", raw)
	}
	if got := writeWSHead("/", Header{{Name: "Host", Slot: SlotTransport}}, map[string]string{"host": "chatgpt.com"}); !bytes.Contains(got, []byte("Host: chatgpt.com\r\n")) {
		t.Fatalf("Host：%s", got)
	}
}

// 经 HTTP 代理（CONNECT）时，握手的头照样按顺序写；CONNECT 只带 Host。
func TestWSThroughProxy(t *testing.T) {
	addr, got := rawWSServer(t)
	pln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pln.Close() }()
	connect := make(chan string, 1)
	go func() {
		c, err := pln.Accept()
		if err != nil {
			return
		}
		br := bufio.NewReader(c)
		var head bytes.Buffer
		for {
			l, err := br.ReadString('\n')
			if err != nil {
				return
			}
			head.WriteString(l)
			if l == "\r\n" {
				break
			}
		}
		connect <- head.String()
		up, err := net.Dial("tcp", addr)
		if err != nil {
			return
		}
		_, _ = io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n")
		go func() { _, _ = io.Copy(up, br) }()
		_, _ = io.Copy(c, up)
	}()
	d := dialerOf(nil)
	d.proxy = func(*http.Request) (*url.URL, error) { return url.Parse("http://" + pln.Addr().String()) }
	h := append(wsTransportFields(), Field{Name: "x-z", Value: "1"}, Field{Name: "x-a", Value: "2"})
	c, _, err := d.dialWS(context.Background(), "http://"+addr+"/p", h, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if s := <-connect; s != "CONNECT "+addr+" HTTP/1.1\r\nHost: "+addr+"\r\n\r\n" {
		t.Fatalf("CONNECT 的头：%q", s)
	}
	if raw := string(<-got); !strings.HasSuffix(raw, "x-z: 1\r\nx-a: 2\r\n\r\n") {
		t.Fatalf("经代理的握手顺序不对：\n%s", raw)
	}
	if err := c.WriteMessage(WSText, []byte("hi")); err != nil {
		t.Fatal(err)
	}
	if _, p, err := c.ReadMessage(); err != nil || string(p) != "hi" {
		t.Fatalf("经代理收发：%q %v", p, err)
	}
}

// TLS 握手不带 ALPN（WebSocket 只走 HTTP/1.1）。
func TestWSTLSNoALPN(t *testing.T) {
	alpn := make(chan string, 1)
	ts := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		alpn <- r.TLS.NegotiatedProtocol + "|" + strconv.Itoa(r.ProtoMajor)
		c, err := AcceptWebSocket(w, r, false, nil)
		if err == nil {
			_ = c.Close()
		}
	}))
	ts.EnableHTTP2 = true
	ts.StartTLS()
	defer ts.Close()
	d := dialerOf(ts.Client())
	c, _, err := d.dialWS(context.Background(), ts.URL+"/", wsTransportFields(), nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = c.Close()
	if got := <-alpn; got != "|1" {
		t.Fatalf("协商的 ALPN|协议：%s，要不带 ALPN、HTTP/1.1", got)
	}
}

// ---- 核心走 WebSocket：完整的一次尝试 ----

// wsTestUp 是测试用的上游转换器：握手头带凭据槽；先发 "hello"；收到 "warm" 再发 "go"；"ev:N" 交出事件 N；
// "done" 读完；"fail" 流里失败。握手回 429 时换节点。
type wsTestUp struct{}

func (wsTestUp) Format() string                 { return "ws" }
func (wsTestUp) Mode(string, string, bool) Mode { return Mode{} }
func (wsTestUp) Build(_ Input[int], a *Attempt) (*OutRequest, UpstreamReader[int], error) {
	h := append(wsTransportFields(), Field{Name: "authorization", Slot: SlotRequired}, Field{Name: "x-node", Value: a.Node},
		Field{Name: "sec-websocket-extensions", Value: "permessage-deflate; client_max_window_bits"})
	return &OutRequest{Transport: TransportWebSocket, Path: "/ws", Header: h, Body: []byte("hello")}, &wsTestReader{}, nil
}

type wsTestReader struct{ done bool }

func (r *wsTestReader) ReadHead(int, Header) Head { return Head{} }
func (r *wsTestReader) Feed(ev RawEvent, out *Step[int]) {
	s := string(ev.Frame)
	switch {
	case s == "warm":
		out.Send = append(out.Send, []byte("go"))
	case strings.HasPrefix(s, "ev:"):
		n, _ := strconv.Atoi(s[3:])
		out.Events, out.Flush = append(out.Events, n), true
	case s == "done":
		r.done, out.Done = true, true
	case s == "fail":
		out.Failure = &Failure{Status: 500, Message: "流里失败"}
	}
}
func (r *wsTestReader) Finish(*Step[int]) bool { return r.done }
func (r *wsTestReader) Classify(e *ErrReply) Verdict {
	sig := Signal{Then: Return}
	if e.Status == 429 {
		sig = Signal{Then: RetryOther, Reason: "429"}
	}
	return Verdict{Signal: sig, Failure: Failure{Status: e.Status, Message: string(e.Body)}}
}

// lineEntry 的写者把事件写成一行一个数；失败写状态码和文字。
type lineEntry struct{}

func (lineEntry) Format() string                   { return "x" }
func (lineEntry) Inspect(*Req) (Inspect, error)    { return Inspect{ClientStream: true}, nil }
func (lineEntry) Decode(*Req) (*int, error)        { v := 1; return &v, nil }
func (lineEntry) Writer(Inspect) ClientWriter[int] { return lineWriter{} }

type lineWriter struct{}

func (lineWriter) Head(Out, int, Header) error { return nil }
func (lineWriter) Write(o Out, evs []int) error {
	var b []byte
	for _, e := range evs {
		b = strconv.AppendInt(b, int64(e), 10)
		b = append(b, '\n')
	}
	return o.Write(b)
}
func (lineWriter) WriteRaw(Out, RawEvent) error { return nil }
func (lineWriter) Fail(o Out, f Failure) error {
	o.Head(f.Status, nil)
	return o.Write([]byte(f.Message))
}
func (lineWriter) StreamError(o Out, f Failure) error { return o.Write([]byte("ERR " + f.Message)) }
func (lineWriter) Finish(Out) error                   { return nil }

type tokenCreds struct{}

func (tokenCreds) Get(context.Context, string, uint64) (Credential, error) {
	return Credential{Version: 1, Header: Header{{Name: "authorization", Value: "Bearer t"}}}, nil
}
func (tokenCreds) Invalid(context.Context, string, uint64, uint64) InvalidResult {
	return InvalidResult{Kind: NoRefresh}
}

// wsUpstream 是假上游：每个节点一个处理函数（按 x-node 头分），收到的消息记下来。
type wsUpstream struct {
	mu   sync.Mutex
	got  map[string][]string
	hdr  map[string]http.Header
	gone chan string // 连接断了（服务端读到错误）时送节点名
}

func newWSUpstream(t *testing.T, script map[string]func(c *WSConn, w http.ResponseWriter, r *http.Request) bool) (*wsUpstream, string) {
	u := &wsUpstream{got: map[string][]string{}, hdr: map[string]http.Header{}, gone: make(chan string, 8)}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		node := r.Header.Get("x-node")
		u.mu.Lock()
		u.hdr[node] = r.Header.Clone()
		u.mu.Unlock()
		f := script[node]
		if r.URL.Path != "/base/ws" {
			http.Error(w, "路径不对", 404)
			return
		}
		if !f(nil, w, r) { // 不升级：处理函数自己回了
			return
		}
		c, err := AcceptWebSocket(w, r, true, nil)
		if err != nil {
			return
		}
		defer func() { _ = c.Close() }()
		go func() {
			for {
				_, p, err := c.ReadMessage()
				if err != nil {
					u.gone <- node
					return
				}
				u.mu.Lock()
				u.got[node] = append(u.got[node], string(p))
				u.mu.Unlock()
			}
		}()
		f(c, w, r)
	}))
	t.Cleanup(ts.Close)
	return u, ts.URL + "/base"
}

func (u *wsUpstream) messages(node string) []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]string(nil), u.got[node]...)
}

func wsCoreServer(t *testing.T, base string, nodes []string, to Timeouts) *httptest.Server {
	s := New(Config[int, int]{Clients: map[string]Client[int, int]{"POST /x": lineEntry{}},
		Upstreams: map[string]Upstream[int, int]{"conv": wsTestUp{}}, Callers: anyCaller{}, Credentials: tokenCreds{}})
	snap := &Snapshot{Pools: []Pool{{Name: "p", Retry: RetryPolicy{MaxAttempts: 3}, Timeouts: to}}, Entries: entriesFor("POST /x"), Routes: []Route{{EntryPath: "POST /x", Pool: "p"}}}
	for _, n := range nodes {
		snap.Nodes = append(snap.Nodes, Node{ID: n, Pool: "p", Converter: "conv", Weight: 1, Endpoint: Endpoint{BaseURL: base}})
	}
	if err := s.Apply(snap); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	return ts
}

func post(t *testing.T, url string) (int, string) {
	t.Helper()
	res, err := http.Post(url, "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	return res.StatusCode, string(b)
}

// 正常：握手带凭据和转换器的头，先发 Body，读者要再发的消息照发，事件写给客户端，done 时读完。
func TestWSAttempt(t *testing.T) {
	u, base := newWSUpstream(t, map[string]func(*WSConn, http.ResponseWriter, *http.Request) bool{
		"a": func(c *WSConn, _ http.ResponseWriter, _ *http.Request) bool {
			if c == nil {
				return true
			}
			for _, m := range []string{"warm", "ev:1", "ev:2", "done"} {
				time.Sleep(20 * time.Millisecond)
				_ = c.WriteMessage(WSText, []byte(m))
			}
			time.Sleep(100 * time.Millisecond)
			return true
		}})
	ts := wsCoreServer(t, base, []string{"a"}, Timeouts{})
	st, body := post(t, ts.URL+"/x")
	if st != 200 || body != "1\n2\n" {
		t.Fatalf("回复 %d %q", st, body)
	}
	if got := u.messages("a"); strings.Join(got, ",") != "hello,go" {
		t.Fatalf("上游收到 %v，要 hello,go", got)
	}
	if h := u.hdr["a"]; h.Get("Authorization") != "Bearer t" || h.Get("Sec-WebSocket-Extensions") == "" {
		t.Fatalf("握手头：%v", h)
	}
	select {
	case <-u.gone: // 读完以后核心关连接
	case <-time.After(2 * time.Second):
		t.Fatal("读完以后连接没关")
	}
}

// 握手失败（429）：读者判换节点，换到 b 成功。
func TestWSHandshakeFailRetryOther(t *testing.T) {
	_, base := newWSUpstream(t, map[string]func(*WSConn, http.ResponseWriter, *http.Request) bool{
		"a": func(_ *WSConn, w http.ResponseWriter, _ *http.Request) bool {
			http.Error(w, "限流", 429)
			return false
		},
		"b": func(c *WSConn, _ http.ResponseWriter, _ *http.Request) bool {
			if c != nil {
				_ = c.WriteMessage(WSText, []byte("ev:7"))
				_ = c.WriteMessage(WSText, []byte("done"))
				time.Sleep(50 * time.Millisecond)
			}
			return true
		}})
	// 只有 a 时：回 429 和上游的错误文字。
	ts := wsCoreServer(t, base, []string{"a"}, Timeouts{})
	if st, body := post(t, ts.URL+"/x"); st != 429 || !strings.Contains(body, "限流") {
		t.Fatalf("只有 a：%d %q", st, body)
	}
	ts = wsCoreServer(t, base, []string{"a", "b"}, Timeouts{})
	for range 3 { // 挑节点轮转：不管先挑谁，都落到 b
		if st, body := post(t, ts.URL+"/x"); st != 200 || body != "7\n" {
			t.Fatalf("换节点：%d %q", st, body)
		}
	}
}

// 中途断开（TCP 直接断）：写过内容以后，客户端收到流里的错误；没写过时回 502。
func TestWSDropped(t *testing.T) {
	_, base := newWSUpstream(t, map[string]func(*WSConn, http.ResponseWriter, *http.Request) bool{
		"a": func(c *WSConn, _ http.ResponseWriter, _ *http.Request) bool {
			if c != nil {
				_ = c.WriteMessage(WSText, []byte("ev:1"))
				time.Sleep(30 * time.Millisecond)
				_ = c.NetConn().Close()
			}
			return true
		},
		"b": func(c *WSConn, _ http.ResponseWriter, _ *http.Request) bool {
			if c != nil {
				_ = c.NetConn().Close()
			}
			return true
		}})
	ts := wsCoreServer(t, base, []string{"a"}, Timeouts{})
	if st, body := post(t, ts.URL+"/x"); st != 200 || !strings.HasPrefix(body, "1\nERR ") {
		t.Fatalf("写过内容后断开：%d %q", st, body)
	}
	ts = wsCoreServer(t, base, []string{"b"}, Timeouts{})
	if st, body := post(t, ts.URL+"/x"); st != 502 {
		t.Fatalf("没写内容就断开：%d %q", st, body)
	}
}

// 上游发关闭帧（没到 done）：算读完，读者说不完整 → 截断。
func TestWSUpstreamClose(t *testing.T) {
	_, base := newWSUpstream(t, map[string]func(*WSConn, http.ResponseWriter, *http.Request) bool{
		"a": func(c *WSConn, _ http.ResponseWriter, _ *http.Request) bool {
			if c != nil {
				_ = c.WriteMessage(WSText, []byte("ev:1"))
				_ = c.CloseWith(1000, "")
			}
			return true
		}})
	ts := wsCoreServer(t, base, []string{"a"}, Timeouts{})
	if st, body := post(t, ts.URL+"/x"); st != 200 || body != "1\nERR 上游的流没结束就断了" {
		t.Fatalf("%d %q", st, body)
	}
}

// 客户端断开：核心关掉上游的 WebSocket。
func TestWSClientDisconnect(t *testing.T) {
	u, base := newWSUpstream(t, map[string]func(*WSConn, http.ResponseWriter, *http.Request) bool{
		"a": func(c *WSConn, _ http.ResponseWriter, _ *http.Request) bool {
			if c != nil {
				_ = c.WriteMessage(WSText, []byte("ev:1"))
				time.Sleep(3 * time.Second)
			}
			return true
		}})
	ts := wsCoreServer(t, base, []string{"a"}, Timeouts{})
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "POST", ts.URL+"/x", strings.NewReader("{}"))
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 2)
	if _, err := io.ReadFull(res.Body, b); err != nil || string(b) != "1\n" {
		t.Fatalf("先收到 1：%q %v", b, err)
	}
	cancel()
	_ = res.Body.Close()
	select {
	case <-u.gone:
	case <-time.After(2 * time.Second):
		t.Fatal("客户端断开以后上游的连接没关")
	}
}

// 超时：上游一直不给可写出的内容，到首字节上限回 504，连接关掉。
func TestWSTimeout(t *testing.T) {
	u, base := newWSUpstream(t, map[string]func(*WSConn, http.ResponseWriter, *http.Request) bool{
		"a": func(c *WSConn, _ http.ResponseWriter, _ *http.Request) bool {
			if c != nil {
				_ = c.WriteMessage(WSText, []byte("warm"))
				time.Sleep(2 * time.Second)
			}
			return true
		}})
	ts := wsCoreServer(t, base, []string{"a"}, Timeouts{FirstByte: 300 * time.Millisecond})
	t0 := time.Now()
	if st, _ := post(t, ts.URL+"/x"); st != 504 {
		t.Fatalf("要 504，得到 %d", st)
	}
	if d := time.Since(t0); d > 1500*time.Millisecond {
		t.Fatalf("超时太久：%v", d)
	}
	select {
	case <-u.gone:
	case <-time.After(2 * time.Second):
		t.Fatal("超时以后上游的连接没关")
	}
}

// 转换器没指定传输：回 500，不发。HTTP 回复里要发消息：回 500。
func TestTransportRequired(t *testing.T) {
	ts := guardServer(t, noTransportUp{}, nil)
	if st, body := post(t, ts.URL+"/x"); st != 500 || !strings.Contains(body, "没指定传输") {
		t.Fatalf("%d %q", st, body)
	}
}

type noTransportUp struct{}

func (noTransportUp) Format() string                 { return "x" }
func (noTransportUp) Mode(string, string, bool) Mode { return Mode{} }
func (noTransportUp) Build(Input[int], *Attempt) (*OutRequest, UpstreamReader[int], error) {
	return &OutRequest{Method: "POST", Path: "/"}, &wsTestReader{}, nil
}

// 握手的头不许写传输管的值、凭据和槽对不上都不发。
func TestWSHeaderRules(t *testing.T) {
	cred := Header{{Name: "authorization", Value: "x"}}
	for _, h := range []Header{
		{{Name: "Upgrade", Value: "websocket"}},                                           // 传输头写了值
		{{Name: "Sec-WebSocket-Key", Value: "k"}},                                         // 同上
		{{Name: "Content-Length", Slot: SlotTransport}},                                   // HTTP 的传输头不能在 WebSocket 里占位
		{{Name: "x-a", Value: "1"}},                                                       // 凭据里的 authorization 没有槽
		{{Name: "x-b", Slot: SlotTransport}, {Name: "authorization", Slot: SlotRequired}}, // 不是传输头
	} {
		if _, err := fillHeader(h, cred, isWSTransportHeader); err == nil {
			t.Errorf("%v 应该报错", h)
		}
	}
}
