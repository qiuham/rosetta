package core

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// 带 TLS 档案的 HTTP 请求（conns.go、h1.go、dial.go）：头的顺序、TLS 档案、HTTP/2（x/net/http2 跑在档案的 TLS 上）的
// 流控、并发、复用、代理、握手失败。
// 连接层和官方样本的逐项对照在 sdk/testkit（conn_profiles_test.go）和各转换器的第四关里。

// testProfile 是测试用的档案（形状照 Codex：rustls 的套件、打乱扩展、报 h2 和 http/1.1）。
var testProfile = &TLSProfile{SupportedVersions: []uint16{0x0304, 0x0303},
	CipherSuites: []uint16{0x1302, 0x1301, 0x1303, 0xc02c, 0xc02b, 0xcca9, 0xc030, 0xc02f, 0xcca8, 0x00ff},
	Extensions:   []uint16{43, 10, 0, 51, 45, 11, 35, 23, 5, 13, 16}, ShuffleExtensions: true,
	Curves: []uint16{0x11ec, 0x001d, 0x0017, 0x0018}, KeyShareGroups: []uint16{0x11ec, 0x001d},
	SignatureAlgorithms: []uint16{0x0503, 0x0403, 0x0603, 0x0807, 0x0806, 0x0805, 0x0804, 0x0601, 0x0501, 0x0401},
	ALPNProtocols:       []string{"h2", "http/1.1"}, PointFormats: []uint16{0}, PSKModes: []uint16{1}}

// h1Profile 是只走 HTTP/1.1 的档案（ALPN 只报 http/1.1）。
var h1Profile = func() *TLSProfile {
	t := testProfile.Clone()
	t.ALPNProtocols = []string{"http/1.1"}
	return t
}()

var orderedHeader = Header{
	{Name: "version", Value: "1.0"},
	{Name: "x-b", Value: "2"},
	{Name: "x-a", Value: "1"},
	{Name: "x-a", Value: "1b"},
	{Name: "authorization", Value: "Bearer k"},
	{Name: "content-encoding", Value: "rev"},
	{Name: "user-agent", Value: "ua/1"},
	{Name: "host", Slot: SlotTransport},
	{Name: "content-length", Slot: SlotTransport},
}

// rawServer 收原始请求字节：按 Content-Length 或分块读完一个请求，回 200 "ok"，连接留着接下一个。accepted 数连接。
func rawServer(t *testing.T) (string, <-chan []byte, *atomic.Int32) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	got := make(chan []byte, 8)
	var accepted atomic.Int32
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			accepted.Add(1)
			go func(c net.Conn) {
				defer func() { _ = c.Close() }()
				br := bufio.NewReader(c)
				for {
					var raw bytes.Buffer
					n, chunked := -1, false
					for {
						l, err := br.ReadString('\n')
						if err != nil {
							return
						}
						raw.WriteString(l)
						if l == "\r\n" {
							break
						}
						name, v, _ := strings.Cut(strings.TrimRight(l, "\r\n"), ":")
						switch strings.ToLower(name) {
						case "content-length":
							n, _ = strconv.Atoi(strings.TrimSpace(v))
						case "transfer-encoding":
							chunked = true
						}
					}
					switch {
					case chunked:
						for {
							l, _ := br.ReadString('\n')
							raw.WriteString(l)
							sz, _ := strconv.ParseInt(strings.TrimSpace(l), 16, 64)
							b := make([]byte, sz+2)
							_, _ = io.ReadFull(br, b)
							raw.Write(b)
							if sz == 0 {
								break
							}
						}
					case n > 0:
						b := make([]byte, n)
						_, _ = io.ReadFull(br, b)
						raw.Write(b)
					}
					got <- raw.Bytes()
					_, _ = c.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok"))
				}
			}(c)
		}
	}()
	return ln.Addr().String(), got, &accepted
}

func headLines(b []byte) []string {
	head, _, _ := bytes.Cut(b, []byte("\r\n\r\n"))
	return strings.Split(string(head), "\r\n")
}

func doProfile(t *testing.T, cs *conns, cl *http.Client, p *TLSProfile, method, u string, h Header, body []byte, chunked bool) (*http.Response, []byte) {
	t.Helper()
	res, err := cs.do(context.Background(), cl, p, profileKey(p), method, u, h, body, chunked)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	return res, b
}

