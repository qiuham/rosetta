package core

import (
	"context"
	"errors"
	"io"
	"maps"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"

	"rosetta/sdk/convert"
)

// maxErrorBody 是读上游错误回复体的上限：1 MB。
const maxErrorBody = 1 << 20

// attempt 向一个节点发一次请求。成功（回复写完）返回 nil。
func (c *call[M, E]) attempt(n *Node) *failure {
	c.transport, c.reused, c.events = "", false, c.events[:0]
	c.model = ""
	c.firstToken, c.firstTokenSet = 0, false
	if !c.out.committed() {
		// 上一次尝试没提交：丢掉它的写者缓存和还没写出去的头状态。
		c.w = nil
		c.out.status, c.out.hdr, c.out.headSet = 0, nil, false
	}
	up := c.s.cfg.Upstreams[n.Converter]
	once := false
	if o, ok := any(up).(Once); ok && !c.side {
		c.enter()
		once = o.Once(c.ins.Op, c.client.Format())
		c.leave()
	}
	in := c.input()
	cred, f := c.credential(n)
	if f != nil {
		// 并发准入失败没有发出请求，不消耗 Once 的机会。真正的凭据错误仍然原样返回。
		if once && f.sig.Kind != convert.KindCapacity {
			f.sig = Signal{Then: Return, Reason: f.sig.Reason}
		}
		return f
	}
	c.sentVersion = cred.Version
	a := &Attempt{Node: n.ID, NodeAttrs: mergeAttrs(n.Attrs, cred.Attrs), RouteAttrs: c.route.Attrs, Opts: n.Opts, Op: c.ins.Op, Class: c.ins.Class,
		ClientStream: c.ins.ClientStream, ClientFormat: c.client.Format(), Harness: c.caller.Harness, Caller: c.caller.Name, StickyKey: c.ins.StickyKey, Client: c.ins.Client, N: c.attempts,
		RequestID: c.id, Start: c.start, Now: c.s.cfg.Now(), BaseURL: n.Endpoint.BaseURL}
	if r, ok := n.Scope.(convert.KeyResolver); ok && c.ins.RouteKey != "" {
		a.Model, _ = r.Resolve(c.ins.RouteKey)
	}
	if !c.side && c.s.cfg.BeforeAttempt != nil {
		c.s.cfg.BeforeAttempt(c.ctx, a)
	}
	skey, held := c.sessionFor(n, a)
	c.skey = skey
	defer func() { // 借出的连接没用上（转换器不要、出错提前返回）：放回去
		if held != nil {
			c.s.sessions.putHeld(skey, held)
		}
	}()
	c.session, c.keep = nil, nil
	if c.markConv == n.Converter {
		a.Marks = c.marks
	}
	c.enter()
	or, rd, err := up.Build(in, a)
	c.leave()
	if err != nil {
		return &failure{fatal: true, f: Failure{Status: http.StatusBadRequest, Code: CodeInvalidRequest, Message: err.Error()}}
	}
	c.model = or.Model
	if c.model == "" {
		c.model = a.Model
	}
	actx, cancel := context.WithCancel(c.ctx)
	defer cancel()
	to := c.pool.pool.Timeouts
	wd := newWatchdog(cancel, to.FirstByte, to.Idle)
	defer wd.stop()
	var pkey string
	if or.TLS != nil {
		if pkey, err = c.s.checkProfile(or.TLS); err != nil {
			return &failure{fatal: true, f: Failure{Status: http.StatusInternalServerError, Code: CodeAPI,
				Message: "转换器 " + n.Converter + " 的 TLS 档案写得不对：" + err.Error()}}
		}
	}
	res := c.send(actx, n, or, pkey, rd, cred, wd, &held)
	if res != nil && !res.canceled && !res.fatal && res.sig.Session == nil {
		if fs, ok := rd.(convert.FailureState); ok {
			c.enter()
			if b := fs.FailureSession(); b != nil {
				res.sig.Session = b
			}
			c.leave()
		}
	}
	c.settle(skey, res, &held, or.KeepSession)
	if res != nil && once {
		// Once 操作不换号、不重试、不刷新、不摘除，失败原样回。
		res.sig = Signal{Then: Return, Reason: res.sig.Reason}
	}
	return res
}

