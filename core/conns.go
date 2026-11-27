package core

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"slices"
	"sync"
	"time"

	"golang.org/x/net/http2"
)

// conns 是带 TLS 档案的 HTTP 请求用的连接池（OutRequest.TLS 不为 nil 时）。按（节点客户端、档案、scheme、地址）分：
// 节点客户端是每个节点自己的（Server.client，按节点 + 世代分），所以不同节点不共用连接；它也给代理、拨号、根证书（dialerOf）。
// 档案定 ClientHello 的样子。
//   - TLS 谈成 h2：x/net/http2 的标准客户端连接（Transport.NewClientConn）跑在这条 TLS 连接上，一条连接多条流；
//     同一个池子正在拨连接时，别的请求等它，不另拨（一个主机一条连接）。
//   - 谈成 http/1.1 或地址是 http://：核心自己写 HTTP/1.1（h1.go），一个请求一条连接，回复读完放回空闲表复用。
//
// 空闲连接 90 秒后关（照标准库 IdleConnTimeout 的默认值）。复用的连接在请求还没被处理时坏了（对方已关、GOAWAY），
// 换一条新连接重发一次。
type conns struct {
	mu    sync.Mutex
	pools map[connKey]*connPool
	idle  time.Duration
	h2    *h2Transport // 只用来建客户端连接（NewClientConn），不拨号
}

// h2Conn 是 x/net/http2 的客户端连接。x/net 把它标成弃用、让用 net/http 的 ClientConn，但 net/http 只认 *tls.Conn 才走
// HTTP/2，跑不到 utls 的连接上；照 CPA（utls_client.go）用 x/net/http2。
type (
	h2Conn      = http2.ClientConn //nolint:staticcheck // 见上
	h2Transport = http2.Transport  //nolint:staticcheck // 见上
)

// errRetryable 是请求还没被对方处理（复用的连接已被对方关了、GOAWAY），可以换连接重发。
var errRetryable = errors.New("连接不能用了，请求没被处理")

type connKey struct {
	client *http.Client // 节点自己的客户端：不同节点不共用连接
	prof   string       // 档案的内容（TLSProfile.key）：配置重载以后档案的指针变了、内容没变时照样复用连接
	secure bool
	addr   string
}

type connPool struct {
	h2      []*h2Conn
	h1      []*h1Conn     // 空闲的
	dialing chan struct{} // 正在拨可能谈成 h2 的连接
}

func newConns() *conns {
	return &conns{pools: map[connKey]*connPool{}, idle: 90 * time.Second,
		h2: &h2Transport{IdleConnTimeout: 90 * time.Second, DisableCompression: true}}
}

// dialError 包着“没拿到连接”的错误（拨号、TLS 握手、连代理失败）：请求还没写出去。文字照旧。
type dialError struct{ err error }

func (e dialError) Error() string { return e.err.Error() }
func (e dialError) Unwrap() error { return e.err }

// do 发一个带档案的 HTTP 请求。拿不到连接时错误是 dialError。h 是填好凭据的整份头（传输占位还在）。
func (cs *conns) do(ctx context.Context, client *http.Client, p *TLSProfile, pkey string, method, rawURL string, h Header, body []byte, chunked bool) (*http.Response, error) {
	t, err := parseTarget(rawURL)
	if err != nil {
		return nil, err
	}
	if t.u.Scheme != "http" && t.u.Scheme != "https" {
		return nil, errors.New("HTTP 请求的地址要是 http 或 https")
	}
	k := connKey{client: client, prof: pkey, secure: t.secure, addr: t.addr}
	d := dialerOf(client)
	for try := 0; ; try++ {
		h2c, h1c, reused, err := cs.get(ctx, k, p, t, d)
		if err != nil {
			return nil, dialError{err}
		}
		var res *http.Response
		if h2c != nil {
			res, err = roundTripH2(ctx, h2c, method, rawURL, h, body, chunked)
		} else {
			res, err = h1c.roundTrip(ctx, method, t, h, body, chunked, func(c *h1Conn) { cs.putH1(k, c) })
		}
		if errors.Is(err, errRetryable) && (reused || try == 0) && try < 2 && ctx.Err() == nil {
			continue
		}
		if errors.Is(err, errRetryable) {
			err = errors.New("上游连接断了，请求没被处理")
		}
		return res, err
	}
}

// roundTripH2 在 x/net/http2 的客户端连接上发请求：头交给它写（头名小写、顺序由它定），传输头不写（它自己写长度）。
func roundTripH2(ctx context.Context, cc *h2Conn, method, rawURL string, h Header, body []byte, chunked bool) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, rawURL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	if chunked {
		req.ContentLength = -1
	}
	for _, f := range h {
		if f.Slot != SlotTransport && !IsTransportHeader(f.Name) {
			req.Header[f.Name] = append(req.Header[f.Name], f.Value)
		}
	}
	res, err := cc.RoundTrip(req)
	if err != nil && ctx.Err() == nil && isRetryableH2(err) {
		return nil, errRetryable
	}
	return res, err
}

// isRetryableH2：x/net/http2 说请求没发出去（连接已关、GOAWAY 后的流、REFUSED_STREAM）。
func isRetryableH2(err error) bool {
	var se http2.StreamError
	if errors.As(err, &se) && se.Code == http2.ErrCodeRefusedStream {
		return true
	}
	var ga http2.GoAwayError //nolint:staticcheck // x/net/http2 的 ClientConn 还是报这个错误
	return errors.As(err, &ga) || errors.Is(err, http2.ErrNoCachedConn) || errors.Is(err, net.ErrClosed)
}

