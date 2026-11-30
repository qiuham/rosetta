package coretest

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"rosetta/core"
	"rosetta/sdk/testkit"
)

// Official 发一个客户端请求，经真的核心和传输发到本机的假上游（TLSServer，证书签给 Host），返回上游收到的请求
// （线上的样子，带连接层 Wire.Conn）和客户端收到的回复。节点只有一个，地址是 https://Host + Endpoint.BaseURL；
// 核心拨号时不管地址都连到本机的假上游，所以 SNI、Host 头和官方的一样。
//
// 假上游按谈成的协议和收到的请求回：
//   - HTTP/2：记下服务端解出的头（头名小写、按名字排好；x/net/http2 写的顺序不比）和请求体，回 Reply 的状态、头和体。
//   - HTTP/1.1：记下原始字节（头块和请求体，分块照原样），回 Reply（原始的 HTTP/1.1 回复字节）。
//   - WebSocket 握手（HTTP/1.1）：记下握手的原始头块，升级（接受 permessage-deflate），之后每收到一条消息记下来，
//     回 WSReply 给的消息；客户端关连接为止。Send 返回这次请求期间新到的消息：新握手的连接带握手的头；
//     核心留着连接、这次没握手（OutRequest.Reuse）时 Line、Header 为空，只有 Frames。
type Official[M, E any] struct {
	Entries  map[string]core.Client[M, E]
	Upstream core.Upstream[M, E]
	Opts     any           // 节点的选项（第 1 层默认值）
	Host     string        // 官方的主机名，例："chatgpt.com"
	Endpoint core.Endpoint // BaseURL 只写路径部分，例："/backend-api/codex"
	Cred     core.Header   // 假凭据
	Attrs    core.Attrs    // 节点属性（例：Antigravity 的项目编号）；可以是 nil
	Reply    []byte        // 上游的回复（原始的 HTTP/1.1 回复字节；HTTP/2 时取它的状态、头和体）；空时回一个只有 200 的空 SSE
	// WSReply 是 WebSocket 时上游对客户端每条消息回的消息（文本）；nil 时不回。
	WSReply func(msg []byte) [][]byte
	Decode  testkit.Decoder // 请求体按 Content-Encoding 解码（HTTP/1.1 时）；nil 时不解码
	Now     func() time.Time
	NewID   func() string
	// Keep 为真时几次 Send 共用同一个核心和假上游（核心的会话状态留着，例：Anthropic 的 thread 接着上一条）。
	// Reply 每次 Send 时读当时的值，测试可以在两次 Send 之间换。
	Keep bool

	run *officialRun
}

// officialRun 是一份核心和假上游（Keep 时几次 Send 共用）。
type officialRun struct {
	mu    sync.Mutex
	reply []byte
	wires chan *testkit.Wire // HTTP 的请求
	ws    []*wsRec           // WebSocket 连接，按握手的先后
	s     interface{ Handler() http.Handler }
	core  any // *core.Server[M, E]（Side 用）
	close func()
}

// wsRec 是一条 WebSocket 连接收到的东西：握手（wire 的 Line、Header、Conn）和消息（wire.Frames，在 run.mu 下追加）。
type wsRec struct {
	wire *testkit.Wire
	seen int // 前几次 Send 已经交出去的消息条数
}

// wsTake 交出 Send 期间新到的 WebSocket 消息：from 是 Send 开始时有几条连接。没有新消息时返回 nil。
func (run *officialRun) wsTake(from int) *testkit.Wire {
	run.mu.Lock()
	defer run.mu.Unlock()
	for i, r := range run.ws {
		if len(r.wire.Frames) == r.seen {
			continue
		}
		w := &testkit.Wire{Frames: append([][]byte(nil), r.wire.Frames[r.seen:]...), Conn: r.wire.Conn}
		if i >= from {
			w.Line, w.Header = r.wire.Line, r.wire.Header
		}
		r.seen = len(r.wire.Frames)
		return w
	}
	return nil
}

