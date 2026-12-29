package core

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"

	"rosetta/sdk/convert"
)

// 业务包自己发的 HTTP 请求（不经转换器、不经节点，例：刷新令牌）也照官方客户端的样子发：按 TLS 档案建连接，
// 请求头照给的顺序和大小写写。和转换器的请求用同一套传输（conns.go、h1.go、dial.go）。核心不知道这些请求是干什么的。

// Fetcher 是业务包自己发 HTTP 请求用的连接池（名字暂定）。并发安全。
type Fetcher struct{ conns *conns }

// NewFetcher 建一个 Fetcher。
func NewFetcher() *Fetcher { return &Fetcher{conns: newConns()} }

// Do 发一个 HTTP 请求。client 给代理、拨号、根证书（同节点的 http.Client；本机就是 HTTPS_PROXY）。
// p 是 TLS 档案：照它写 ClientHello，请求头 h 照顺序和大小写写到线上（谈成 HTTP/1.1 时），不补头；
// Host、Content-Length 写在 SlotTransport 占的位置，没占位时 Host 排最前、长度排最后。
// p 为 nil 时交给 client（Go 标准库，头的顺序由它定）。h 里不能写传输管的头的值（同转换器，5.7）。
// 回复体按 Content-Encoding 解码（gzip、deflate、br）。在写出请求以前失败时，错误包着 ErrNotSent。
func (f *Fetcher) Do(ctx context.Context, client *http.Client, p *TLSProfile, method, url string, h Header, body []byte) (*http.Response, error) {
	wire, err := fillHeader(h, nil, IsTransportHeader)
	if err != nil {
		return nil, err
	}
	var res *http.Response
	if p == nil {
		req, rerr := stdRequest(ctx, method, url, wire, body, false)
		if rerr != nil {
			return nil, rerr
		}
		res, err = SendHTTP(client, req)
	} else {
		if cerr := p.Check(); cerr != nil {
			return nil, fmt.Errorf("TLS 档案写得不对：%w", cerr)
		}
		res, err = f.conns.do(ctx, client, p, profileKey(p), method, url, wire, body, false)
		var de dialError
		if errors.As(err, &de) {
			err = convert.NotSent(de) // 连接还没拿到（拨号、TLS 握手、代理）：请求肯定没写出去
		}
	}
	if err != nil {
		return nil, err
	}
	if err := decodeBody(res, builtinDecoders); err != nil {
		_ = res.Body.Close()
		return nil, err
	}
	return res, nil
}

// CloseIdle 关掉空闲连接（关停和测试用）。
func (f *Fetcher) CloseIdle() { f.conns.closeIdle() }

// builtinDecoders 是核心自带的回复体解码器：gzip、deflate（标准库）、br（andybalholm/brotli）。
var builtinDecoders = map[string]func(io.Reader) (io.Reader, error){"gzip": gunzip, "deflate": inflate, "br": unbrotli}
