package convert

import (
	"errors"
	"net"
	"net/http"
	"net/http/httptrace"
	"sync/atomic"
)

// ErrNotSent：请求肯定没写到对方（拨号、查 DNS、TLS 握手、代理拒绝 CONNECT 这些在写请求以前就失败了）。
// Fetcher.Do、SendHTTP 返回的这类错误包着它，错误文字不变。调用方据此知道“对方没收到，可以放心重发”。
var ErrNotSent = errors.New("请求没发出去")

// notSentError 包着原来的错误：文字照旧，errors.Is(err, ErrNotSent) 为真。
type notSentError struct{ err error }

func (e notSentError) Error() string   { return e.err.Error() }
func (e notSentError) Unwrap() []error { return []error{ErrNotSent, e.err} }

// NotSent 把 err 包成“请求肯定没发出去”：文字不变，errors.Is(err, ErrNotSent) 为真（核心的 Fetcher 用）。
func NotSent(err error) error { return notSentError{err} }

// SendHTTP 用标准库发一个请求（client.Do）；在写出请求以前失败时，错误包着 ErrNotSent。
func SendHTTP(client *http.Client, req *http.Request) (*http.Response, error) {
	var tr sendTrace
	res, err := client.Do(tr.attach(req))
	if err != nil && tr.notSent(err) {
		err = notSentError{err}
	}
	return res, err
}

// sendTrace 用 httptrace 看请求有没有发出去。照 CPA internal/auth/codex/refresh_journal.go 第 339 到 386 行
// （#7450）：拿到连接（TLS 握手、连代理都做完了）或写了请求头，就算可能发出去了；在那以前失败，而且确实开始过取连接
// （或者错误本身是 DNS、拨号、连代理失败），才算肯定没发出去。
// 例子：TLS 握手失败、代理拒绝 CONNECT、连接被拒、DNS 查不到 → 没发出去；写完请求以后超时 → 结果未知。
// 自己写的 Transport 不回调 httptrace 时，只按错误类型认，认不出就当结果未知（宁严勿松）。
type sendTrace struct {
	started atomic.Bool // 开始取连接、查 DNS、拨号或 TLS 握手
	ready   atomic.Bool // 拿到连接，或写了请求头、请求
}

func (s *sendTrace) attach(req *http.Request) *http.Request {
	start := func() { s.started.Store(true) }
	ready := func() { s.ready.Store(true) }
	return req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
		GetConn:           func(string) { start() },
		DNSStart:          func(httptrace.DNSStartInfo) { start() },
		ConnectStart:      func(string, string) { start() },
		TLSHandshakeStart: start,
		GotConn:           func(httptrace.GotConnInfo) { ready() },
		WroteHeaderField:  func(string, []string) { ready() },
		WroteHeaders:      ready,
		WroteRequest:      func(httptrace.WroteRequestInfo) { ready() },
	}))
}

// notSent 认出“请求肯定没发出去”，见 sendTrace。
func (s *sendTrace) notSent(err error) bool {
	if s.ready.Load() {
		return false
	}
	if s.started.Load() {
		return true
	}
	var dns *net.DNSError
	if errors.As(err, &dns) {
		return true
	}
	var op *net.OpError
	return errors.As(err, &op) && (op.Op == "dial" || op.Op == "proxyconnect")
}