// Send 发一个客户端请求。entryPath 例："POST /v1/messages"。
func (o *Official[M, E]) Send(t *testing.T, entryPath string, h http.Header, body []byte) (got *testkit.Wire, status int, reply []byte) {
	t.Helper()
	rep := o.Reply
	if len(rep) == 0 {
		rep = []byte("HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nConnection: close\r\n\r\n")
	}
	run := o.run
	if run == nil {
		run = o.start(t)
		if o.Keep {
			o.run = run
		} else {
			defer run.close()
		}
	}
	run.mu.Lock()
	run.reply = rep
	from := len(run.ws)
	run.mu.Unlock()
	method, path, _ := strings.Cut(entryPath, " ")
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	for k, vs := range h {
		req.Header[k] = vs
	}
	rec := httptest.NewRecorder()
	run.s.Handler().ServeHTTP(rec, req)
	// WebSocket：上游先记下消息再回，客户端的回复写完时消息已经记下了。HTTP 的请求从 wires 来。
	deadline := time.Now().Add(5 * time.Second)
	for got == nil {
		select {
		case got = <-run.wires:
			continue
		default:
		}
		if got = run.wsTake(from); got != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("上游没收到请求；客户端收到 %d %s", rec.Code, rec.Body.Bytes())
		}
		time.Sleep(2 * time.Millisecond)
	}
	return got, rec.Code, rec.Body.Bytes()
}

// Side 用核心的 Send 在节点 n1 上发业务包自己造的请求（core.Side；Node 不用填）。返回上游收到的请求和 Send 的结果。
func (o *Official[M, E]) Side(t *testing.T, r core.Side[M, E]) (*testkit.Wire, core.SideResult, error) {
	t.Helper()
	run := o.run
	if run == nil {
		run = o.start(t)
		if o.Keep {
			o.run = run
		} else {
			defer run.close()
		}
	}
	rep := o.Reply
	if len(rep) == 0 {
		rep = []byte("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nConnection: close\r\n\r\n{}")
	}
	run.mu.Lock()
	run.reply = rep
	run.mu.Unlock()
	r.Node = "n1"
	res, err := run.core.(*core.Server[M, E]).Send(context.Background(), r)
	select {
	case got := <-run.wires:
		return got, res, err
	case <-time.After(5 * time.Second):
		t.Fatalf("上游没收到请求：%d %v", res.Status, err)
	}
	return nil, res, err
}

// Close 关掉 Keep 时留着的核心和假上游。
func (o *Official[M, E]) Close() {
	if o.run != nil {
		o.run.close()
		o.run = nil
	}
}

// start 建核心和假上游。
func (o *Official[M, E]) start(t *testing.T) *officialRun {
	t.Helper()
	run := &officialRun{wires: make(chan *testkit.Wire, 1)}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		run.mu.Lock()
		rep := run.reply
		run.mu.Unlock()
		rec := testkit.RecordOf(r)
		var wr *testkit.Wire
		switch {
		case r.ProtoMajor == 2:
			wr = h2Wire(w, r, rep)
		case strings.EqualFold(r.Header.Get("Upgrade"), "websocket"):
			o.wsWire(w, r, rec, run)
			return
		default:
			_, _ = io.Copy(io.Discard, r.Body)
			raw := rec.Plain()
			if c, _, err := http.NewResponseController(w).Hijack(); err == nil {
				_, _ = c.Write(rep)
				_ = c.Close()
			}
			var err error
			if wr, err = testkit.ParseWire(raw, o.Decode); err != nil {
				t.Errorf("上游收到的请求解析不了：%v", err)
				wr = &testkit.Wire{}
			}
		}
		wr.Conn = rec.Conn
		run.wires <- wr
	})
	srv := testkit.NewTLSServer(t, o.Host, []string{"h2", "http/1.1"}, handler)
	ep := o.Endpoint
	ep.BaseURL = "https://" + o.Host + ep.BaseURL
	snap := &core.Snapshot{Version: 1, Pools: []core.Pool{{Name: "p", Retry: core.RetryPolicy{MaxAttempts: 1}}},
		Nodes: []core.Node{{ID: "n1", Pool: "p", Converter: "conv", Weight: 1, Opts: o.Opts, Endpoint: ep, Attrs: o.Attrs}}}
	for p := range o.Entries {
		snap.Routes = append(snap.Routes, core.Route{EntryPath: p, Pool: "p"})
		snap.Entries = append(snap.Entries, EntriesFor(p)...)
	}
	cred := o.Cred
	if cred == nil {
		cred = core.Header{{Name: "Authorization", Value: "Bearer test"}}
	}
	cl := srv.Client()
	cfg := core.Config[M, E]{Clients: o.Entries, Upstreams: map[string]core.Upstream[M, E]{"conv": o.Upstream},
		Callers: callers{}, Credentials: fixedCreds(cred), Reporter: quiet{}, Now: o.Now, NewID: o.NewID,
		HTTPClient: func(core.Endpoint) *http.Client { return cl }}
	s := core.New(cfg)
	if err := s.Apply(snap); err != nil {
		t.Fatal(err)
	}
	run.s, run.core, run.close = s, s, s.CloseIdle
	return run
}

