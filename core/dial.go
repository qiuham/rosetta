package core

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	utls "github.com/refraction-networking/utls"
	"golang.org/x/net/proxy"

	"rosetta/sdk/netguard"
)

// 拨上游连接：TCP、经代理（HTTP CONNECT、https 代理、SOCKS5）、TLS。WebSocket 和带档案的 HTTP（conns.go）共用。
// 代理、拨号函数、根证书取自节点的 http.Client（本机就是 HTTPS_PROXY），和不带档案时标准库的做法一样；
// 客户端没有拨号函数时用 netguard.Dial（测试时只连本机，sdk/netguard）。

// dialer 是拨上游用的东西：从节点的 http.Client 里取，没有时用默认值。
type dialer struct {
	proxy   func(*http.Request) (*url.URL, error)
	dial    func(ctx context.Context, network, addr string) (net.Conn, error)
	tls     *tls.Config
	timeout time.Duration // TLS 握手上限；0 不限（请求的 ctx 照样管）
}

func dialerOf(c *http.Client) dialer {
	d := dialer{dial: netguard.Dial, timeout: 10 * time.Second}
	if c == nil {
		return d
	}
	if t, ok := c.Transport.(*http.Transport); ok {
		d.proxy, d.tls, d.timeout = t.Proxy, t.TLSClientConfig, t.TLSHandshakeTimeout
		if t.DialContext != nil {
			d.dial = t.DialContext
		}
	}
	return d
}

// target 是一个上游地址拆出来的东西。
type target struct {
	u      *url.URL
	secure bool
	addr   string // 主机:端口
	host   string // Host 头的值：默认端口不写
}

func parseTarget(rawURL string) (target, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return target{}, err
	}
	t := target{u: u, host: u.Host}
	switch u.Scheme {
	case "https", "wss":
		t.secure = true
	case "http", "ws":
	default:
		return t, fmt.Errorf("地址的 scheme %q 不对", u.Scheme)
	}
	port, def := u.Port(), "80"
	if t.secure {
		def = "443"
	}
	if port == "" || port == def {
		port, t.host = def, u.Hostname()
	}
	t.addr = net.JoinHostPort(u.Hostname(), port)
	return t, nil
}

// proxyFor 按节点 http.Client 的代理设置（例：http.ProxyFromEnvironment）找这个地址的代理；不走代理时返回 nil。
func (d dialer) proxyFor(t target) (*url.URL, error) {
	if d.proxy == nil {
		return nil, nil
	}
	pu := *t.u
	pu.Scheme = "http"
	if t.secure {
		pu.Scheme = "https"
	}
	p, err := d.proxy(&http.Request{URL: &pu, Header: http.Header{}})
	if err == nil && p != nil {
		switch p.Scheme {
		case "http", "https", "socks5", "socks5h":
		default:
			err = fmt.Errorf("不支持 %s 代理", p.Scheme)
		}
	}
	return p, err
}

// connect 拨到 t 的 TCP 隧道：有代理时先连代理，HTTP 代理发 CONNECT（代理是 https 时先和代理做 TLS），SOCKS5 代理走 SOCKS5。
// 经代理时，隧道没建成的错误包成 net.OpError{Op: "proxyconnect"}，和标准库一样：调用方据此知道请求肯定没发到上游
// （例：executor/oauth 认“刷新请求没发出去”）。
func (d dialer) connect(ctx context.Context, t target) (net.Conn, error) {
	p, err := d.proxyFor(t)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return d.dial(ctx, "tcp", t.addr)
	}
	conn, err := d.viaProxy(ctx, p, t)
	if err != nil {
		return nil, &net.OpError{Op: "proxyconnect", Net: "tcp", Err: err}
	}
	return conn, nil
}

// viaProxy 经代理 p 建到 t 的隧道。
func (d dialer) viaProxy(ctx context.Context, p *url.URL, t target) (net.Conn, error) {
	if strings.HasPrefix(p.Scheme, "socks5") {
		return d.socks5(ctx, p, t.addr)
	}
	pt, err := parseTarget(p.String())
	if err != nil {
		return nil, err
	}
	conn, err := d.dial(ctx, "tcp", pt.addr)
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if pt.secure {
		if conn, err = (dialer{}).handshakeStd(ctx, conn, p.Hostname()); err != nil {
			return nil, ctxErr(ctx, err)
		}
	}
	if err := tunnel(conn, t.addr, p.User); err != nil {
		_ = conn.Close()
		return nil, ctxErr(ctx, err)
	}
	return conn, nil
}

