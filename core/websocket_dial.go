package core

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
)

// WebSocket 的握手：客户端（发上游）和服务端（入口）。
//
// 客户端自己写握手的字节，所以请求头照 Header 的顺序和大小写写到线上，经代理时也一样：隧道打通以后自己做 TLS、
// 自己写头块（dial.go）。TLS 照转换器给的档案写（profile.go）；没给档案时用 crypto/tls、不带 ALPN（WebSocket 只走 HTTP/1.1）。

// wsTransportHeaders 是 WebSocket 握手里传输写的头：值由核心填，转换器用 SlotTransport 占位定它们排第几。
// Sec-WebSocket-Extensions 不在里面：要不要压缩、怎么报是转换器的值，核心照它解析（只认 permessage-deflate）。
var wsTransportHeaders = []string{"Host", "Connection", "Upgrade", "Sec-WebSocket-Version", "Sec-WebSocket-Key"}

func isWSTransportHeader(name string) bool {
	for _, k := range wsTransportHeaders {
		if strings.EqualFold(k, name) {
			return true
		}
	}
	return false
}

// wsResponse 是握手的回复。不是 101 时 Body 是回复体（最多 1 MB）。
type wsResponse struct {
	Status int
	Header Header
	Body   []byte
}

// dialWS 连 rawURL（http、https、ws、wss），按 h 的顺序写握手的头（SlotTransport 的项由这里填值；h 里没占位的传输头
// 按标准顺序排在最前）。p 不为 nil 时 TLS 照档案写 ClientHello（ALPN 用档案的 websocket_alpn_protocols）；为 nil 时用 crypto/tls、不带 ALPN。
// 回 101 时返回连接；别的状态码返回回复（连接已关）。
func (d dialer) dialWS(ctx context.Context, rawURL string, h Header, p *TLSProfile) (*WSConn, *wsResponse, error) {
	t, err := parseTarget(rawURL)
	if err != nil {
		return nil, nil, err
	}
	ext := h.Get("Sec-WebSocket-Extensions")
	if _, err := parseDeflate(ext); err != nil {
		return nil, nil, fmt.Errorf("转换器写的 Sec-WebSocket-Extensions：%w", err)
	}
	conn, err := d.connect(ctx, t)
	if err != nil {
		return nil, nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if t.secure {
		if conn, _, err = d.handshake(ctx, conn, t.u.Hostname(), p, true); err != nil {
			return nil, nil, ctxErr(ctx, err)
		}
	}
	c, res, err := upgrade(conn, t, h, ext)
	if err != nil || c == nil {
		_ = conn.Close()
	}
	return c, res, ctxErr(ctx, err)
}

// upgrade 写握手、读回复。不是 101 时返回回复（体最多 1 MB），连接由调用方关。
func upgrade(conn net.Conn, t target, h Header, ext string) (*WSConn, *wsResponse, error) {
	key := wsKey()
	head := writeWSHead(t.u.RequestURI(), h, map[string]string{"host": t.host, "connection": "Upgrade", "upgrade": "websocket",
		"sec-websocket-version": "13", "sec-websocket-key": key})
	if _, err := conn.Write(head); err != nil {
		return nil, nil, err
	}
	br := bufio.NewReaderSize(conn, 32<<10)
	res, err := http.ReadResponse(br, &http.Request{Method: http.MethodGet, URL: t.u})
	if err != nil {
		return nil, nil, err
	}
	rh := HeaderOf(res.Header)
	if res.StatusCode != http.StatusSwitchingProtocols {
		body, _ := io.ReadAll(io.LimitReader(res.Body, maxErrorBody))
		_ = res.Body.Close()
		return nil, &wsResponse{Status: res.StatusCode, Header: rh, Body: body}, nil
	}
	if !strings.EqualFold(res.Header.Get("Upgrade"), "websocket") || !headerHasToken(res.Header, "Connection", "upgrade") ||
		res.Header.Get("Sec-WebSocket-Accept") != wsAccept(key) {
		return nil, nil, errors.New("WebSocket 握手的回复不对（Upgrade、Connection 或 Sec-WebSocket-Accept）")
	}
	e, err := parseDeflate(res.Header.Get("Sec-WebSocket-Extensions"))
	if err == nil && e.on && !strings.Contains(ext, "permessage-deflate") {
		err = errors.New("对方回了没要的 permessage-deflate")
	}
	if err != nil {
		return nil, nil, err
	}
	return newWSConn(conn, br, true, e), &wsResponse{Status: res.StatusCode, Header: rh}, nil
}

// writeWSHead 写握手的请求行和头块。vals 是传输头的值（名字小写）。h 里 SlotTransport 的项照它的名字（大小写）写 vals 的值；
// h 里没占位的传输头排在最前（标准顺序）。
func writeWSHead(path string, h Header, vals map[string]string) []byte {
	b := make([]byte, 0, 2048)
	b = append(b, "GET "+path+" HTTP/1.1\r\n"...)
	placed := map[string]bool{}
	for _, f := range h {
		if f.Slot == SlotTransport {
			placed[strings.ToLower(f.Name)] = true
		}
	}
	for _, k := range wsTransportHeaders {
		if lk := strings.ToLower(k); !placed[lk] {
			b = appendField(b, k, vals[lk])
		}
	}
	for _, f := range h {
		if f.Slot == SlotTransport {
			b = appendField(b, f.Name, vals[strings.ToLower(f.Name)])
			continue
		}
		b = appendField(b, f.Name, f.Value)
	}
	return append(b, "\r\n"...)
}

func wsKey() string {
	var k [16]byte
	_, _ = rand.Read(k[:])
	return base64.StdEncoding.EncodeToString(k[:])
}

// wsAccept 是 Sec-WebSocket-Accept 的值（RFC 6455 4.2.2）。
func wsAccept(key string) string {
	h := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	return base64.StdEncoding.EncodeToString(h[:])
}

func headerHasToken(h http.Header, name, token string) bool {
	for _, v := range h.Values(name) {
		for _, t := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(t), token) {
				return true
			}
		}
	}
	return false
}