// get 拿一条能发请求的连接：有能接新请求的 h2 连接就用，有空闲的 HTTP/1.1 连接就用，否则拨新的。
func (cs *conns) get(ctx context.Context, k connKey, p *TLSProfile, t target, d dialer) (*h2Conn, *h1Conn, bool, error) {
	for {
		cs.mu.Lock()
		pl := cs.pools[k]
		if pl == nil {
			pl = &connPool{}
			cs.pools[k] = pl
		}
		pl.h2 = slices.DeleteFunc(pl.h2, func(c *h2Conn) bool { return c.State().Closed || c.State().Closing })
		for _, c := range pl.h2 {
			if c.CanTakeNewRequest() {
				cs.mu.Unlock()
				return c, nil, true, nil
			}
		}
		if wait := pl.dialing; wait != nil {
			cs.mu.Unlock()
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return nil, nil, false, ctx.Err()
			}
		}
		for len(pl.h1) > 0 {
			c := pl.h1[len(pl.h1)-1]
			pl.h1 = pl.h1[:len(pl.h1)-1]
			if c.take() {
				cs.mu.Unlock()
				return nil, c, true, nil
			}
		}
		mayH2 := t.secure && slices.Contains(p.ALPNProtocols, "h2")
		var done chan struct{}
		if mayH2 {
			done = make(chan struct{})
			pl.dialing = done
		}
		cs.mu.Unlock()
		h2c, h1c, err := cs.dial(ctx, p, t, d)
		if mayH2 {
			cs.mu.Lock()
			pl.dialing = nil
			if h2c != nil {
				pl.h2 = append(pl.h2, h2c)
			}
			close(done)
			cs.mu.Unlock()
		}
		return h2c, h1c, false, err
	}
}

// dial 拨一条新连接：经代理、照档案做 TLS；谈成 h2 时建 x/net/http2 的客户端连接，否则是 HTTP/1.1。
func (cs *conns) dial(ctx context.Context, p *TLSProfile, t target, d dialer) (*h2Conn, *h1Conn, error) {
	nc, err := d.connect(ctx, t)
	if err != nil {
		return nil, nil, err
	}
	if !t.secure {
		return nil, newH1Conn(nc), nil
	}
	stop := context.AfterFunc(ctx, func() { _ = nc.Close() })
	tc, proto, err := d.handshake(ctx, nc, t.u.Hostname(), p, false)
	stop()
	if err != nil {
		return nil, nil, ctxErr(ctx, err)
	}
	if proto == "h2" {
		cc, err := cs.h2.NewClientConn(tc) //nolint:staticcheck // 见 h2Conn
		if err != nil {
			_ = tc.Close()
			return nil, nil, err
		}
		return cc, nil, nil
	}
	return nil, newH1Conn(tc), nil
}

// putH1 回复读完、能复用的 HTTP/1.1 连接放回空闲表。
func (cs *conns) putH1(k connKey, c *h1Conn) {
	c.idle()
	cs.mu.Lock()
	pl := cs.pools[k]
	if pl != nil {
		pl.h1 = append(pl.h1, c)
	}
	cs.mu.Unlock()
	if pl == nil { // 节点已从快照里拿掉（drop）：不再复用
		if c.take() {
			_ = c.nc.Close()
		}
		return
	}
	time.AfterFunc(cs.idle, func() { cs.expireH1(k, c) })
}

// expireH1 空闲到时的 HTTP/1.1 连接关掉（中间被拿走用过的不关）。
func (cs *conns) expireH1(k connKey, c *h1Conn) {
	cs.mu.Lock()
	pl := cs.pools[k]
	if pl == nil || !slices.Contains(pl.h1, c) || time.Since(c.idleSince()) < cs.idle {
		cs.mu.Unlock()
		return
	}
	pl.h1 = slices.DeleteFunc(pl.h1, func(x *h1Conn) bool { return x == c })
	cs.mu.Unlock()
	if c.take() {
		_ = c.nc.Close()
	}
}

// drop 忘掉节点客户端 client 的全部连接池（节点从快照里拿掉时，Server.dropClients 调）：空闲的关掉，
// 正在用的 HTTP/1.1 连接用完不再放回（putH1 找不到池子），h2 连接没有流了就关。
func (cs *conns) drop(client *http.Client) {
	cs.mu.Lock()
	var h2s []*h2Conn
	var h1s []*h1Conn
	for k, pl := range cs.pools {
		if k.client != client {
			continue
		}
		h2s = append(h2s, pl.h2...)
		h1s = append(h1s, pl.h1...)
		delete(cs.pools, k)
	}
	cs.mu.Unlock()
	for _, c := range h2s {
		go func() { _ = c.Shutdown(context.Background()) }() // 等正在跑的流做完再关
	}
	for _, c := range h1s {
		if c.take() {
			_ = c.nc.Close()
		}
	}
}

// closeIdle 关掉全部空闲连接（测试和关停用）。正在用的连接不动。h2 连接的空闲由 x/net/http2 自己按 IdleConnTimeout 关。
func (cs *conns) closeIdle() {
	cs.mu.Lock()
	var h2s []*h2Conn
	var h1s []*h1Conn
	for _, pl := range cs.pools {
		keep := pl.h2[:0]
		for _, c := range pl.h2 {
			if st := c.State(); st.StreamsActive == 0 && st.StreamsReserved == 0 && st.StreamsPending == 0 {
				h2s = append(h2s, c)
			} else {
				keep = append(keep, c)
			}
		}
		pl.h2 = keep
		h1s = append(h1s, pl.h1...)
		pl.h1 = nil
	}
	cs.mu.Unlock()
	for _, c := range h2s {
		_ = c.Shutdown(context.Background())
	}
	for _, c := range h1s {
		if c.take() {
			_ = c.nc.Close()
		}
	}
}
