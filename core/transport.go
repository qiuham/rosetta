package core

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/andybalholm/brotli"

	"rosetta/sdk/netguard"
)

// decodeBody 按回复的 Content-Encoding 解码回复体（Config.Decoders；gzip 核心自带）。没有对应的解码器时照原样。
func decodeBody(res *http.Response, dec map[string]func(io.Reader) (io.Reader, error)) error {
	enc := strings.ToLower(strings.TrimSpace(res.Header.Get("Content-Encoding")))
	if enc == "" || enc == "identity" || res.Uncompressed {
		return nil
	}
	f := dec[enc]
	if f == nil {
		return nil
	}
	r, err := f(res.Body)
	if err != nil {
		return fmt.Errorf("回复体解码 %s：%w", enc, err)
	}
	res.Body = decoded{Reader: r, c: res.Body}
	res.Header.Del("Content-Encoding")
	res.Header.Del("Content-Length")
	return nil
}

type decoded struct {
	io.Reader
	c io.Closer
}

// Close 关解码器（实现了 io.Closer 的话）和原来的回复体。
func (d decoded) Close() error {
	if c, ok := d.Reader.(io.Closer); ok {
		_ = c.Close()
	}
	return d.c.Close()
}

func gunzip(r io.Reader) (io.Reader, error) { return gzip.NewReader(r) }

// inflate 解 Content-Encoding: deflate（RFC 9110 8.4.1.2：zlib 格式）。
func inflate(r io.Reader) (io.Reader, error) { return zlib.NewReader(r) }

// unbrotli 解 Content-Encoding: br（官方 Claude Code 的 Accept-Encoding 有 br，Anthropic 的非流式回复会用它；11-24 用户批）。
func unbrotli(r io.Reader) (io.Reader, error) { return brotli.NewReader(r), nil }

// errSlot 是凭据和凭据槽对不上：发不出去。
var errSlot = errors.New("凭据和请求头里的凭据槽对不上")

// fillHeader 按顺序写请求头，凭据槽按名字（不分大小写）从凭据里取；返回填好凭据的整份头（照 h 的顺序，
// 传输占位原样留着，带档案时交给核心自己的 HTTP 客户端，WebSocket 时交给握手；不带档案时 stdRequest 换成标准库的头）。
// slot 说哪些名字能当传输占位（HTTP：IsTransportHeader；WebSocket：握手的传输头）；传输写的头转换器不能写值。
// 必填槽凭据里没有、或凭据里有而请求头没留槽，都返回错误，不发请求（5.2 第 9 条）。
func fillHeader(h Header, cred Header, slot func(string) bool) (Header, error) {
	used := make([]bool, len(cred))
	wire := make(Header, 0, len(h))
	for _, f := range h {
		if f.Slot == SlotTransport {
			if !slot(f.Name) {
				return nil, fmt.Errorf("请求头 %s 不是传输管的头，不能当传输占位", f.Name)
			}
			wire = append(wire, f)
			continue
		}
		if IsTransportHeader(f.Name) || slot(f.Name) {
			return nil, fmt.Errorf("请求头 %s 由传输写，转换器不能写", f.Name)
		}
		if f.Slot == NoSlot {
			wire = append(wire, f)
			continue
		}
		found := false
		for i, c := range cred {
			if strings.EqualFold(c.Name, f.Name) {
				wire = append(wire, Field{Name: f.Name, Value: c.Value})
				used[i], found = true, true
			}
		}
		if !found && f.Slot == SlotRequired {
			return nil, fmt.Errorf("%w：凭据里没有必填的 %s", errSlot, f.Name)
		}
	}
	for i, c := range cred {
		if !used[i] {
			return nil, fmt.Errorf("%w：凭据里的 %s 在请求头里没有槽", errSlot, c.Name)
		}
	}
	return wire, nil
}

// newRequest 把转换器的请求变成标准库的请求。
func newRequest(ctx context.Context, n *Node, out *OutRequest, cred Header) (*http.Request, error) {
	h, err := fillHeader(out.Header, cred, IsTransportHeader)
	if err != nil {
		return nil, err
	}
	method := out.Method
	if method == "" {
		method = http.MethodPost
	}
	return stdRequest(ctx, method, urlOf(out, n), h, out.Body, out.Chunked)
}

// url 是 HTTP 请求的地址：Base（没写时用节点地址）接上 Path。
func urlOf(out *OutRequest, n *Node) string {
	if out.Base != "" {
		return out.Base + out.Path
	}
	return n.Endpoint.BaseURL + out.Path
}

// stdRequest 拿填好凭据的整份头 h 建标准库的请求：传输占位不写（Host、长度由标准库写）。chunked 时长度未知，传输用分块。
func stdRequest(ctx context.Context, method, url string, h Header, payload []byte, chunked bool) (*http.Request, error) {
	var body io.Reader = bytes.NewReader(payload)
	if chunked {
		body = io.MultiReader(bytes.NewReader(payload))
	}
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return nil, err
	}
	req.Header = make(http.Header, len(h))
	for _, f := range h {
		if f.Slot != SlotTransport {
			req.Header[f.Name] = append(req.Header[f.Name], f.Value)
		}
	}
	return req, nil
}

// defaultClient 是没给 Config.Client 时用的客户端：照标准库的默认值，每个主机多留空闲连接。
func defaultClient(e Endpoint) *http.Client {
	http1 := e.HTTP1Only
	tr := netguard.NewTransport()
	if e.Proxy != "" {
		u, err := url.Parse(e.Proxy)
		tr.Proxy = http.ProxyURL(u)
		if err != nil { // 写错的代理不能悄悄不走代理：每个请求都报这个错
			tr.Proxy = func(*http.Request) (*url.URL, error) {
				return nil, fmt.Errorf("代理 %q 写法不对：%w", e.Proxy, err)
			}
		}
	}
	tr.MaxIdleConns, tr.MaxIdleConnsPerHost = 2560, 120
	if http1 {
		var p http.Protocols
		p.SetHTTP1(true)
		tr.Protocols = &p
		if tr.TLSClientConfig != nil {
			tr.TLSClientConfig = tr.TLSClientConfig.Clone()
			tr.TLSClientConfig.NextProtos = nil
		}
	}
	return &http.Client{Transport: tr}
}
