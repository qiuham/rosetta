// Package devhost（名字暂定）是转换器的调试宿主：不要框架主体，把一个上游转换器接到本机的一个 HTTP 端口上，
// 让 Claude Code、Codex 这类客户端直接连它，看转换器发出去的请求和收回来的回复。
//
// 一个请求只走一圈：收客户端请求（/v1/messages、/v1/messages/count_tokens、/v1/responses、/v1/chat/completions，
// 用 sdk/format/* 的入口转换器读）→ 转换器 Build 出上游请求 → 用标准库的 HTTP 客户端发出去 → 转换器的读者读回复 →
// 入口转换器写回客户端（流式边读边写）。
//
// 和框架的核心（rosetta/core）比，这里故意少做的：
//   - 不挑号、不重试、不冷却、不摘除，不用连接池：只有一个号，失败了把错误回给客户端，日志里打出转换器给的信号（框架会怎么做）。
//   - 不刷新令牌：凭据从一个 JSON 文件读（格式同 rosetta account add --credentials，cred.Parse），读一次。
//   - 只支持 HTTP 传输（convert.TransportHTTP）；WebSocket 回 500。
//   - TLS 档案（OutRequest.TLS）不生效：SDK 里没有按档案写 ClientHello 的拨号工具（它在框架的 core，用 utls），
//     这里一律用 Go 标准库的 TLS，日志里提醒一次。请求头的顺序、大小写也是标准库定的。对照握手和线上头顺序要用发布好的 rosetta。
//   - 不解 br 编码的回复（SDK 不带 brotli）；gzip、zstd 照解。
//
// 日志（log/slog）每个请求打两行：发出的请求（方法、地址、按顺序的请求头，凭据和像密钥的头只打长度）和回复的状态、信号。
package devhost

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"rosetta/sdk/convert"
	"rosetta/sdk/cred"
	"rosetta/sdk/format/chat"
	"rosetta/sdk/format/claude"
	"rosetta/sdk/format/responses"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/llm/reg"
	"rosetta/sdk/opt"
	"rosetta/sdk/zstd"
)

// 客户端请求的路径：rosetta 内置客户端转换器（conv/claudecode、conv/codexcli、conv/openaicompat）默认地址里带 /v1 的那些。
const (
	PathMessages  = "POST /v1/messages"
	PathCount     = "POST /v1/messages/count_tokens"
	PathResponses = "POST /v1/responses"
	PathChat      = "POST /v1/chat/completions"
)

// entries 是每个路径的客户端转换器，同 rosetta 的内置客户端转换器。
var entries = map[string]convert.Client[ir.Request, ir.Event]{
	PathMessages:  claude.Client{},
	PathCount:     claude.Client{}, // 按路径认出是数 token（claude.Client.Op）
	PathResponses: responses.Client{},
	PathChat:      chat.Client{},
}

// maxBody 是客户端请求体的上限，同 rosetta 的默认值（32 MB）。maxErrorBody 是读上游错误回复的上限（1 MB，同核心）。
const (
	maxBody      = 32 << 20
	maxErrorBody = 1 << 20
)

// Config 是调试宿主的设置。
type Config struct {
	Conv reg.UpstreamConv // 要调试的转换器：reg.OfUpstream(转换器包.登记变量)
	// Options 是叠在转换器默认值上的一层选项（YAML，同 rosetta.yaml 里 platforms 下这个转换器的写法）；空的用转换器默认。
	Options []byte
	// ResourceDir 是选项要的资源文件（opt.Resourced）所在的目录；资源名就是文件名。
	ResourceDir string
	Stored      cred.Stored // 号的凭据
	Auth        cred.Auth   // 号的认证方式；要和 Conv.Auth 一致
	BaseURL     string      // 号的地址；空的用 Conv.BaseURL
	Attrs       convert.Attrs
	// Slot 是凭据槽的值：转换器在请求头里写的凭据槽（convert.SlotRequired、SlotOptional）按名字问它。
	// nil 时用 DefaultSlot。
	Slot   func(name string, c cred.Stored) (string, bool)
	Client *http.Client // 发上游用；nil 时用 http.DefaultClient
	Log    *slog.Logger // nil 时不打日志（测试里常这样；Main 写到标准错误）
	Now    func() time.Time
}