// AcceptWebSocket 把一个入口请求升级成 WebSocket（服务端）。客户端要了 permessage-deflate 且 deflate 为真时接受压缩
// （回 "permessage-deflate"，两边保留上下文）。extra 是 101 回复里多写的头（照顺序）。
// 升级失败时已经回了 400，返回错误。
//
// 注意：升级后的连接不归 http.Server 管，交班（app 的排空）不会等它；入口要长连接时，排空要另外等（这次没有入口用它）。
func AcceptWebSocket(w http.ResponseWriter, r *http.Request, deflate bool, extra Header) (*WSConn, error) {
	key := r.Header.Get("Sec-WebSocket-Key")
	if r.Method != http.MethodGet || !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") ||
		!headerHasToken(r.Header, "Connection", "upgrade") || r.Header.Get("Sec-WebSocket-Version") != "13" || key == "" {
		http.Error(w, "不是 WebSocket 握手", http.StatusBadRequest)
		return nil, errors.New("不是 WebSocket 握手")
	}
	var e wsExt
	if deflate {
		for _, v := range r.Header.Values("Sec-WebSocket-Extensions") {
			for _, ext := range strings.Split(v, ",") {
				if strings.TrimSpace(strings.Split(ext, ";")[0]) == "permessage-deflate" {
					e.on = true
				}
			}
		}
	}
	conn, brw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return nil, err
	}
	b := []byte("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: " + wsAccept(key) + "\r\n")
	if e.on {
		b = append(b, "Sec-WebSocket-Extensions: permessage-deflate\r\n"...)
	}
	for _, f := range extra {
		b = appendField(b, f.Name, f.Value)
	}
	b = append(b, "\r\n"...)
	if _, err := conn.Write(b); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return newWSConn(conn, brw.Reader, false, e), nil
}