// HTTP/1.1：线上的头照给的顺序和大小写写，重复头逐条保留，Host、长度头在占位的位置；不补别的头；
// 同一条连接上的第二个请求也照写（连接复用）；分块时长度占位写 transfer-encoding。
func TestProfileH1Order(t *testing.T) {
	addr, got, accepted := rawServer(t)
	cs := newConns()
	want := []string{"POST /p HTTP/1.1", "version: 1.0", "x-b: 2", "x-a: 1", "x-a: 1b", "authorization: Bearer k", "content-encoding: rev",
		"user-agent: ua/1", "host: " + addr, "content-length: 4"}
	for i := range 2 {
		_, b := doProfile(t, cs, nil, h1Profile, "POST", "http://"+addr+"/p", orderedHeader, []byte("body"), false)
		if string(b) != "ok" {
			t.Fatalf("回复：%q", b)
		}
		raw := <-got
		if g := headLines(raw); strings.Join(g, "|") != strings.Join(want, "|") {
			t.Fatalf("第 %d 个请求的头：\n%s\n要：\n%s", i+1, strings.Join(g, "\n"), strings.Join(want, "\n"))
		}
		if !bytes.HasSuffix(raw, []byte("\r\n\r\nbody")) {
			t.Fatalf("请求体不对：%q", raw)
		}
	}
	doProfile(t, cs, nil, h1Profile, "POST", "http://"+addr+"/p", orderedHeader, []byte("body"), true)
	if g := headLines(<-got); g[len(g)-1] != "transfer-encoding: chunked" {
		t.Fatalf("分块时最后一行：%q", g[len(g)-1])
	}
	// 没占位：Host 在最前，长度头在最后。
	doProfile(t, cs, nil, h1Profile, "POST", "http://"+addr+"/p", Header{{Name: "X-A", Value: "1"}}, []byte("b"), false)
	if g := headLines(<-got); strings.Join(g, "|") != "POST /p HTTP/1.1|Host: "+addr+"|X-A: 1|Content-Length: 1" {
		t.Fatalf("没占位时：%v", g)
	}
	if n := accepted.Load(); n != 1 {
		t.Fatalf("开了 %d 条连接，要复用 1 条", n)
	}
}

// h2Server 是本机 TLS + HTTP/2 服务；conns 数新连接，protos 记每个请求的协议。
func h2Server(t *testing.T, h http.HandlerFunc) (*httptest.Server, *atomic.Int32) {
	var n atomic.Int32
	srv := httptest.NewUnstartedServer(h)
	srv.EnableHTTP2 = true
	srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			n.Add(1)
		}
	}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv, &n
}