// DefaultSlot 是默认的凭据槽：Authorization 写 "Bearer <令牌>"，别的槽（例 X-Api-Key、x-goog-api-key）写令牌原文。
// api key 号的令牌就是 key（cred.Parse 存在 AccessToken）。不合用时在 Config.Slot 里自己写（例：转换器的执行器另有写法）。
func DefaultSlot(name string, c cred.Stored) (string, bool) {
	if c.AccessToken == "" {
		return "", false
	}
	if strings.EqualFold(name, "Authorization") {
		return "Bearer " + c.AccessToken, true
	}
	return c.AccessToken, true
}

// Host 是调试宿主，实现 http.Handler。
type Host struct {
	c       Config
	opts    any
	mux     *http.ServeMux
	tlsOnce sync.Once
}

// New 加载选项（转换器默认值 + Config.Options 一层），查认证方式，建好路由。
func New(c Config) (*Host, error) {
	if c.Conv.Converter == nil || c.Conv.Load == nil {
		return nil, errors.New("没给转换器：Conv 写 reg.OfUpstream(转换器包.登记变量)")
	}
	if c.Auth != "" && string(c.Auth) != c.Conv.Auth {
		return nil, fmt.Errorf("凭据是 %s，转换器 %s 收 %s", c.Auth, c.Conv.Name, c.Conv.Auth)
	}
	if c.BaseURL == "" {
		c.BaseURL = c.Conv.BaseURL
	}
	if c.BaseURL == "" {
		return nil, fmt.Errorf("转换器 %s 没有默认地址：要写上游地址", c.Conv.Name)
	}
	c.BaseURL = strings.TrimRight(c.BaseURL, "/")
	if c.Slot == nil {
		c.Slot = DefaultSlot
	}
	if c.Client == nil {
		c.Client = http.DefaultClient
	}
	if c.Log == nil {
		c.Log = slog.New(slog.DiscardHandler)
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	o, err := c.Conv.Load(c.Options)
	if err != nil {
		return nil, fmt.Errorf("选项：%w", err)
	}
	if r, ok := o.(opt.Resourced); ok {
		if err := loadResources(r, c.ResourceDir); err != nil {
			return nil, err
		}
	}
	h := &Host{c: c, opts: o, mux: http.NewServeMux()}
	for p, e := range entries {
		h.mux.Handle(p, &route{h: h, entry: e})
	}
	return h, nil
}

// loadResources 读选项要的资源文件（同 rosetta：只从一个目录读，资源名是文件名）。
func loadResources(r opt.Resourced, dir string) error {
	names := r.Resources()
	if len(names) == 0 {
		return nil
	}
	m := make(map[string][]byte, len(names))
	for _, n := range names {
		b, err := os.ReadFile(filepath.Join(dir, n))
		if err != nil {
			return fmt.Errorf("选项要的资源 %s 读不了（放在 %s 下）：%w", n, dir, err)
		}
		m[n] = b
	}
	return r.SetResources(m)
}

// Options 是合好的选项（转换器的选项结构的指针）。
func (h *Host) Options() any { return h.opts }

func (h *Host) ServeHTTP(w http.ResponseWriter, r *http.Request) { h.mux.ServeHTTP(w, r) }

// clientKeyHeaders 是客户端带来的调用方密钥（同 rosetta 认调用方时去掉的头）：不转给转换器。
var clientKeyHeaders = []string{"Authorization", "X-Api-Key"}

// route 是一个路径的处理：一个入口转换器。
type route struct {
	h     *Host
	entry convert.Client[ir.Request, ir.Event]
}

func (rt *route) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	o := &out{w: w}
	c := &call{h: rt.h, entry: rt.entry, out: o, ctx: r.Context(), id: newID()}
	if err != nil {
		c.fail(convert.Failure{Status: http.StatusRequestEntityTooLarge, Code: convert.CodeTooLarge, Message: "请求体太大或没读完：" + err.Error()})
		return
	}
	hdr := r.Header.Clone()
	for _, k := range clientKeyHeaders {
		hdr.Del(k)
	}
	c.req = &convert.Req{Method: r.Method, Path: r.URL.Path, RawQuery: r.URL.RawQuery, Header: convert.HeaderOf(hdr), Body: body}
	c.serve()
	o.finish()
}

