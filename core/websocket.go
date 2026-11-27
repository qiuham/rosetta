package core

import (
	"bufio"
	"bytes"
	"compress/flate"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"unicode/utf8"
)

// WebSocket（RFC 6455）和 permessage-deflate（RFC 7692），只用标准库。核心把它当一种通用传输：一条消息是一个事件，
// 上游和入口两边都能用（上游：OutRequest.Transport = TransportWebSocket，见 websocket_dial.go；入口：AcceptWebSocket）。
// 核心不懂消息的内容。
//
// 做了的：文本、二进制消息；分片收；ping 自动回 pong；关闭握手；客户端发的帧加掩码；permessage-deflate（两边各自保留
// 上下文或不保留，照协商结果）；消息大小上限。没做的：发分片（每条消息一帧发出）、子协议协商（Sec-WebSocket-Protocol
// 照普通头写，核心不看）。

// WSKind 是一条消息的种类。
type WSKind uint8

// 消息的种类（RFC 6455 的操作码）。
const (
	WSText   WSKind = 1
	WSBinary WSKind = 2
)

const (
	opCont  = 0
	opClose = 8
	opPing  = 9
	opPong  = 10
)

// WSMaxMessage 是收一条消息的默认上限（解压后）：64 MB。
const WSMaxMessage = 64 << 20

// WSCloseError 是对方发来的关闭帧。Code 是关闭码（例：1000 正常关闭），没有时为 1005。
type WSCloseError struct {
	Code   int
	Reason string
}

func (e *WSCloseError) Error() string {
	return fmt.Sprintf("WebSocket 对方关闭：%d %s", e.Code, e.Reason)
}

// errWSProtocol 是对方的帧不合协议；errWSTooBig 是对方的消息超过上限。
var (
	errWSProtocol = errors.New("WebSocket 帧不合协议")
	errWSTooBig   = errors.New("WebSocket 消息超过上限")
)

// WSConn 是一条握手完的 WebSocket 连接。读只能在一个协程里；写可以并发（有锁）。
type WSConn struct {
	c      net.Conn
	br     *bufio.Reader
	client bool // 客户端：发的帧加掩码，收的帧不许有掩码
	max    int

	deflate bool          // 协商了 permessage-deflate
	outKeep bool          // 发：保留上下文（对方没要求 no_context_takeover）
	inKeep  bool          // 收：对方保留上下文
	fw      *flate.Writer // 发的压缩器
	fbuf    bytes.Buffer  // fw 写到这里
	fr      io.ReadCloser // 收的解压器（复用）
	dict    []byte        // 收：最近 32 KB 解压后的内容（对方保留上下文时当字典）
	tail    [4]byte       // 00 00 ff ff
	inBuf   bytes.Buffer  // 收：解压用的输入
	wmu     sync.Mutex    // 写锁
	closing bool          // 发过关闭帧
	closed  bool          // 关了：压缩器已还回池里
	hdr     [14]byte      // 写帧头的缓冲
}

func newWSConn(c net.Conn, br *bufio.Reader, client bool, ext wsExt) *WSConn {
	if br == nil {
		br = bufio.NewReaderSize(c, 32<<10)
	}
	w := &WSConn{c: c, br: br, client: client, max: WSMaxMessage, deflate: ext.on, tail: [4]byte{0, 0, 0xff, 0xff}}
	if ext.on {
		// 自己是客户端：发的一方是 client_*，收的一方是 server_*；服务端反过来。
		w.outKeep, w.inKeep = !ext.clientNoTakeover, !ext.serverNoTakeover
		if !client {
			w.outKeep, w.inKeep = !ext.serverNoTakeover, !ext.clientNoTakeover
		}
	}
	return w
}

// SetMaxMessage 改收一条消息的上限（字节，解压后）。
func (w *WSConn) SetMaxMessage(n int) { w.max = n }

// NetConn 是底下的连接（设超时、看地址用）。
func (w *WSConn) NetConn() net.Conn { return w.c }

// Close 直接关底下的连接，不发关闭帧。
func (w *WSConn) Close() error {
	err := w.c.Close()
	w.release()
	return err
}