// send 按 OutRequest.Transport 发。held 是借出的留着的连接：转换器要复用（OutRequest.Reuse）时拿走（成败都不放回去，
// 成功时按 Keep 留下，见 settle）。
func (c *call[M, E]) send(ctx context.Context, n *Node, or *OutRequest, pkey string, rd UpstreamReader[E], cred Credential,
	wd *watchdog, held **heldWS) *failure {
	switch or.Transport {
	case TransportHTTP:
		return c.sendHTTP(ctx, n, or, pkey, rd, cred, wd)
	case TransportWebSocket:
		var use *heldWS
		if or.Reuse {
			if *held == nil {
				return &failure{fatal: true, f: Failure{Status: http.StatusInternalServerError, Code: CodeAPI,
					Message: "转换器 " + n.Converter + " 要复用连接（OutRequest.Reuse），可核心没留着（Attempt.Session.Held 为假）"}}
			}
			use, *held = *held, nil
		}
		return c.sendWS(ctx, n, or, rd, cred, wd, use)
	}
	return &failure{fatal: true, f: Failure{Status: http.StatusInternalServerError, Code: CodeAPI,
		Message: "转换器 " + n.Converter + " 没指定传输（OutRequest.Transport）"}}
}

// settle 记这次尝试的结果：失败了关掉留着的连接；默认忘掉这条会话在这个节点上的状态，但失败时明确给了新状态
// （Signal.Session）就写它，KeepSession 为真且没给新状态时保留旧状态。成功了记读者给的 Step.Session、留下要留的连接
// （借出的那条没用上、这次又留下一条新的时，旧的关掉）。held 没用上、也没关的，由 attempt 放回去。
func (c *call[M, E]) settle(skey string, res *failure, held **heldWS, keepSession bool) {
	if res != nil {
		if *held != nil {
			(*held).close(1000)
			*held = nil
		}
		switch {
		case !res.canceled && res.sig.Session != nil:
			c.s.sessions.forgetHeld(skey)
			c.s.sessions.put(skey, res.sig.Session, c.s.cfg.Now())
		case keepSession:
			c.s.sessions.forgetHeld(skey)
		default:
			c.s.sessions.forget(skey)
		}
		return
	}
	if c.session != nil {
		c.s.sessions.put(skey, c.session, c.s.cfg.Now())
	}
	if c.keep != nil {
		if *held != nil {
			(*held).close(1000)
			*held = nil
		}
		c.s.sessions.putHeld(skey, c.keep)
		c.keep = nil
	}
}

// sessionFor 取这条会话在节点 n 上的状态放进 a.Session，借出留着的连接（held.go），返回会话状态的键和借出的连接。
// 业务包自己发的请求（Send）不读状态，键是空串。
func (c *call[M, E]) sessionFor(n *Node, a *Attempt) (string, *heldWS) {
	if c.side {
		return "", nil
	}
	skey := sessionKey(c.caller.Name, c.ins.StickyKey, n.ID, n.Gen)
	a.Session = c.s.sessions.get(skey, a.Now)
	h := c.s.sessions.takeHeld(skey)
	if h != nil {
		if a.Session == nil {
			a.Session = &Session{}
		}
		a.Session.Held = true
	}
	return skey, h
}

// slotFailure：请求头和凭据对不上（errSlot）时节点摘除换节点，别的错误回 500。
func (c *call[M, E]) slotFailure(n *Node, err error) *failure {
	if errors.Is(err, errSlot) {
		return c.credFailure(n, &CredError{Kind: Later, Until: c.s.cfg.Now().Add(10 * time.Minute), Err: err})
	}
	return &failure{fatal: true, f: Failure{Status: http.StatusInternalServerError, Code: CodeAPI, Message: err.Error()}}
}