// Prepared 是转换器为一个客户端请求生成、已经填好凭据的上游请求（还没发）。
type Prepared struct {
	Method string
	URL    string
	Target string         // 请求行里的目标（路径和查询串），例 /v1/chat/completions；对照官方样本的请求行用它
	Header convert.Header // 照转换器给的顺序，凭据槽已填；传输占位（SlotTransport）已去掉
	Body   []byte
	Out    *convert.OutRequest // 转换器交出的原样
	Reader convert.UpstreamReader[ir.Event]
	Ins    convert.Inspect
}

// Prepare 让转换器为一个客户端请求生成上游请求，不发出去（对照官方样本的测试用）。
// path 是上面的路径常量之一。
func (h *Host) Prepare(path string, req *convert.Req) (*Prepared, error) {
	e := entries[path]
	if e == nil {
		return nil, fmt.Errorf("不认识的路径 %q", path)
	}
	c := &call{h: h, entry: e, req: req, id: newID(), ctx: context.Background()}
	p, f := c.prepare()
	if f != nil {
		return nil, fmt.Errorf("%d %s", f.Status, f.Message)
	}
	return p, nil
}

// call 是一个客户端请求。
type call struct {
	h     *Host
	entry convert.Client[ir.Request, ir.Event]
	req   *convert.Req
	ctx   context.Context
	id    string
	ins   convert.Inspect
	out   *out
	w     convert.ClientWriter[ir.Event]
}

func newID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return "dev_" + hex.EncodeToString(b[:])
}

func (c *call) writer() convert.ClientWriter[ir.Event] {
	if c.w == nil {
		c.w = c.entry.Writer(c.ins)
	}
	return c.w
}

// fail 回错误：没提交时回本格式的错误体，已经写出去了就在流里写错误。
func (c *call) fail(f convert.Failure) {
	if c.out.written {
		_ = c.writer().StreamError(c.out, f)
		return
	}
	_ = c.writer().Fail(c.out, f)
}

// prepare：入口读请求 → 转换器 Build → 填凭据槽。
func (c *call) prepare() (*Prepared, *convert.Failure) {
	h := c.h
	ins, err := c.entry.Inspect(c.req)
	if err != nil {
		return nil, &convert.Failure{Status: http.StatusBadRequest, Code: convert.CodeInvalidRequest, Message: err.Error()}
	}
	c.ins = ins
	up := h.c.Conv.Converter
	in := convert.NewInput[ir.Request](c.req, func() (*ir.Request, error) { return c.entry.Decode(c.req) })
	now := h.c.Now()
	a := &convert.Attempt{Node: "dev", NodeAttrs: h.c.Attrs, Opts: h.opts, Op: ins.Op, Class: ins.Class, ClientStream: ins.ClientStream,
		ClientFormat: c.entry.Format(), Caller: "dev", StickyKey: ins.StickyKey, N: 1, RequestID: c.id, Start: now, Now: now, BaseURL: h.c.BaseURL}
	or, rd, err := up.Build(in, a)
	if err != nil {
		return nil, &convert.Failure{Status: http.StatusBadRequest, Code: convert.CodeInvalidRequest, Message: err.Error()}
	}
	if or.Transport != convert.TransportHTTP {
		return nil, &convert.Failure{Status: http.StatusInternalServerError, Code: convert.CodeAPI,
			Message: "调试宿主只支持 HTTP 传输（OutRequest.Transport）；WebSocket 要用发布好的 rosetta 调"}
	}
	hd, err := h.fill(or.Header)
	if err != nil {
		return nil, &convert.Failure{Status: http.StatusInternalServerError, Code: convert.CodeAPI, Message: err.Error()}
	}
	method := or.Method
	if method == "" {
		method = http.MethodPost
	}
	base := h.c.BaseURL
	if or.Base != "" {
		base = or.Base
	}
	u, err := url.Parse(base + or.Path)
	if err != nil {
		return nil, &convert.Failure{Status: http.StatusInternalServerError, Code: convert.CodeAPI, Message: "上游地址不对：" + err.Error()}
	}
	return &Prepared{Method: method, URL: u.String(), Target: u.RequestURI(), Header: hd, Body: or.Body, Out: or, Reader: rd, Ins: ins}, nil
}

