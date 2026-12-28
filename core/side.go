package core

import (
	"context"
	"errors"
	"net/http"
)

// 业务包自己发、不给客户端的请求（11-24 用户定：例如管理员手动在一个号上发的额度探测）。核心不知道这些请求是干什么的：
// 业务包自己造中间格式的请求，用 Server.Send 在指定节点上发。

// Side 是业务包自己造的一个请求。
type Side[M, E any] struct {
	Node      string // 当前快照里的节点编号
	Mid       *M     // 中间格式的请求（转换器从它组装）
	Class     string // 请求类别（Attempt.Class）
	Caller    Caller
	StickyKey string
	RouteKey  string // 这次是按哪个模型/路由键发的（只冷却模型的信号用；空时退到 OutRequest.Model）
	Header    Header // 当作客户端请求头交给转换器（Input.Raw.Header）；可以空
	// Writer 收回复（例：管理员测试连接要看回复的文字、第一个字什么时候到）；nil 时回复丢掉。
	Writer ClientWriter[E]
	// Attrs 是业务包交给转换器的属性（Attempt.RouteAttrs，同路由给的属性）；可以是 nil。核心不看。
	// 例：用重置卡时卡的编号、这次的编号。
	Attrs Attrs
}

// SideResult 是 Send 的结果。
type SideResult struct {
	RequestID string  // 这个请求的编号（同普通请求的 Record.RequestID）
	Status    int     // 成功（上游 2xx、回复读完）时 200；失败时给客户端的状态码（上游的错误回复是上游的状态码；没发出去时可能是 0）
	Meter     []Meter // 回复头交出的计量（也照常交给了 Reporter.Meter）
	Usage     []Meter // PerRequest 的计量（例：转换器交出的 4 个 token 数；同普通请求的 Record.Meters）
	Signal    Signal  // 失败时转换器给的信号（业务包据此说明这个节点会怎么处理）；成功时零值
}

// ErrNoNode 是 Send 的节点不在当前快照里。
var ErrNoNode = errors.New("节点不在当前快照里")

// Send 在 r.Node 上发 r：走这个节点的上游转换器、凭据、传输，只试一次——不重试、不换节点、不读也不改会话状态、不写请求记录；
// 回复交给 r.Writer（nil 时丢掉），回复头里的计量照常交给 Reporter.Meter，也放进结果。上游的错误按转换器的信号摘除这个节点（例：429 用量满了），
// 和普通请求一样。失败时返回原因。
func (s *Server[M, E]) Send(ctx context.Context, r Side[M, E]) (SideResult, error) {
	snap := s.snap.Load()
	if snap == nil {
		return SideResult{}, ErrNoNode
	}
	n := snap.nodes[r.Node]
	if n == nil {
		return SideResult{}, ErrNoNode
	}
	c := &call[M, E]{s: s, client: sideEntry[M, E]{w: r.Writer}, ctx: ctx, start: s.cfg.Now(), id: s.cfg.NewID(), snap: snap, side: true,
		caller: r.Caller, req: &Req{Header: r.Header}, ins: Inspect{StickyKey: r.StickyKey, RouteKey: r.RouteKey, Class: r.Class}, mid: r.Mid, route: Route{Attrs: r.Attrs},
		pool: snap.pools[n.Pool], out: &out{w: &sideOut{}, g: s.guard}, exclude: map[nodeKey]bool{}, sameCount: map[string]int{}}
	c.slot = s.guard.open(c.id)
	c.out.slot = c.slot
	defer s.guard.close(c.slot)
	defer c.recoverPanic()
	c.attempts = 1
	c.node = n
	f := c.attempt(n)
	res := SideResult{RequestID: c.id, Status: http.StatusOK, Meter: c.sideMeters, Usage: c.meters}
	if f != nil {
		res.Signal = f.sig
		if !f.sig.EjectUntil.IsZero() {
			c.ejectNode(n, f.sig)
		}
		res.Status = f.f.Status
		return res, errors.New(f.f.Message)
	}
	return res, nil
}

// sideEntry 是 Send 用的入口：没有客户端，请求是业务包给的中间值，回复交给 w（nil 时丢掉）。格式名是空串（上游转换器按“转换”处理）。
type sideEntry[M, E any] struct{ w ClientWriter[E] }

func (sideEntry[M, E]) Format() string                { return "" }
func (sideEntry[M, E]) Inspect(*Req) (Inspect, error) { return Inspect{}, nil }
func (sideEntry[M, E]) Decode(*Req) (*M, error) {
	return nil, errors.New("业务包的请求没有原文")
}
func (e sideEntry[M, E]) Writer(Inspect) ClientWriter[E] {
	if e.w != nil {
		return e.w
	}
	return sideWriter[E]{}
}

// sideWriter 什么都不写。
type sideWriter[E any] struct{}

func (sideWriter[E]) Head(Out, int, Header) error { return nil }
func (sideWriter[E]) Write(Out, []E) error        { return nil }
func (sideWriter[E]) WriteRaw(Out, RawEvent) error {
	return nil
}
func (sideWriter[E]) Fail(Out, Failure) error        { return nil }
func (sideWriter[E]) StreamError(Out, Failure) error { return nil }
func (sideWriter[E]) Finish(Out) error               { return nil }

// sideOut 是丢掉回复的 http.ResponseWriter。
type sideOut struct {
	h http.Header
}

func (o *sideOut) Header() http.Header {
	if o.h == nil {
		o.h = http.Header{}
	}
	return o.h
}
func (o *sideOut) Write(p []byte) (int, error) { return len(p), nil }
func (o *sideOut) WriteHeader(int)             {}