// flateWriters 是压缩器的池：每个请求一条新连接，压缩器（约 1 MB 的状态）不每次新建。
var flateWriters = sync.Pool{New: func() any {
	fw, _ := flate.NewWriter(io.Discard, wsLevel)
	return fw
}}

// wsLevel 是压缩级别：最快档。60 个真实请求体（中位数 93 KB）实测：最快档每条 0.57 毫秒、压到 43%；
// 默认档 1.58 毫秒、37%（core/websocket_perf_test.go）。官方压出的字节和我们本来就不同，第四关比解压后的内容。
const wsLevel = flate.BestSpeed

// release 把压缩器还回池里；之后不能再发压缩的消息。
func (w *WSConn) release() {
	w.wmu.Lock()
	defer w.wmu.Unlock()
	w.closed = true
	if w.fw != nil {
		flateWriters.Put(w.fw)
		w.fw = nil
	}
}

// CloseWith 发关闭帧（code 例：1000），再关底下的连接。不等对方回关闭帧。
func (w *WSConn) CloseWith(code int, reason string) error {
	err := w.writeClose(code, reason)
	if cerr := w.Close(); err == nil {
		err = cerr
	}
	return err
}

func (w *WSConn) writeClose(code int, reason string) error {
	w.wmu.Lock()
	if w.closing {
		w.wmu.Unlock()
		return nil
	}
	w.closing = true
	w.wmu.Unlock()
	p := make([]byte, 2, 2+len(reason))
	binary.BigEndian.PutUint16(p, uint16(code))
	p = append(p, reason...)
	return w.writeFrame(opClose, p, false)
}

// WriteMessage 发一条消息（一帧）。协商了 permessage-deflate 时压缩后发。
func (w *WSConn) WriteMessage(kind WSKind, p []byte) error {
	if kind != WSText && kind != WSBinary {
		return fmt.Errorf("WebSocket 消息种类不对：%d", kind)
	}
	if !w.deflate {
		return w.writeFrame(byte(kind), p, false)
	}
	w.wmu.Lock()
	z, err := w.compress(p)
	w.wmu.Unlock()
	if err != nil {
		return err
	}
	return w.writeFrame(byte(kind), z, true)
}

// compress 按 RFC 7692 压一条消息：同步冲刷，去掉结尾的 00 00 ff ff。调用方拿着写锁。
func (w *WSConn) compress(p []byte) ([]byte, error) {
	w.fbuf.Reset()
	switch {
	case w.closed:
		return nil, net.ErrClosed
	case w.fw == nil:
		w.fw = flateWriters.Get().(*flate.Writer)
		w.fw.Reset(&w.fbuf)
	case !w.outKeep:
		w.fw.Reset(&w.fbuf)
	}
	if _, err := w.fw.Write(p); err != nil {
		return nil, err
	}
	if err := w.fw.Flush(); err != nil {
		return nil, err
	}
	b := w.fbuf.Bytes()
	if len(b) >= 4 && bytes.Equal(b[len(b)-4:], w.tail[:]) {
		b = b[:len(b)-4]
	}
	if len(b) == 0 {
		b = []byte{0} // 空消息：一个空的固定哈夫曼块（RFC 7692 7.2.3.6）
	}
	return append([]byte(nil), b...), nil
}

// writeFrame 写一帧（FIN=1）。rsv1 表示压缩过。客户端加掩码（复制一份，不改 p）。
func (w *WSConn) writeFrame(op byte, p []byte, rsv1 bool) error {
	w.wmu.Lock()
	defer w.wmu.Unlock()
	h := w.hdr[:0]
	b0 := 0x80 | op
	if rsv1 {
		b0 |= 0x40
	}
	h = append(h, b0)
	mask := byte(0)
	if w.client {
		mask = 0x80
	}
	switch n := len(p); {
	case n < 126:
		h = append(h, mask|byte(n))
	case n <= 0xffff:
		h = append(h, mask|126, byte(n>>8), byte(n))
	default:
		h = append(h, mask|127)
		h = binary.BigEndian.AppendUint64(h, uint64(n))
	}
	if !w.client {
		if _, err := w.c.Write(h); err != nil {
			return err
		}
		_, err := w.c.Write(p)
		return err
	}
	var key [4]byte
	_, _ = rand.Read(key[:])
	out := make([]byte, 0, len(h)+4+len(p))
	out = append(out, h...)
	out = append(out, key[:]...)
	start := len(out)
	out = append(out, p...)
	maskBytes(out[start:], key)
	_, err := w.c.Write(out)
	return err
}