// fill 填凭据槽（同核心：必填的没有就报错，可省的没有就整行不写），去掉传输占位；转换器写了传输管的头就报错。
func (h *Host) fill(in convert.Header) (convert.Header, error) {
	out := make(convert.Header, 0, len(in))
	for _, f := range in {
		switch {
		case f.Slot == convert.SlotTransport:
			continue
		case convert.IsTransportHeader(f.Name):
			return nil, fmt.Errorf("请求头 %s 由传输写，转换器不能写", f.Name)
		case f.Slot == convert.NoSlot:
			out = append(out, f)
			continue
		}
		v, ok := h.c.Slot(f.Name, h.c.Stored)
		switch {
		case ok:
			out = append(out, convert.Field{Name: f.Name, Value: v, Slot: f.Slot})
		case f.Slot == convert.SlotRequired:
			return nil, fmt.Errorf("凭据里没有必填的 %s", f.Name)
		}
	}
	return out, nil
}

func (c *call) serve() {
	h := c.h
	p, f := c.prepare()
	if f != nil {
		h.c.Log.Warn("没发上游", "req", c.id, "status", f.Status, "err", f.Message)
		c.fail(*f)
		return
	}
	if p.Out.TLS != nil {
		h.tlsOnce.Do(func() {
			h.c.Log.Warn("转换器写了 TLS 档案：调试宿主不按档案握手，用 Go 标准库的 TLS；对照握手要用发布好的 rosetta")
		})
	}
	h.c.Log.Info("发上游", "req", c.id, "method", p.Method, "url", p.URL, "stream", p.Out.UpstreamStream, "headers", Redact(p.Header))
	hreq, err := http.NewRequestWithContext(c.ctx, p.Method, p.URL, bytes.NewReader(p.Body))
	if err != nil {
		c.fail(convert.Failure{Status: http.StatusInternalServerError, Code: convert.CodeAPI, Message: err.Error()})
		return
	}
	if p.Out.Chunked {
		hreq.ContentLength = -1
	}
	hreq.Header = make(http.Header, len(p.Header))
	for _, f := range p.Header {
		hreq.Header[f.Name] = append(hreq.Header[f.Name], f.Value)
	}
	start := time.Now()
	res, err := convert.SendHTTP(h.c.Client, hreq)
	if err != nil {
		h.c.Log.Warn("连不上上游", "req", c.id, "err", err, "not_sent", errors.Is(err, convert.ErrNotSent))
		c.fail(convert.Failure{Status: http.StatusBadGateway, Code: convert.CodeAPI, Message: "连不上上游：" + err.Error()})
		return
	}
	defer func() { _ = res.Body.Close() }()
	if err := decodeBody(res); err != nil {
		c.fail(convert.Failure{Status: http.StatusBadGateway, Code: convert.CodeAPI, Message: err.Error()})
		return
	}
	rh := convert.HeaderOf(res.Header)
	head := p.Reader.ReadHead(res.StatusCode, rh)
	h.c.Log.Info("上游回复", "req", c.id, "status", res.StatusCode, "content_type", rh.Get("Content-Type"),
		"first_byte_ms", time.Since(start).Milliseconds(), "meters", head.Meter)
	if res.StatusCode < 200 || res.StatusCode > 299 {
		b, _ := io.ReadAll(io.LimitReader(res.Body, maxErrorBody))
		v := p.Reader.Classify(&convert.ErrReply{Status: res.StatusCode, Header: rh, Body: b})
		v.Failure.Header = v.Failure.Header.Only(head.Keep)
		h.c.Log.Info("转换器认的错误", "req", c.id, "status", v.Failure.Status, "code", v.Failure.Code, "signal", SignalText(v.Signal))
		c.fail(v.Failure)
		return
	}
	framer := head.Framer
	if framer == nil {
		framer = convert.WholeBody
	}
	rd := &reading{c: c, rd: p.Reader, raw: head.Raw, status: res.StatusCode, hdr: convert.WithoutHop(rh.Only(head.Keep))}
	if f := rd.run(framer(res.Body)); f != nil {
		h.c.Log.Info("回复没读完", "req", c.id, "status", f.Status, "err", f.Message)
		c.fail(*f)
		return
	}
	h.c.Log.Info("写完", "req", c.id, "events", rd.events, "ms", time.Since(start).Milliseconds())
}