// sendHTTP 发一个 HTTP 请求，读回复。pkey 是 TLS 档案的键（checkProfile；没档案时为空）。
func (c *call[M, E]) sendHTTP(ctx context.Context, n *Node, or *OutRequest, pkey string, rd UpstreamReader[E], cred Credential, wd *watchdog) *failure {
	var res *http.Response
	if or.TLS != nil {
		h, err := fillHeader(or.Header, cred.Header, IsTransportHeader)
		if err != nil {
			return c.slotFailure(n, err)
		}
		method := or.Method
		if method == "" {
			method = http.MethodPost
		}
		res, err = c.s.conns.do(ctx, c.s.client(n), or.TLS, pkey, method, urlOf(or, n), h, or.Body, or.Chunked)
		if err != nil {
			return c.sendFailed(n, err, wd.fired.Load())
		}
	} else {
		hreq, err := newRequest(ctx, n, or, cred.Header)
		if err != nil {
			return c.slotFailure(n, err)
		}
		if res, err = c.s.client(n).Do(hreq); err != nil {
			return c.sendFailed(n, err, wd.fired.Load())
		}
	}
	defer func() { _ = res.Body.Close() }()
	if err := decodeBody(res, c.s.cfg.Decoders); err != nil {
		return c.sendFailed(n, err, wd.fired.Load())
	}
	c.transport = "http"
	if strings.Contains(strings.ToLower(res.Header.Get("Content-Type")), "text/event-stream") {
		c.transport = "sse"
	}
	h := HeaderOf(res.Header)
	c.enter()
	head := rd.ReadHead(res.StatusCode, h)
	c.leave()
	c.meter(n, head.Meter)
	if res.StatusCode < 200 || res.StatusCode > 299 {
		body, err := io.ReadAll(io.LimitReader(res.Body, maxErrorBody))
		if err != nil && c.ctx.Err() != nil {
			return &failure{canceled: true}
		}
		return c.httpFailure(rd, &ErrReply{Status: res.StatusCode, Header: h, Body: body}, head.Keep)
	}
	r := &reading[M, E]{c: c, rd: rd, raw: head.Raw, status: res.StatusCode, hdr: h.Only(head.Keep), wd: wd}
	framer := head.Framer
	if framer == nil {
		framer = WholeBody
	}
	return r.run(framer(res.Body))
}

// sendWS 走 WebSocket：握手、发 Body，收到的每条消息是一个事件（TransportWebSocket）。held 不为 nil 时不握手，
// 在这条留着的连接上发（OutRequest.Reuse）。OutRequest.Keep 且读者说读完时，连接交给 c.keep（attempt 记下会话状态后留下）。
func (c *call[M, E]) sendWS(ctx context.Context, n *Node, or *OutRequest, rd UpstreamReader[E], cred Credential, wd *watchdog, held *heldWS) *failure {
	c.transport, c.reused = "ws", held != nil
	h := held
	var conn *WSConn
	var res *wsResponse
	if h == nil {
		var f *failure
		if conn, res, f = c.dialWS(ctx, n, or, cred, wd); f != nil {
			return f
		}
	} else {
		conn, res = h.conn, h.res
	}
	c.enter()
	head := rd.ReadHead(res.Status, res.Header)
	c.leave()
	c.meter(n, head.Meter)
	if conn == nil {
		return c.httpFailure(rd, &ErrReply{Status: res.Status, Header: res.Header, Body: res.Body}, head.Keep)
	}
	if h == nil && or.Keep {
		h = newHeldWS(conn, res)
	}
	closeConn := func() {
		if h != nil {
			h.close(0)
		} else {
			_ = conn.Close()
		}
	}
	stop := context.AfterFunc(ctx, closeConn)
	kept := false
	defer func() {
		if !kept {
			stop()
			closeConn()
		}
	}()
	if head.MaxMessage > 0 && len(or.Body) > head.MaxMessage {
		return c.wsTooLarge(rd)
	}
	if err := conn.WriteMessage(WSText, or.Body); err != nil {
		return c.sendFailed(n, err, wd.fired.Load())
	}
	r := &reading[M, E]{c: c, rd: rd, raw: head.Raw, status: http.StatusOK, hdr: wsReplyHeader(res.Header).Only(head.Keep), wd: wd,
		ws: conn, hold: or.Keep && h != nil, maxMessage: head.MaxMessage}
	fr := &wsFrames{c: conn, h: h}
	f := r.run(fr)
	c.logWSEnd(n, fr, f, wd.fired.Load())
	if f == nil && r.hold && fr.end == nil && stop() {
		kept = true
		c.keep = h
	}
	return f
}