// socks5 经 SOCKS5 代理连 addr（有账号时用户名密码认证）。
func (d dialer) socks5(ctx context.Context, p *url.URL, addr string) (net.Conn, error) {
	var auth *proxy.Auth
	if p.User != nil {
		pw, _ := p.User.Password()
		auth = &proxy.Auth{User: p.User.Username(), Password: pw}
	}
	host := p.Host
	if p.Port() == "" {
		host = net.JoinHostPort(p.Hostname(), "1080")
	}
	sd, err := proxy.SOCKS5("tcp", host, auth, ctxDialer(d.dial))
	if err != nil {
		return nil, err
	}
	return sd.(proxy.ContextDialer).DialContext(ctx, "tcp", addr)
}

type ctxDialer func(ctx context.Context, network, addr string) (net.Conn, error)

func (f ctxDialer) Dial(network, addr string) (net.Conn, error) {
	return f(context.Background(), network, addr)
}

func (f ctxDialer) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	return f(ctx, network, addr)
}

// tunnel 发 CONNECT（只带 Host，有账号时带 Proxy-Authorization），读代理的回复。
func tunnel(conn net.Conn, addr string, user *url.Userinfo) error {
	var b bytes.Buffer
	b.WriteString("CONNECT " + addr + " HTTP/1.1\r\nHost: " + addr + "\r\n")
	if user != nil {
		pw, _ := user.Password()
		b.WriteString("Proxy-Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte(user.Username()+":"+pw)) + "\r\n")
	}
	b.WriteString("\r\n")
	if _, err := conn.Write(b.Bytes()); err != nil {
		return err
	}
	// 一个字节一个字节读回复头：不能多读，后面是隧道里的字节。
	var resp bytes.Buffer
	one := make([]byte, 1)
	for !bytes.HasSuffix(resp.Bytes(), []byte("\r\n\r\n")) {
		if resp.Len() > 8<<10 {
			return errors.New("代理回的 CONNECT 回复头太长")
		}
		if _, err := conn.Read(one); err != nil {
			return err
		}
		resp.WriteByte(one[0])
	}
	line, _, _ := strings.Cut(resp.String(), "\r\n")
	if f := strings.Fields(line); len(f) < 2 || f[1] != "200" {
		return fmt.Errorf("代理拒绝 CONNECT：%s", line)
	}
	return nil
}

// handshake 在 conn 上做 TLS：有档案时照档案写 ClientHello（utls，ws 为真时用档案里 WebSocket 连接的 ALPN），
// 没有时用 crypto/tls、不带 ALPN。
// 证书照常校验：只取节点客户端的根证书和服务器名，不认 InsecureSkipVerify。返回谈成的应用协议（ALPN）。失败时关掉 conn。
func (d dialer) handshake(ctx context.Context, conn net.Conn, host string, p *TLSProfile, ws bool) (net.Conn, string, error) {
	if d.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, d.timeout)
		defer cancel()
	}
	if p == nil {
		tc, err := d.handshakeStd(ctx, conn, host)
		if err != nil {
			return nil, "", err
		}
		return tc, tc.(*tls.Conn).ConnectionState().NegotiatedProtocol, nil
	}
	cfg := &utls.Config{ServerName: host}
	if d.tls != nil {
		cfg.RootCAs = d.tls.RootCAs
		if d.tls.ServerName != "" {
			cfg.ServerName = d.tls.ServerName
		}
	}
	spec, err := specOf(p, ws)
	if err != nil {
		_ = conn.Close()
		return nil, "", err
	}
	uc := utls.UClient(conn, cfg, utls.HelloCustom)
	if err := uc.ApplyPreset(spec); err != nil {
		_ = conn.Close()
		return nil, "", fmt.Errorf("TLS 档案用不上：%w", err)
	}
	if err := uc.HandshakeContext(ctx); err != nil {
		_ = conn.Close()
		return nil, "", err
	}
	return uc, uc.ConnectionState().NegotiatedProtocol, nil
}

// handshakeStd 用 crypto/tls 做 TLS（不带档案的 WebSocket 和 https 代理用）。证书照常校验。失败时关掉 conn。
func (d dialer) handshakeStd(ctx context.Context, conn net.Conn, host string) (net.Conn, error) {
	cfg := &tls.Config{}
	if d.tls != nil {
		cfg = d.tls.Clone()
	}
	cfg.InsecureSkipVerify = false
	if cfg.ServerName == "" {
		cfg.ServerName = host
	}
	cfg.NextProtos = nil // 不带 ALPN：WebSocket、https 代理都只走 HTTP/1.1
	tc := tls.Client(conn, cfg)
	if err := tc.HandshakeContext(ctx); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return tc, nil
}

func ctxErr(ctx context.Context, err error) error {
	if err != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}