// HTTP/2：请求成功，服务端看到 HTTP/2、头照顺序（服务端解出的映射里值对）、content-length 对；
// 并发 20 条流共用 1 条连接；关空闲连接后再发，新开一条。
func TestProfileH2Concurrent(t *testing.T) {
	srv, n := h2Server(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_, _ = fmt.Fprintf(w, "%s %s %s %d %s", r.Proto, r.Header.Get("x-a"), r.Host, r.ContentLength, b)
	})
	cs := newConns()
	cl := srv.Client()
	var wg sync.WaitGroup
	errs := make(chan error, 20)
	for i := range 20 {
		wg.Go(func() {
			body := []byte("b" + strconv.Itoa(i))
			res, err := cs.do(context.Background(), cl, testProfile, profileKey(testProfile), "POST", srv.URL+"/p", orderedHeader, body, false)
			if err != nil {
				errs <- err
				return
			}
			b, _ := io.ReadAll(res.Body)
			_ = res.Body.Close()
			want := fmt.Sprintf("HTTP/2.0 1 %s %d %s", strings.TrimPrefix(srv.URL, "https://"), len(body), body)
			if string(b) != want {
				errs <- fmt.Errorf("回复 %q，要 %q", b, want)
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if c := n.Load(); c != 1 {
		t.Fatalf("20 条并发流开了 %d 条连接，要 1 条", c)
	}
	cs.closeIdle()
	doProfile(t, cs, cl, testProfile, "GET", srv.URL+"/p", nil, nil, false)
	if c := n.Load(); c != 2 {
		t.Fatalf("关了空闲连接以后要新开一条：共 %d 条", c)
	}
}

// HTTP/2 流控：请求体 6 MB（大于对方的窗口）、回复 24 MB（大于 x/net/http2 默认的接收窗口），两边都完整。
func TestProfileH2FlowControl(t *testing.T) {
	const up, down = 6 << 20, 24 << 20
	srv, _ := h2Server(t, func(w http.ResponseWriter, r *http.Request) {
		h := sha256.New()
		n, _ := io.Copy(h, r.Body)
		w.Header().Set("X-Got", strconv.FormatInt(n, 10)+" "+fmt.Sprintf("%x", h.Sum(nil)))
		buf := bytes.Repeat([]byte("0123456789abcdef"), 4096)
		for sent := 0; sent < down; sent += len(buf) {
			if _, err := w.Write(buf); err != nil {
				return
			}
		}
	})
	body := bytes.Repeat([]byte("xy"), up/2)
	sum := sha256.Sum256(body)
	cs := newConns()
	res, b := doProfile(t, cs, srv.Client(), testProfile, "POST", srv.URL+"/", nil, body, false)
	if got, want := res.Header.Get("X-Got"), fmt.Sprintf("%d %x", up, sum); got != want {
		t.Fatalf("服务端收到 %s，要 %s", got, want)
	}
	if len(b) != down || !bytes.Equal(b[:16], []byte("0123456789abcdef")) {
		t.Fatalf("回复 %d 字节，要 %d", len(b), down)
	}
	// 同一条连接上再来一次（窗口都补回来了）。
	res, b = doProfile(t, cs, srv.Client(), testProfile, "POST", srv.URL+"/", nil, body, false)
	if len(b) != down || res.Header.Get("X-Got") == "" {
		t.Fatalf("第二次：回复 %d 字节", len(b))
	}
}

// 读到一半关回复体：流被重置，连接还能接着用。ctx 取消：请求返回 ctx 的错。
func TestProfileH2CancelAndReuse(t *testing.T) {
	srv, n := h2Server(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			_, _ = w.Write([]byte("x"))
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		_, _ = w.Write([]byte("ok"))
	})
	cs := newConns()
	cl := srv.Client()
	res, err := cs.do(context.Background(), cl, testProfile, profileKey(testProfile), "GET", srv.URL+"/slow", nil, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	one := make([]byte, 1)
	if _, err := io.ReadFull(res.Body, one); err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	ctx, cancel := context.WithCancel(context.Background())
	res, err = cs.do(ctx, cl, testProfile, profileKey(testProfile), "GET", srv.URL+"/slow", nil, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadFull(res.Body, one)
	cancel()
	if _, err := io.ReadAll(res.Body); !errors.Is(err, context.Canceled) {
		t.Fatalf("取消以后读回复体：%v，要 context.Canceled", err)
	}
	_ = res.Body.Close()
	if _, b := doProfile(t, cs, cl, testProfile, "GET", srv.URL+"/fast", nil, nil, false); string(b) != "ok" {
		t.Fatalf("回复 %q", b)
	}
	if c := n.Load(); c != 1 {
		t.Fatalf("开了 %d 条连接，要 1 条", c)
	}
}

// 服务端把连接断了：池子丢掉这条连接，下一个请求新开一条，照样成功。
func TestProfileH2ServerClosed(t *testing.T) {
	srv, n := h2Server(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	cs := newConns()
	cl := srv.Client()
	doProfile(t, cs, cl, testProfile, "GET", srv.URL+"/", nil, nil, false)
	srv.CloseClientConnections()
	time.Sleep(50 * time.Millisecond)
	if _, b := doProfile(t, cs, cl, testProfile, "GET", srv.URL+"/", nil, nil, false); string(b) != "ok" {
		t.Fatalf("回复 %q", b)
	}
	if c := n.Load(); c != 2 {
		t.Fatalf("开了 %d 条连接，要 2 条", c)
	}
}

// 服务端只认 http/1.1：带 h2 的档案谈成 http/1.1，走 HTTP/1.1，照样成功。
func TestProfileFallbackH1(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(r.Proto))
	}))
	srv.TLS = &tls.Config{NextProtos: []string{"http/1.1"}}
	srv.StartTLS()
	defer srv.Close()
	if _, b := doProfile(t, newConns(), srv.Client(), testProfile, "GET", srv.URL+"/", nil, nil, false); string(b) != "HTTP/1.1" {
		t.Fatalf("回复 %q", b)
	}
}

// 握手失败：证书不认（不给根证书；客户端设置里写了 InsecureSkipVerify 也照样校验）、对方不是 TLS、连不上。
func TestProfileHandshakeFails(t *testing.T) {
	srv, _ := h2Server(t, func(http.ResponseWriter, *http.Request) {})
	insecure := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	_, err := newConns().do(context.Background(), insecure, testProfile, profileKey(testProfile), "GET", srv.URL+"/", nil, nil, false)
	if err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Fatalf("证书不认要报错：%v", err)
	}
	// 证书对，主机名不对。
	u, _ := url.Parse(srv.URL)
	wrong := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs},
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", u.Host)
		}}}
	if _, err := newConns().do(context.Background(), wrong, testProfile, profileKey(testProfile), "GET", "https://wrong.example:443/", nil, nil, false); err == nil {
		t.Fatal("主机名对不上要报错")
	}
	pl, err := net.Listen("tcp", "127.0.0.1:0") // 不是 TLS：一连上就回 HTTP/1.1 的字节
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pl.Close() }()
	go func() {
		for {
			c, err := pl.Accept()
			if err != nil {
				return
			}
			_, _ = io.WriteString(c, "HTTP/1.1 400 Bad Request\r\nContent-Length: 0\r\n\r\n")
			_ = c.Close()
		}
	}()
	if _, err := newConns().do(context.Background(), nil, testProfile, profileKey(testProfile), "GET", "https://"+pl.Addr().String()+"/", nil, nil, false); err == nil {
		t.Fatal("对方不是 TLS 要报错")
	}
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	dead := ln.Addr().String()
	_ = ln.Close()
	if _, err := newConns().do(context.Background(), nil, testProfile, profileKey(testProfile), "GET", "https://"+dead+"/", nil, nil, false); err == nil {
		t.Fatal("连不上要报错")
	}
	// 档案写错：核心不发（Check）。
	bad := &TLSProfile{SupportedVersions: []uint16{0x0301}, CipherSuites: []uint16{0x000a, 0x1234}, Extensions: []uint16{43, 999},
		Curves: []uint16{0x0099}, KeyShareGroups: []uint16{0x11eb}, ALPNProtocols: []string{"h3"}, WebSocketALPNProtocols: []string{"h2"}}
	err = bad.Check()
	for _, w := range []string{"0x000a", "0x1234", "999", "0x0099", "0x11eb", "0x0301", "h3", `"h2"`} {
		if err == nil || !strings.Contains(err.Error(), w) {
			t.Fatalf("档案写错要报 %s：%v", w, err)
		}
	}
	if err := testProfile.Check(); err != nil {
		t.Fatal(err)
	}
}