// wsTooLarge 在要发的 WebSocket 消息超过握手声明的上限时调读者的可选 WSTooLarge 钩子；没实现时回 502 失败。
func (c *call[M, E]) wsTooLarge(rd UpstreamReader[E]) *failure {
	type hook interface {
		WSTooLarge(*Step[E])
	}
	h, ok := rd.(hook)
	if !ok {
		return &failure{real: true, f: Failure{Status: http.StatusBadGateway, Code: CodeAPI, Message: "上游的 WebSocket 消息超过上限"}}
	}
	var st Step[E]
	c.enter()
	h.WSTooLarge(&st)
	c.leave()
	f := &failure{real: true, f: Failure{Status: http.StatusBadGateway, Code: CodeAPI, Message: "上游的 WebSocket 消息超过上限"}}
	if st.Failure != nil {
		f.f, f.sig = *st.Failure, st.Signal
	}
	return f
}

// wsReplyHeader 是回复直通时写给客户端的头：握手回复里去掉 WebSocket 自己的头（Sec-WebSocket-*；逐跳的头由 WithoutHop 去）。
func wsReplyHeader(h Header) Header {
	var out Header
	for _, f := range h {
		if !strings.HasPrefix(strings.ToLower(f.Name), "sec-websocket-") {
			out = append(out, f)
		}
	}
	return out
}

// dialWS 握手。回的不是 101 时 conn 是 nil、res 是回复。
func (c *call[M, E]) dialWS(ctx context.Context, n *Node, or *OutRequest, cred Credential, wd *watchdog) (*WSConn, *wsResponse, *failure) {
	hd, err := fillHeader(or.Header, cred.Header, isWSTransportHeader)
	if err != nil {
		return nil, nil, c.slotFailure(n, err)
	}
	conn, res, err := dialerOf(c.s.client(n)).dialWS(ctx, n.Endpoint.BaseURL+or.Path, hd, or.TLS)
	if err != nil {
		return nil, nil, c.sendFailed(n, err, wd.fired.Load())
	}
	return conn, res, nil
}

// wsFrames 把 WebSocket 的消息当事件交出：对方的关闭帧算读完（io.EOF），由读者的 Finish 判断完整不完整。
// 记下收了几条消息、多少字节、读停在哪个错误上（断开原因的日志用，不记内容）。
type wsFrames struct {
	c     *WSConn
	h     *heldWS // 留着的连接：从它的读协程拿消息
	n     int     // 收到的消息条数
	bytes int64   // 收到的消息字节数（解压后）
	end   error   // 读停下的原因：对方的关闭帧（*WSCloseError）或读错误；读者说读完时为 nil
}

func (f *wsFrames) Next() (RawEvent, error) {
	var (
		k   WSKind
		p   []byte
		err error
	)
	if f.h != nil {
		k, p, err = f.h.read()
	} else {
		k, p, err = f.c.ReadMessage()
	}
	if err != nil {
		f.end = err
		var ce *WSCloseError
		if errors.As(err, &ce) {
			return RawEvent{}, io.EOF
		}
		return RawEvent{}, err
	}
	f.n++
	f.bytes += int64(len(p))
	return RawEvent{Frame: p, Value: k}, nil
}

// logWSEnd 记上游 WebSocket 为什么断（核心常开，查 502 用）：对方关的（关闭码和原因）还是读错误（种类），断在第几条消息。
// 读者说读完、核心自己关的不记。不记消息内容、请求头、令牌。尝试失败时记 Warn，成功（例：对方读完后关）记 Info。
func (c *call[M, E]) logWSEnd(n *Node, fr *wsFrames, f *failure, timedOut bool) {
	if fr.end == nil {
		return
	}
	kv := []any{"req", c.id, "node", n.ID, "msgs", fr.n, "bytes", fr.bytes, "kind", wsEndKind(fr.end, c.ctx.Err() != nil, timedOut)}
	var ce *WSCloseError
	if errors.As(fr.end, &ce) {
		kv = append(kv, "close_code", ce.Code, "close_reason", clip(ce.Reason, 123))
	} else {
		kv = append(kv, "err", errString(fr.end))
	}
	level := LevelInfo
	if f != nil {
		level = LevelWarn
		kv = append(kv, "status", f.f.Status, "truncated", f.outcome == Truncated, "events", strings.Join(c.events, " "))
	}
	c.s.log(level, "上游 WebSocket 断了", kv...)
}