// decodeBody 按 Content-Encoding 解回复体：gzip（标准库没自动解时）、zstd。别的（例 br）报错。
func decodeBody(res *http.Response) error {
	enc := strings.ToLower(strings.TrimSpace(res.Header.Get("Content-Encoding")))
	var r io.Reader
	var err error
	switch {
	case enc == "" || enc == "identity" || res.Uncompressed:
		return nil
	case enc == "gzip":
		r, err = gzip.NewReader(res.Body)
	case enc == zstd.Name:
		r, err = zstd.Reader(res.Body)
	default:
		return fmt.Errorf("调试宿主不解 %s 编码的回复：请求头别要它（Accept-Encoding），或用发布好的 rosetta 调", enc)
	}
	if err != nil {
		return fmt.Errorf("回复体解码 %s：%w", enc, err)
	}
	res.Body = struct {
		io.Reader
		io.Closer
	}{r, res.Body}
	res.Header.Del("Content-Encoding")
	res.Header.Del("Content-Length")
	return nil
}

// reading 读一个 2xx 回复：分帧 → 读者 → 可写出了就写给客户端（同核心的 reading，少了看门狗、重试）。
type reading struct {
	c      *call
	rd     convert.UpstreamReader[ir.Event]
	raw    bool
	status int
	hdr    convert.Header

	step    convert.Step[ir.Event]
	pending []ir.Event
	rawPend []convert.RawEvent
	flushed bool
	headed  bool
	events  int
}

func (r *reading) run(fr convert.FrameReader) *convert.Failure {
	for {
		ev, err := fr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return &convert.Failure{Status: http.StatusBadGateway, Code: convert.CodeAPI, Message: "上游的流没结束就断了：" + err.Error()}
		}
		r.events++
		r.step.Reset()
		r.rd.Feed(ev, &r.step)
		if f := r.take(); f != nil {
			return f
		}
		if r.step.Done {
			break
		}
	}
	r.step.Reset()
	complete := r.rd.Finish(&r.step)
	if f := r.take(); f != nil {
		return f
	}
	switch {
	case !complete:
		return &convert.Failure{Status: http.StatusBadGateway, Code: convert.CodeAPI, Message: "上游的流没结束就断了（转换器的 Finish 说不完整）"}
	case !r.flushed:
		return &convert.Failure{Status: http.StatusBadGateway, Code: convert.CodeAPI, Message: "上游没回任何内容（转换器没报过 Step.Flush）"}
	}
	if err := r.c.writer().Finish(r.c.out); err != nil {
		return &convert.Failure{Status: http.StatusBadGateway, Code: convert.CodeAPI, Message: "写客户端：" + err.Error()}
	}
	return nil
}

// take 处理读者这一步：攒事件、可写出就写、流里来了失败就停。
func (r *reading) take() *convert.Failure {
	s := &r.step
	if r.raw && !r.headed {
		r.hdr = append(r.hdr, s.Header...)
	}
	if r.raw {
		if len(s.Events) != 0 {
			return &convert.Failure{Status: http.StatusInternalServerError, Code: convert.CodeAPI, Message: "转换器违规：回复按 Raw 写却给出了中间事件"}
		}
		r.rawPend = append(r.rawPend, s.Raw...)
	} else {
		if len(s.Raw) != 0 {
			return &convert.Failure{Status: http.StatusInternalServerError, Code: convert.CodeAPI, Message: "转换器违规：回复按转换写却给出了原始帧"}
		}
		r.pending = append(r.pending, s.Events...)
	}
	if len(s.Send) > 0 {
		return &convert.Failure{Status: http.StatusInternalServerError, Code: convert.CodeAPI, Message: "转换器在 HTTP 回复里要发消息（Step.Send 只在 WebSocket 时用）"}
	}
	r.flushed = r.flushed || s.Flush
	if r.flushed {
		if err := r.write(); err != nil {
			return &convert.Failure{Status: http.StatusBadGateway, Code: convert.CodeAPI, Message: "写客户端：" + err.Error()}
		}
	}
	if s.Failure != nil {
		r.c.h.c.Log.Info("流里的失败", "req", r.c.id, "status", s.Failure.Status, "signal", SignalText(s.Signal))
		return s.Failure
	}
	return nil
}