// helloCiphers 是一个只看 ClientHello 的 TLS 服务：记下客户端报的加密套件，之后照常握手、回 "ok"（HTTP/2）。
func helloServer(t *testing.T) (*httptest.Server, chan []uint16) {
	seen := make(chan []uint16, 4)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok " + r.Proto))
	}))
	srv.EnableHTTP2 = true
	srv.TLS = &tls.Config{GetConfigForClient: func(h *tls.ClientHelloInfo) (*tls.Config, error) {
		seen <- h.CipherSuites
		return nil, nil
	}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv, seen
}

func sameCiphers(t *testing.T, got []uint16) {
	t.Helper()
	if fmt.Sprint(got) != fmt.Sprint(testProfile.CipherSuites) {
		t.Fatalf("对方看到的套件 %x，要档案的 %x", got, testProfile.CipherSuites)
	}
}

// 经 HTTP 代理（CONNECT）：隧道里的 TLS 还是档案的样子，HTTP/2 照常。
func TestProfileThroughHTTPProxy(t *testing.T) {
	srv, seen := helloServer(t)
	connect := make(chan string, 1)
	pln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pln.Close() }()
	go func() {
		c, err := pln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = c.Close() }()
		br := bufio.NewReader(c)
		line, _ := br.ReadString('\n')
		for {
			l, _ := br.ReadString('\n')
			if l == "\r\n" || l == "" {
				break
			}
		}
		connect <- line
		up, err := net.Dial("tcp", strings.TrimPrefix(srv.URL, "https://"))
		if err != nil {
			return
		}
		_, _ = io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n")
		go func() { _, _ = io.Copy(up, br) }()
		_, _ = io.Copy(c, up)
	}()
	tr := srv.Client().Transport.(*http.Transport).Clone()
	tr.Proxy = func(*http.Request) (*url.URL, error) { return url.Parse("http://" + pln.Addr().String()) }
	_, b := doProfile(t, newConns(), &http.Client{Transport: tr}, testProfile, "GET", srv.URL+"/", nil, nil, false)
	if string(b) != "ok HTTP/2.0" {
		t.Fatalf("回复 %q", b)
	}
	if l := <-connect; !strings.HasPrefix(l, "CONNECT "+strings.TrimPrefix(srv.URL, "https://")+" ") {
		t.Fatalf("代理收到 %q", l)
	}
	sameCiphers(t, <-seen)
}