// wsEndKind 是读停下的种类：close（对方发了关闭帧）、eof（对方没发关闭帧就断了 TCP）、reset（对方重置连接）、
// timeout（看门狗到点，本端关的）、client_gone（客户端走了，本端关的）、closed（本端关的，别的原因）、
// net_timeout（读超时）、protocol（帧不合协议）、too_big（消息超过上限）、tls（TLS 层的错误）、other。
func wsEndKind(err error, clientGone, timedOut bool) string {
	var ce *WSCloseError
	var ne net.Error
	switch {
	case errors.As(err, &ce):
		return "close"
	case clientGone:
		return "client_gone"
	case timedOut:
		return "timeout"
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "eof"
	case errors.Is(err, syscall.ECONNRESET):
		return "reset"
	case errors.Is(err, net.ErrClosed):
		return "closed"
	case errors.As(err, &ne) && ne.Timeout():
		return "net_timeout"
	case errors.Is(err, errWSProtocol):
		return "protocol"
	case errors.Is(err, errWSTooBig):
		return "too_big"
	case strings.Contains(err.Error(), "tls:"):
		return "tls"
	}
	return "other"
}

// clip 截到最多 n 字节（不切开 UTF-8 字符）。
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// input 是这次尝试 Build 的输入。中间值按需懒解析：转换器调 Request 时才解码，一个客户端请求最多一次，失败也是客户端的错。
func (c *call[M, E]) input() Input[M] {
	if c.side {
		return convert.MidInput(c.req, c.mid)
	}
	if !c.inputReady {
		c.lazyIn = convert.NewInput(c.req, func() (*M, error) {
			if c.mid != nil {
				return c.mid, nil
			}
			m, err := c.client.Decode(c.req)
			if err != nil {
				return nil, err
			}
			c.mid = m
			return m, nil
		})
		c.inputReady = true
	}
	return c.lazyIn
}

// mergeAttrs 合节点属性和随凭据来的属性，同名时凭据的盖节点的。都不改，要合时建新的。
func mergeAttrs(node, cred Attrs) Attrs {
	if len(cred) == 0 {
		return node
	}
	out := make(Attrs, len(node)+len(cred))
	for k, v := range node {
		out[k] = v
	}
	for k, v := range cred {
		out[k] = v
	}
	return out
}

// credential 取这次尝试的凭据：RetrySame 刷新过就用新的。
func (c *call[M, E]) credential(n *Node) (Credential, *failure) {
	if c.cred != nil {
		cr := *c.cred
		return cr, nil
	}
	ctx := c.ctx
	if len(c.exclude) > 0 {
		ctx = context.WithValue(ctx, excludeKey{}, maps.Clone(c.exclude))
	}
	if c.pinned {
		ctx = context.WithValue(ctx, pinnedKey{}, true)
	}
	cr, err := c.s.cfg.Credentials.Get(ctx, n.ID, n.Gen)
	if err == nil {
		return cr, nil
	}
	if c.ctx.Err() != nil {
		return Credential{}, &failure{canceled: true}
	}
	var ce *CredError
	if !errors.As(err, &ce) {
		ce = &CredError{Kind: Later, Until: c.s.cfg.Now().Add(10 * time.Minute), Err: err}
	}
	return Credential{}, c.credFailure(n, ce)
}

// credFailure：凭据取不到。节点摘除到 Until，换节点。
func (c *call[M, E]) credFailure(n *Node, ce *CredError) *failure {
	kind, reason := ce.SignalKind, ce.Reason
	if kind == "" {
		kind = convert.KindAuth
	}
	if reason == "" {
		reason = "credential"
	}
	if kind == convert.KindAuth {
		c.s.log(LevelWarn, "取不到凭据", "req", c.id, "node", n.ID, "err", errString(ce.Err))
	} else {
		c.s.log(LevelInfo, "这一次尝试没发出去", "req", c.id, "node", n.ID, "reason", reason, "err", errString(ce.Err))
	}
	f := ce.Failure
	if f.Status == 0 {
		f = c.s.explain(ExplainCredential, explainFailure(http.StatusServiceUnavailable, CodeAPI, "节点 "+n.ID+" 的凭据不可用"),
			ExplainInfo{RequestID: c.id, Pool: c.pool.pool.Name, RouteKey: c.ins.RouteKey, Cred: ce.Kind})
	}
	return &failure{f: f, sig: Signal{Then: RetryOther, EjectUntil: ce.Until, Reason: reason, Kind: kind}, noAttempt: true}
}

