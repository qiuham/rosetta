package core

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 带档案的 HTTP/1.1 请求：核心自己写请求行和头块，请求头照转换器给的顺序和大小写写到线上（TLS 谈成 http/1.1、
// 或地址是 http:// 时）。Host、长度头写在 SlotTransport 占的位置；没占位时 Host 排最前、长度头排最后。
// Connection 占了位时写 keep-alive；没占位时不写。
// 不补别的头（不补 Accept-Encoding、User-Agent）。读回复用标准库的 http.ReadResponse；回复体读完、双方都没说要关时，
// 连接放回池子复用。

type h1Conn struct {
	nc net.Conn
	br *bufio.Reader

	mu     sync.Mutex
	idleAt time.Time
	watch  chan error // 空闲时看着连接：对方关了或发了字节就不能复用
}

func newH1Conn(nc net.Conn) *h1Conn { return &h1Conn{nc: nc, br: bufio.NewReaderSize(nc, 32<<10)} }

// writeHead 写请求行和头块。
func writeHead(b []byte, method string, t target, h Header, n int, chunked bool) []byte {
	b = append(b, method...)
	b = append(b, ' ')
	b = append(b, t.u.RequestURI()...)
	b = append(b, " HTTP/1.1\r\n"...)
	lenName, lenValue := "", ""
	switch {
	case chunked:
		lenName, lenValue = "Transfer-Encoding", "chunked"
	case hasBody(method, n):
		lenName, lenValue = "Content-Length", strconv.Itoa(n)
	}
	placedHost, placedLen := false, false
	for _, f := range h {
		if f.Slot == SlotTransport {
			switch {
			case strings.EqualFold(f.Name, "Host"):
				placedHost = true
			case isLengthHeader(f.Name):
				placedLen = true
			}
		}
	}
	if !placedHost {
		b = appendField(b, "Host", t.host)
	}
	for _, f := range h {
		if f.Slot != SlotTransport {
			b = appendField(b, f.Name, f.Value)
			continue
		}
		b = appendSlot(b, f.Name, t.host, lenName, lenValue)
	}
	if !placedLen && lenName != "" {
		b = appendField(b, lenName, lenValue)
	}
	return append(b, "\r\n"...)
}

// appendSlot 写传输占位的头：Host、Connection（keep-alive：连接本来就复用，官方客户端明写时照写，例 Claude Code）、长度头。
func appendSlot(b []byte, name, host, lenName, lenValue string) []byte {
	switch {
	case strings.EqualFold(name, "Host"):
		return appendField(b, name, host)
	case strings.EqualFold(name, "Connection"):
		return appendField(b, name, "keep-alive")
	case isLengthHeader(name) && lenName != "":
		return appendField(b, sameCase(lenName, name), lenValue)
	}
	return b
}

// hasBody：要不要写长度（GET、HEAD 没有体时不写，和标准库一样）。
func hasBody(method string, n int) bool {
	return n > 0 || (method != http.MethodGet && method != http.MethodHead)
}

func isLengthHeader(name string) bool {
	return strings.EqualFold(name, "Content-Length") || strings.EqualFold(name, "Transfer-Encoding")
}

// sameCase 把长度头的名字写成占位的大小写风格：占位全小写就全小写，否则照标准写法。
func sameCase(std, slot string) string {
	if slot == strings.ToLower(slot) {
		return strings.ToLower(std)
	}
	return std
}

func appendField(dst []byte, name, value string) []byte {
	dst = append(dst, name...)
	dst = append(dst, ": "...)
	dst = append(dst, value...)
	return append(dst, "\r\n"...)
}

// roundTrip 发一个请求，读回复头。put 在回复体读完、连接能复用时调。出错时连接已关；
// 还没读到回复的一个字节就出错时返回 errRetryable（复用的连接可能已被对方关了）。
func (c *h1Conn) roundTrip(ctx context.Context, method string, t target, h Header, body []byte, chunked bool, put func(*h1Conn)) (*http.Response, error) {
	stop := context.AfterFunc(ctx, func() { _ = c.nc.Close() })
	b := writeHead(make([]byte, 0, 2048+len(body)), method, t, h, len(body), chunked)
	if chunked {
		if len(body) > 0 {
			b = append(b, strconv.FormatInt(int64(len(body)), 16)...)
			b = append(b, "\r\n"...)
			b = append(b, body...)
			b = append(b, "\r\n"...)
		}
		b = append(b, "0\r\n\r\n"...)
	} else {
		b = append(b, body...)
	}
	if _, err := c.nc.Write(b); err != nil {
		stop()
		_ = c.nc.Close()
		return nil, retryable(ctx, err)
	}
	var res *http.Response
	for {
		r, err := http.ReadResponse(c.br, &http.Request{Method: method})
		if err != nil {
			stop()
			_ = c.nc.Close()
			if c.br.Buffered() == 0 {
				return nil, retryable(ctx, err)
			}
			return nil, ctxErr(ctx, err)
		}
		if r.StatusCode >= 100 && r.StatusCode <= 199 && r.StatusCode != http.StatusSwitchingProtocols {
			continue
		}
		res = r
		break
	}
	res.Body = &h1Body{c: c, r: res.Body, stop: stop, reuse: !res.Close, put: put}
	return res, nil
}

func retryable(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed) {
		return errRetryable
	}
	var ne *net.OpError
	if errors.As(err, &ne) {
		return errRetryable
	}
	return err
}

// h1Body 是回复体：读到底且能复用时把连接放回池子，没读完就关时关连接。
type h1Body struct {
	c      *h1Conn
	r      io.ReadCloser
	stop   func() bool
	reuse  bool
	put    func(*h1Conn)
	closed bool
}

func (b *h1Body) Read(p []byte) (int, error) {
	if b.closed {
		return 0, errors.New("回复体已经关了")
	}
	n, err := b.r.Read(p)
	if errors.Is(err, io.EOF) {
		b.end(true)
	}
	return n, err
}

func (b *h1Body) end(full bool) {
	if b.closed {
		return
	}
	b.closed = true
	_ = b.r.Close()
	if b.stop() && full && b.reuse {
		b.put(b.c)
		return
	}
	_ = b.c.nc.Close()
}

func (b *h1Body) Close() error {
	b.end(false)
	return nil
}

// idle 放回池子时调：起一个协程看着连接，对方关了或发了不该发的字节，连接就不能复用。
func (c *h1Conn) idle() {
	c.mu.Lock()
	c.idleAt = time.Now()
	ch := make(chan error, 1)
	c.watch = ch
	c.mu.Unlock()
	go func() {
		_, err := c.br.Peek(1)
		if err == nil {
			err = errors.New("空闲连接上收到了字节")
		}
		ch <- err
	}()
}

// take 从池子拿出来用：停掉看守协程；连接还好时返回 true，坏了时关掉返回 false。
func (c *h1Conn) take() bool {
	c.mu.Lock()
	ch := c.watch
	c.watch = nil
	c.mu.Unlock()
	if ch == nil {
		return true
	}
	_ = c.nc.SetReadDeadline(time.Unix(1, 0))
	err := <-ch
	_ = c.nc.SetReadDeadline(time.Time{})
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() && c.br.Buffered() == 0 {
		return true
	}
	_ = c.nc.Close()
	return false
}

// idleSince 是放回池子的时刻。
func (c *h1Conn) idleSince() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.idleAt
}
