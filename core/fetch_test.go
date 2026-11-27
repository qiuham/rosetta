package core

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// Fetcher：带档案时头照给的顺序写（同 TestProfileH1Order，这里只看 Fetcher 自己加的）、回复体按 Content-Encoding 解码；
// 不带档案时交给标准库；头里写传输管的头的值、档案写错，都不发。
func TestFetcher(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		zw := gzip.NewWriter(w)
		_, _ = io.WriteString(zw, r.Header.Get("User-Agent"))
		_ = zw.Close()
	}))
	defer srv.Close()
	f := NewFetcher()
	defer f.CloseIdle()
	h := Header{{Name: "Host", Slot: SlotTransport}, {Name: "User-Agent", Value: "ua/1"}, {Name: "Content-Length", Slot: SlotTransport},
		{Name: "Accept-Encoding", Value: "gzip"}}
	for _, p := range []*TLSProfile{h1Profile, nil} {
		res, err := f.Do(context.Background(), srv.Client(), p, http.MethodPost, srv.URL+"/x", h, []byte("b"))
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if string(b) != "ua/1" || res.Header.Get("Content-Encoding") != "" {
			t.Fatalf("档案 %v：回复 %q，Content-Encoding %q", p != nil, b, res.Header.Get("Content-Encoding"))
		}
	}
	if _, err := f.Do(context.Background(), srv.Client(), h1Profile, http.MethodPost, srv.URL, Header{{Name: "Content-Length", Value: "1"}}, nil); err == nil {
		t.Fatal("写了 Content-Length 的值还发了")
	}
	if _, err := f.Do(context.Background(), srv.Client(), &TLSProfile{CipherSuites: []uint16{0x0005}}, http.MethodPost, srv.URL, nil, nil); err == nil ||
		!strings.Contains(err.Error(), "TLS 档案") {
		t.Fatalf("档案写错：%v", err)
	}
}

// 代理拒绝 CONNECT：错误是 net.OpError{Op: "proxyconnect"}（同标准库），调用方据此知道请求没发到上游。
func TestProxyRefused(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = c.Close() }()
		buf := make([]byte, 4096)
		var got bytes.Buffer
		for !bytes.Contains(got.Bytes(), []byte("\r\n\r\n")) {
			n, err := c.Read(buf)
			if err != nil {
				return
			}
			got.Write(buf[:n])
		}
		_, _ = io.WriteString(c, "HTTP/1.1 403 Forbidden\r\n\r\n")
	}()
	cl := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(&url.URL{Scheme: "http", Host: ln.Addr().String()})}}
	_, err = NewFetcher().Do(context.Background(), cl, testProfile, http.MethodPost, "https://example.test/x", nil, nil)
	var op *net.OpError
	if !errors.As(err, &op) || op.Op != "proxyconnect" || !errors.Is(err, ErrNotSent) {
		t.Fatalf("错误（要是 proxyconnect，并且包着 ErrNotSent）：%v", err)
	}
}

// 没发出去和发出去了要分清：拨号失败（两种发法）包着 ErrNotSent；请求写出去以后对方断开，不包。
func TestNotSent(t *testing.T) {
	refused := &http.Client{Transport: &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
	}}}
	for _, p := range []*TLSProfile{testProfile, nil} {
		_, err := NewFetcher().Do(context.Background(), refused, p, http.MethodPost, "https://example.test/x", nil, nil)
		if !errors.Is(err, ErrNotSent) || !strings.Contains(err.Error(), "connection refused") {
			t.Errorf("档案 %v：拨号失败要包着 ErrNotSent、文字不变：%v", p != nil, err)
		}
	}
	// 读完请求头就断开：请求已经写出去了，结果未知。
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			buf := make([]byte, 4096)
			var got bytes.Buffer
			for !bytes.Contains(got.Bytes(), []byte("\r\n\r\n")) {
				n, err := c.Read(buf)
				if err != nil {
					break
				}
				got.Write(buf[:n])
			}
			_ = c.Close()
		}
	}()
	for _, p := range []*TLSProfile{h1Profile, nil} {
		u := "http://" + ln.Addr().String() + "/x"
		_, err := NewFetcher().Do(context.Background(), http.DefaultClient, p, http.MethodPost, u, nil, nil)
		if err == nil || errors.Is(err, ErrNotSent) {
			t.Errorf("档案 %v：写出去以后断开不该算没发出去：%v", p != nil, err)
		}
	}
}