func (c *call[M, E]) meter(n *Node, ms []Meter) {
	if len(ms) == 0 {
		return
	}
	if c.side {
		c.sideMeters = append(c.sideMeters, ms...)
	}
	if r := c.s.cfg.Reporter; r != nil {
		r.Meter(n.ID, n.Gen, ms)
	}
}

// 没拿到上游的内容（还没有可写出的）时的三种失败：连不上、首字节超时、空回复。都换节点再试（RetryOther），不摘除这个节点：
// 这时什么都没写给客户端，换个节点重发不会让客户端看到两份；是不是这个节点坏了说不准（网络抖一下、上游一时卡住），
// 不冷却它，只在这个请求里排除（照 CPA conductor_cooldown.go 3416-3449：传输层错误重试、不冷却；ab97187 #7732：空流换号）。
// 已经写给客户端的（已提交），handle 照旧在流里写错误、不再试。Mode.Once 的请求不换节点（attempt 改回 Return）。
const (
	reasonNetwork   = "network"    // 连不上上游、上游的流在可写出前断了
	reasonTimeout   = "timeout"    // 首字节超时（看门狗在可写出前到点）
	reasonEmptyBody = "empty_body" // 上游的回复读完了，没有可写出的内容
)

// sendFailed：没拿到回复。客户端断开时不再试；超时、连不上换节点再试（见上）。
func (c *call[M, E]) sendFailed(n *Node, err error, timedOut bool) *failure {
	switch {
	case c.ctx.Err() != nil:
		return &failure{canceled: true}
	case timedOut:
		return timeoutFailure()
	}
	c.s.log(LevelInfo, "连不上上游", "req", c.id, "node", n.ID, "err", errString(err))
	return &failure{f: c.s.explain(ExplainNetwork, explainFailure(http.StatusBadGateway, CodeAPI, "连不上上游（请求编号 "+c.id+"）"),
		ExplainInfo{RequestID: c.id, Pool: c.pool.pool.Name, RouteKey: c.ins.RouteKey}), sig: Signal{Then: RetryOther, Reason: reasonNetwork}}
}

func timeoutFailure() *failure {
	return &failure{f: Failure{Status: http.StatusGatewayTimeout, Code: CodeTimeout, Message: "上游太久没回"}, sig: Signal{Then: RetryOther, Reason: reasonTimeout}}
}

// httpFailure 把上游的错误回复交给读者判断。给客户端的错误头只留读者在 ReadHead 说能转的（Head.Keep）。
func (c *call[M, E]) httpFailure(rd UpstreamReader[E], e *ErrReply, keep []string) *failure {
	c.enter()
	v := rd.Classify(e)
	c.leave()
	v.Failure.Header = v.Failure.Header.Only(keep)
	return &failure{real: true, f: v.Failure, sig: v.Signal}
}

// reading 是一次 2xx 回复的读取：分帧 → 读者 → 先攒后写。
type reading[M, E any] struct {
	c          *call[M, E]
	rd         UpstreamReader[E]
	raw        bool
	status     int
	hdr        Header
	wd         *watchdog
	ws         *WSConn // WebSocket 时：Step.Send 往这里发，Step.Done 时关
	hold       bool    // WebSocket 且 OutRequest.Keep：Step.Done 时不关（留给下一个请求）
	maxMessage int     // WebSocket 发送单条上限（握手回复头，0 不限）

	step     Step[E]
	meterBuf [4]Meter // step.Meter 一开始指向它：读者交的计量（例：4 个 token 数）不多分配
	pending  []E
	rawPend  []RawEvent
	flushed  bool // 读者报过可写出
	headed   bool // 回复直通时调过 Head
}