func (r *reading) write() error {
	w := r.c.writer()
	o := r.c.out
	if r.raw {
		if len(r.rawPend) == 0 {
			return nil
		}
		if !r.headed {
			r.headed = true
			if err := w.Head(o, r.status, r.hdr); err != nil {
				return err
			}
		}
		for _, ev := range r.rawPend {
			if err := w.WriteRaw(o, ev); err != nil {
				return err
			}
		}
		r.rawPend = r.rawPend[:0]
		return nil
	}
	if len(r.pending) == 0 {
		return nil
	}
	err := w.Write(o, r.pending)
	r.pending = r.pending[:0]
	return err
}

// out 实现 convert.Out（同核心的 out）：回复头攒到第一次写才写出，每次写完冲一次。
type out struct {
	w       http.ResponseWriter
	status  int
	hdr     convert.Header
	headSet bool
	written bool
	err     error
}

func (o *out) Head(status int, h convert.Header) {
	if !o.written {
		o.status, o.hdr, o.headSet = status, h, true
	}
}

func (o *out) Write(p []byte) error {
	if o.err != nil {
		return o.err
	}
	o.writeHead()
	if _, err := o.w.Write(p); err != nil {
		o.err = err
		return err
	}
	if fl, ok := o.w.(http.Flusher); ok {
		fl.Flush()
	}
	return nil
}

func (o *out) writeHead() {
	if o.written {
		return
	}
	o.written = true
	if !o.headSet {
		o.status = http.StatusOK
	}
	h := o.w.Header()
	for _, f := range o.hdr {
		h[f.Name] = append(h[f.Name], f.Value)
	}
	o.w.WriteHeader(o.status)
}

// finish：定过回复头、一个字节都没写的，把头写出去。
func (o *out) finish() {
	if o.headSet && !o.written && o.err == nil {
		o.writeHead()
	}
}

// secretWords 是像密钥的头名里会有的词（不分大小写）：这些头的值只打长度。
var secretWords = []string{"authorization", "cookie", "key", "token", "secret", "session", "signature", "password"}

// Redact 把请求头写成一行给人看：照顺序，凭据槽和名字像密钥的头只写长度。例：
// "Content-Type: application/json | Authorization: <已隐去 51 字节>"。
func Redact(h convert.Header) string {
	var b strings.Builder
	for i, f := range h {
		if i > 0 {
			b.WriteString(" | ")
		}
		b.WriteString(f.Name)
		b.WriteString(": ")
		if f.Slot != convert.NoSlot || secret(f.Name) {
			fmt.Fprintf(&b, "<已隐去 %d 字节>", len(f.Value))
		} else {
			b.WriteString(f.Value)
		}
	}
	return b.String()
}

func secret(name string) bool {
	n := strings.ToLower(name)
	for _, w := range secretWords {
		if strings.Contains(n, w) {
			return true
		}
	}
	return false
}

// SignalText 把转换器给的信号写成给人看的一句：框架拿到这个信号会怎么做。
func SignalText(s convert.Signal) string {
	var b strings.Builder
	switch s.Then {
	case convert.Return:
		b.WriteString("回给客户端")
	case convert.RetrySame:
		fmt.Fprintf(&b, "同一个号再试（最多 %d 次）", max(s.Times, 1))
	case convert.RetryOther:
		b.WriteString("换号再试")
	}
	if s.Wait > 0 {
		fmt.Fprintf(&b, "，先等 %s", s.Wait)
	}
	if !s.EjectUntil.IsZero() {
		fmt.Fprintf(&b, "，这个号冷却到 %s", s.EjectUntil.Format(time.RFC3339))
	}
	if s.CredentialInvalid {
		b.WriteString("，先刷新凭据")
	}
	if s.Reason != "" {
		b.WriteString("（原因 " + s.Reason + "）")
	}
	return b.String()
}