func maskBytes(b []byte, key [4]byte) {
	for i := range b {
		b[i] ^= key[i&3]
	}
}

// ReadMessage 读下一条消息：文本或二进制。ping 自动回 pong，pong 跳过。对方发关闭帧时回一个关闭帧，
// 返回 *WSCloseError。消息超过上限、帧不合协议时发关闭帧（1009、1002）后返回错误。
func (w *WSConn) ReadMessage() (WSKind, []byte, error) {
	k, p, err := w.readMessage()
	if err != nil && w.fr != nil { // 读不了了：解压器还回池里（只有读的协程碰它）
		flateReaders.Put(w.fr)
		w.fr = nil
	}
	return k, p, err
}

// flateReaders 是解压器的池（同 flateWriters）。
var flateReaders = sync.Pool{New: func() any { return flate.NewReader(bytes.NewReader(nil)) }}

func (w *WSConn) readMessage() (WSKind, []byte, error) {
	var (
		kind       WSKind
		msg        []byte
		compressed bool
	)
	for {
		fin, rsv1, op, p, err := w.readFrame()
		if err != nil {
			return 0, nil, err
		}
		if op >= opClose {
			if err := w.control(op, p); err != nil {
				return 0, nil, err
			}
			continue
		}
		if w.badData(op, rsv1, kind) {
			return 0, nil, w.fail(1002)
		}
		if op != opCont {
			kind, compressed = WSKind(op), rsv1
		}
		if len(msg)+len(p) > w.max {
			return 0, nil, w.fail(1009)
		}
		msg = append(msg, p...)
		if fin {
			msg, err = w.whole(kind, msg, compressed)
			return kind, msg, err
		}
	}
}

// badData 报告这个数据帧不合协议：续片前没有开头、上一条没完又来开头、不认识的操作码、不该压缩的帧压缩了。
func (w *WSConn) badData(op byte, rsv1 bool, kind WSKind) bool {
	return (op == opCont) != (kind != 0) || op > byte(WSBinary) || (rsv1 && (op == opCont || !w.deflate))
}

// whole 收齐一条消息以后：解压、查文本是不是 UTF-8。
func (w *WSConn) whole(kind WSKind, msg []byte, compressed bool) ([]byte, error) {
	if compressed {
		var err error
		if msg, err = w.inflate(msg); err != nil {
			return nil, err
		}
	}
	if kind == WSText && !utf8.Valid(msg) {
		return nil, w.fail(1007)
	}
	return msg, nil
}

// control 处理控制帧：ping 回 pong；pong 跳过；关闭帧回一个关闭帧，返回 *WSCloseError。
func (w *WSConn) control(op byte, p []byte) error {
	switch op {
	case opPing:
		return w.writeFrame(opPong, p, false)
	case opPong:
		return nil
	case opClose:
		ce := &WSCloseError{Code: 1005}
		if len(p) >= 2 {
			ce.Code, ce.Reason = int(binary.BigEndian.Uint16(p)), string(p[2:])
		}
		code := ce.Code
		if code == 1005 {
			code = 1000
		}
		_ = w.writeClose(code, "")
		return ce
	}
	return w.fail(1002)
}

// fail 发关闭帧（code）后返回协议错误。
func (w *WSConn) fail(code int) error {
	_ = w.writeClose(code, "")
	if code == 1009 {
		return fmt.Errorf("%w %d 字节", errWSTooBig, w.max)
	}
	return fmt.Errorf("%w（关闭码 %d）", errWSProtocol, code)
}