func (r *reading[M, E]) run(fr FrameReader) *failure {
	r.step.Meter = r.meterBuf[:0]
	for {
		ev, err := fr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return r.broken()
		}
		r.c.noteEvent(ev.Frame, r.ws != nil)
		r.step.Reset()
		r.c.enter()
		r.rd.Feed(ev, &r.step)
		r.c.leave()
		if f := r.take(); f != nil {
			return f
		}
		if f := r.send(); f != nil {
			return f
		}
		r.wd.tick(r.flushed)
		if r.step.Done {
			break
		}
	}
	if r.ws != nil && !r.hold {
		_ = r.ws.CloseWith(1000, "")
	}
	r.step.Reset()
	r.c.enter()
	complete := r.rd.Finish(&r.step)
	r.c.leave()
	if f := r.take(); f != nil {
		return f
	}
	switch {
	case !complete && r.flushed:
		return &failure{f: Failure{Status: http.StatusBadGateway, Code: CodeAPI, Message: "上游的流没结束就断了"}, outcome: Truncated}
	case !complete: // 流没结束、一点可写出的都没有：空回复，换节点再试
		return &failure{f: Failure{Status: http.StatusBadGateway, Code: CodeAPI, Message: "上游的流没结束就断了"}, sig: Signal{Then: RetryOther, Reason: reasonEmptyBody}}
	case !r.flushed:
		return &failure{f: Failure{Status: http.StatusBadGateway, Code: CodeAPI, Message: "上游没回任何内容"}, sig: Signal{Then: RetryOther, Reason: reasonEmptyBody}}
	}
	if err := r.c.finishWriter(); err != nil {
		return &failure{canceled: true}
	}
	return nil
}

// take 处理读者这一步的输出：计量、攒事件、可写出就写、流里失败。
func (r *reading[M, E]) take() *failure {
	s := &r.step
	// 首个语义输出到达（Step.Content 由读者显式给；没给的按 Flush 带载荷算，跳过 message_start 等元数据）。
	// 只在客户端流式、对话操作、上游实际按 sse/ws 回时记；非流式和失败记录里不写。
	content := s.Content || (s.Flush && (len(s.Events) != 0 || len(s.Raw) != 0))
	if s.ContentSet {
		content = s.Content
	}
	if content && !r.c.firstTokenSet && r.c.ins.ClientStream && r.c.ins.Op == "" && (r.c.transport == "sse" || r.c.transport == "ws") {
		d := r.c.s.cfg.Now().Sub(r.c.start)
		if d < 0 {
			d = 0
		}
		r.c.firstToken, r.c.firstTokenSet = d, true
	}
	if s.Session != nil {
		r.c.session = s.Session
	}
	r.c.meters = mergeMeters(r.c.meters, s.Meter)
	r.c.meter(r.c.node, perAttempt(s.Meter))
	if r.raw && !r.headed {
		r.hdr = append(r.hdr, s.Header...)
	}
	if r.raw {
		if len(s.Events) != 0 {
			return &failure{fatal: true, f: Failure{Status: http.StatusInternalServerError, Code: CodeAPI, Message: "转换器违规：回复按 Raw 写却给出了中间事件"}}
		}
		r.rawPend = append(r.rawPend, s.Raw...)
	} else {
		if len(s.Raw) != 0 {
			return &failure{fatal: true, f: Failure{Status: http.StatusInternalServerError, Code: CodeAPI, Message: "转换器违规：回复按转换写却给出了原始帧"}}
		}
		r.pending = append(r.pending, s.Events...)
	}
	if s.Flush {
		r.flushed = true
	}
	if r.flushed {
		if err := r.write(); err != nil {
			return &failure{canceled: true}
		}
	} else if len(r.pending)+len(r.rawPend) > r.c.s.cfg.MaxPending {
		return &failure{f: Failure{Status: http.StatusBadGateway, Code: CodeAPI, Message: "上游一直没有可写出的内容"}, sig: Signal{Then: RetryOther, Reason: reasonEmptyBody}}
	}
	if s.Failure != nil {
		return &failure{real: true, f: *s.Failure, sig: s.Signal}
	}
	return nil
}

// send 发读者在 Step.Send 里给的消息（只在 WebSocket 时）。
func (r *reading[M, E]) send() *failure {
	if len(r.step.Send) == 0 {
		return nil
	}
	if r.ws == nil {
		return &failure{fatal: true, f: Failure{Status: http.StatusInternalServerError, Code: CodeAPI, Message: "转换器在 HTTP 回复里要发消息（Step.Send 只在 WebSocket 时用）"}}
	}
	for _, m := range r.step.Send {
		if r.maxMessage > 0 && len(m) > r.maxMessage {
			return r.c.wsTooLarge(r.rd)
		}
		if err := r.ws.WriteMessage(WSText, m); err != nil {
			return r.broken()
		}
	}
	return nil
}