// 经 SOCKS5 代理：同上。
func TestProfileThroughSOCKS5(t *testing.T) {
	srv, seen := helloServer(t)
	pln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pln.Close() }()
	target := make(chan string, 1)
	go func() {
		c, err := pln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = c.Close() }()
		b := make([]byte, 262)
		if _, err := io.ReadFull(c, b[:2]); err != nil { // 版本、方法数
			return
		}
		_, _ = io.ReadFull(c, b[:b[1]])
		_, _ = c.Write([]byte{5, 0}) // 不认证
		_, _ = io.ReadFull(c, b[:4]) // 版本、CONNECT、保留、地址类型
		var host string
		switch b[3] {
		case 1:
			_, _ = io.ReadFull(c, b[:4])
			host = net.IP(b[:4]).String()
		case 3:
			_, _ = io.ReadFull(c, b[:1])
			l := int(b[0])
			_, _ = io.ReadFull(c, b[:l])
			host = string(b[:l])
		}
		_, _ = io.ReadFull(c, b[:2])
		addr := net.JoinHostPort(host, strconv.Itoa(int(binary.BigEndian.Uint16(b[:2]))))
		target <- addr
		up, err := net.Dial("tcp", addr)
		if err != nil {
			return
		}
		_, _ = c.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
		go func() { _, _ = io.Copy(up, c) }()
		_, _ = io.Copy(c, up)
	}()
	tr := srv.Client().Transport.(*http.Transport).Clone()
	tr.Proxy = func(*http.Request) (*url.URL, error) { return url.Parse("socks5://" + pln.Addr().String()) }
	_, b := doProfile(t, newConns(), &http.Client{Transport: tr}, testProfile, "GET", srv.URL+"/", nil, nil, false)
	if string(b) != "ok HTTP/2.0" {
		t.Fatalf("回复 %q", b)
	}
	if a := <-target; a != strings.TrimPrefix(srv.URL, "https://") {
		t.Fatalf("SOCKS5 代理连的是 %s", a)
	}
	sameCiphers(t, <-seen)
}

// WebSocket 也走档案的 TLS，ALPN 用档案的 websocket_alpn_protocols（没写时不带 ALPN）。
func TestProfileWebSocketTLS(t *testing.T) {
	seen := make(chan []uint16, 1)
	alpn := make(chan string, 1)
	ts := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		alpn <- r.TLS.NegotiatedProtocol
		c, err := AcceptWebSocket(w, r, false, nil)
		if err == nil {
			_ = c.Close()
		}
	}))
	ts.TLS = &tls.Config{GetConfigForClient: func(h *tls.ClientHelloInfo) (*tls.Config, error) {
		seen <- h.CipherSuites
		return nil, nil
	}}
	ts.StartTLS()
	defer ts.Close()
	c, _, err := dialerOf(ts.Client()).dialWS(context.Background(), ts.URL+"/", wsTransportFields(), testProfile)
	if err != nil {
		t.Fatal(err)
	}
	_ = c.Close()
	sameCiphers(t, <-seen)
	if a := <-alpn; a != "" {
		t.Fatalf("WebSocket 谈成了 %q，要不带 ALPN", a)
	}
	// websocket_alpn_protocols 写了 http/1.1：WebSocket 连接报它（HTTP 连接的 h2 不带过来）。
	h1ws := testProfile.Clone()
	h1ws.WebSocketALPNProtocols = []string{"http/1.1"}
	if c, _, err = dialerOf(ts.Client()).dialWS(context.Background(), ts.URL+"/", wsTransportFields(), h1ws); err != nil {
		t.Fatal(err)
	}
	_ = c.Close()
	<-seen
	if a := <-alpn; a != "http/1.1" {
		t.Fatalf("WebSocket 谈成了 %q，要 http/1.1", a)
	}
}