// inflate 解压一条消息（补上 00 00 ff ff）。对方保留上下文时用最近 32 KB 的内容当字典。
func (w *WSConn) inflate(p []byte) ([]byte, error) {
	w.inBuf.Reset()
	w.inBuf.Write(p)
	w.inBuf.Write(w.tail[:])
	var dict []byte
	if w.inKeep {
		dict = w.dict
	}
	if w.fr == nil {
		w.fr = flateReaders.Get().(io.ReadCloser)
	}
	if err := w.fr.(flate.Resetter).Reset(&w.inBuf, dict); err != nil {
		return nil, err
	}
	out, err := io.ReadAll(io.LimitReader(w.fr, int64(w.max)+1))
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, fmt.Errorf("WebSocket 解压：%w", err)
	}
	if len(out) > w.max {
		return nil, w.fail(1009)
	}
	if w.inKeep {
		w.dict = append(w.dict, out...)
		if n := len(w.dict); n > 32<<10 {
			w.dict = append(w.dict[:0], w.dict[n-32<<10:]...)
		}
	}
	return out, nil
}

// readFrame 读一帧。客户端收到带掩码的帧、服务端收到不带掩码的帧都算协议错误。
func (w *WSConn) readFrame() (fin, rsv1 bool, op byte, p []byte, err error) {
	var h [2]byte
	if _, err = io.ReadFull(w.br, h[:]); err != nil {
		return
	}
	fin, rsv1, op = h[0]&0x80 != 0, h[0]&0x40 != 0, h[0]&0x0f
	masked := h[1]&0x80 != 0
	if h[0]&0x30 != 0 || masked == w.client {
		err = w.fail(1002)
		return
	}
	n, err := w.readLen(h[1] & 0x7f)
	if err != nil {
		return
	}
	if op >= opClose && (n > 125 || !fin) {
		err = w.fail(1002)
		return
	}
	if n > uint64(w.max) {
		err = w.fail(1009)
		return
	}
	var key [4]byte
	if masked {
		if _, err = io.ReadFull(w.br, key[:]); err != nil {
			return
		}
	}
	p = make([]byte, n)
	if _, err = io.ReadFull(w.br, p); err != nil {
		return
	}
	if masked {
		maskBytes(p, key)
	}
	return
}

// readLen 读帧的长度：7 位，126 后跟 2 字节，127 后跟 8 字节。
func (w *WSConn) readLen(b byte) (uint64, error) {
	switch b {
	case 126:
		var x [2]byte
		_, err := io.ReadFull(w.br, x[:])
		return uint64(binary.BigEndian.Uint16(x[:])), err
	case 127:
		var x [8]byte
		_, err := io.ReadFull(w.br, x[:])
		return binary.BigEndian.Uint64(x[:]), err
	}
	return uint64(b), nil
}

// wsExt 是协商好的 permessage-deflate 参数。
type wsExt struct {
	on                                 bool
	serverNoTakeover, clientNoTakeover bool
}

// parseDeflate 解析 Sec-WebSocket-Extensions 里的 permessage-deflate（只认第一个）。
// 认不出的扩展、认不出的参数报错。窗口大小参数照收：压缩器总是用 32 KB 窗口，解压器认任何窗口。
// server_max_window_bits 小于 15 时解压没问题；client_max_window_bits 要求小于 15 时本实现压不出更小的窗口，报错。
func parseDeflate(v string) (wsExt, error) {
	var e wsExt
	if strings.TrimSpace(v) == "" {
		return e, nil
	}
	for i, ext := range strings.Split(v, ",") {
		parts := strings.Split(ext, ";")
		name := strings.TrimSpace(parts[0])
		if name != "permessage-deflate" || i > 0 {
			return e, fmt.Errorf("WebSocket 扩展 %q 不认识", name)
		}
		e.on = true
		for _, p := range parts[1:] {
			k, val, _ := strings.Cut(strings.TrimSpace(p), "=")
			val = strings.Trim(strings.TrimSpace(val), `"`)
			switch strings.TrimSpace(k) {
			case "server_no_context_takeover":
				e.serverNoTakeover = true
			case "client_no_context_takeover":
				e.clientNoTakeover = true
			case "server_max_window_bits":
			case "client_max_window_bits":
				if val != "" && val != "15" {
					return e, fmt.Errorf("WebSocket 扩展参数 client_max_window_bits=%s 压不出来", val)
				}
			default:
				return e, fmt.Errorf("WebSocket 扩展参数 %q 不认识", k)
			}
		}
	}
	return e, nil
}