// wsWire 升级，收客户端的消息直到连接关掉：握手的头取原始字节。连接和消息记在 run.ws 里（Send 取）。
func (o *Official[M, E]) wsWire(w http.ResponseWriter, r *http.Request, rec *testkit.ConnRecord, run *officialRun) {
	head, _, _ := bytes.Cut(rec.Plain(), []byte("\r\n\r\n"))
	wr, _ := testkit.ParseWire(append(head, "\r\n\r\n"...), nil)
	if wr == nil {
		wr = &testkit.Wire{}
	}
	c, err := core.AcceptWebSocket(w, r, true, nil)
	if err != nil {
		return
	}
	wr.Conn = rec.Conn
	run.mu.Lock()
	run.ws = append(run.ws, &wsRec{wire: wr})
	run.mu.Unlock()
	defer func() { _ = c.Close() }()
	for {
		_, p, err := c.ReadMessage()
		if err != nil {
			return
		}
		run.mu.Lock()
		wr.Frames = append(wr.Frames, p)
		run.mu.Unlock()
		if o.WSReply == nil {
			continue
		}
		for _, m := range o.WSReply(p) {
			if err := c.WriteMessage(core.WSText, m); err != nil {
				return
			}
		}
	}
}

// h2Wire 记 HTTP/2 请求：头取服务端解出的（头名小写、按名字排好），回 rep 的状态、头和体。
func h2Wire(w http.ResponseWriter, r *http.Request, rep []byte) *testkit.Wire {
	b, _ := io.ReadAll(r.Body)
	wr := &testkit.Wire{Line: r.Method + " " + r.URL.RequestURI() + " HTTP/2.0", Body: b}
	for k, vs := range r.Header {
		for _, v := range vs {
			wr.Header = append(wr.Header, core.Field{Name: strings.ToLower(k), Value: v})
		}
	}
	// 服务端解出的头里没有长度头、长度又已知时补上（没有请求体的 GET 不补：官方 GET 也没有这个头）。
	if r.Header.Get("Content-Length") == "" && r.ContentLength > 0 {
		wr.Header = append(wr.Header, core.Field{Name: "content-length", Value: strconv.FormatInt(r.ContentLength, 10)})
	}
	wr.Header = testkit.SortedLower(wr.Header)
	res, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(rep)), nil)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return wr
	}
	for k, vs := range res.Header {
		if k != "Connection" {
			w.Header()[k] = vs
		}
	}
	w.WriteHeader(res.StatusCode)
	_, _ = io.Copy(w, res.Body)
	return wr
}

type fixedCreds core.Header

func (f fixedCreds) Get(context.Context, string, uint64) (core.Credential, error) {
	return core.Credential{Version: 1, Header: core.Header(f)}, nil
}

func (f fixedCreds) Invalid(context.Context, string, uint64, uint64) core.InvalidResult {
	return core.InvalidResult{Kind: core.NoRefresh}
}