// write 把攒着的写出去。
func (r *reading[M, E]) write() error {
	w := r.c.writer(false)
	o := r.c.out
	if r.raw {
		if len(r.rawPend) == 0 {
			return nil
		}
		if !r.headed {
			r.headed = true
			r.c.enter()
			err := w.Head(o, r.status, WithoutHop(r.hdr))
			r.c.leave()
			if err != nil {
				return err
			}
		}
		for _, ev := range r.rawPend {
			r.c.enter()
			err := w.WriteRaw(o, ev)
			r.c.leave()
			if err != nil {
				return err
			}
		}
		clear(r.rawPend)
		r.rawPend = r.rawPend[:0]
		return nil
	}
	if len(r.pending) == 0 {
		return nil
	}
	r.c.enter()
	err := w.Write(o, r.pending)
	r.c.leave()
	clear(r.pending)
	r.pending = r.pending[:0]
	return err
}

// broken 是读流出错：客户端断开、超时或网络断了。还没有可写出的内容时换节点再试（见 sendFailed 上面）；
// 有了就是流断了（handle 看已提交，在流里写错误）。
func (r *reading[M, E]) broken() *failure {
	switch {
	case r.c.ctx.Err() != nil:
		return &failure{canceled: true}
	case r.wd.fired.Load() && !r.flushed:
		return timeoutFailure()
	case r.wd.fired.Load():
		return &failure{f: Failure{Status: http.StatusGatewayTimeout, Code: CodeTimeout, Message: "上游太久没回"}}
	case !r.flushed:
		return &failure{f: Failure{Status: http.StatusBadGateway, Code: CodeAPI, Message: "上游的流没结束就断了"}, sig: Signal{Then: RetryOther, Reason: reasonNetwork}}
	}
	return &failure{f: Failure{Status: http.StatusBadGateway, Code: CodeAPI, Message: "上游的流没结束就断了"}, outcome: Truncated}
}

// perAttempt 是按尝试的计量（交给业务包记这个节点的，例：流里来的用量窗口）。没有时返回 nil，不分配。
func perAttempt(ms []Meter) []Meter {
	var out []Meter
	for _, m := range ms {
		if m.Scope == PerAttempt {
			out = append(out, m)
		}
	}
	return out
}

// mergeMeters 合并 PerRequest 的计量：Add 的累加，别的替换。
func mergeMeters(acc, ms []Meter) []Meter {
	for _, m := range ms {
		if m.Scope != PerRequest {
			continue
		}
		found := false
		for i := range acc {
			if acc[i].Name == m.Name {
				if m.Add {
					acc[i].Value += m.Value
				} else {
					acc[i].Value = m.Value
				}
				found = true
				break
			}
		}
		if !found {
			acc = append(acc, m)
		}
	}
	return acc
}

// watchdog 管两个超时：发出到可写出不超过 first，两个事件之间不超过 idle。到点就取消这次尝试。
type watchdog struct {
	mu       sync.Mutex
	t        *time.Timer
	deadline time.Time
	idle     time.Duration
	flushed  bool
	fired    atomic.Bool
}

func newWatchdog(cancel context.CancelFunc, first, idle time.Duration) *watchdog {
	w := &watchdog{deadline: time.Now().Add(first), idle: idle}
	if first <= 0 && idle <= 0 {
		return w
	}
	if first <= 0 {
		first = idle
		w.deadline = time.Now().Add(first)
	}
	w.t = time.AfterFunc(first, func() {
		w.fired.Store(true)
		cancel()
	})
	return w
}

// tick 在收到一个事件后调用：重新计时。
func (w *watchdog) tick(flushed bool) {
	if w.t == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.flushed = w.flushed || flushed
	d := w.idle
	if d <= 0 {
		d = time.Until(w.deadline)
		if w.flushed {
			w.t.Stop()
			return
		}
	} else if !w.flushed {
		d = min(d, time.Until(w.deadline))
	}
	w.t.Reset(max(d, 0))
}

func (w *watchdog) stop() {
	if w.t != nil {
		w.t.Stop()
	}
}
