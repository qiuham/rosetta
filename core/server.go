package core

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

// Config 是建 Server 用的东西。转换器按名字登记；节点、调用方、凭据由业务包给。
type Config[M, E any] struct {
	Clients     map[string]Client[M, E]   // 实现名 → 客户端转换器，例："codex_cli"；哪个地址用哪个由快照的 Entries 定
	Upstreams   map[string]Upstream[M, E] // 实现名 → 上游转换器，例："codex"
	Callers     Callers
	Credentials Credentials
	Reporter    Reporter
	Explainer   Explainer // 可选
	// HTTPClient 可选：按节点地址给 HTTP 客户端（代理、拨号、根证书、连接池的参数）；nil 时用默认的。核心按节点 + 世代各复制一份
	// （Transport 是 *http.Transport 时 Clone，别的 RoundTripper 原样用），所以不同节点不共用上游连接（Server.client）。
	HTTPClient func(e Endpoint) *http.Client
	// Decoders 是回复体解码器：Content-Encoding 的值（小写）→ 解码。gzip、deflate（标准库）、br（andybalholm/brotli）核心自带；别的由业务包接进来（例：zstd）。
	Decoders   map[string]func(io.Reader) (io.Reader, error)
	MaxBody    int64            // 请求体上限；0 表示 32 MB
	NewID      func() string    // 请求编号；nil 时用随机 16 个十六进制字符
	Now        func() time.Time // nil 时用 time.Now
	MaxPending int              // 可写出前最多攒几个事件；0 表示 100000
	// Stuck 可选：一个请求卡在转换器里超过 ConverterLimit（0 表示 5 秒）时调，只调一次。
	// 业务包在这里报主进程“工作进程卡死”（设计稿 5.8）。nil 时不开转换器看门狗。
	Stuck          func(requestID string, d time.Duration)
	ConverterLimit time.Duration
	// SessionMax、SessionTTL 是会话状态（session.go）的上限：最多几条（0 表示 10 万）、最后一次记下以后多久不用就丢（0 表示 1 小时）。
	SessionMax int
	SessionTTL time.Duration
	// BeforeAttempt 在每次真正发出前调用。业务包可用它做前置动作；业务包自己发的 Side 不调用。
	BeforeAttempt func(context.Context, *Attempt)
	// RouteKeys 可选：把 Inspect 读出的路由键翻成候选路由键（按顺序试，第一条在快照里有路由的算，选中的键写回
	// Inspect.RouteKey 给挑号、记录、转换器看）。例：agy 网关把模型和 reasoning_effort 拆开发，业务包按号支持的
	// 模型目录合成实际模型名，先按目标模型路由，没有号接再退回原来的键。
	RouteKeys func(caller Caller, req *Req, key string) []string
	// HeldMax、HeldIdle 是留着的上游 WebSocket 连接（held.go）的上限：最多几条（0 表示 256）、空闲多久关掉（0 表示 10 分钟）。
	HeldMax  int
	HeldIdle time.Duration
}

// Server 是核心。并发安全。
type Server[M, E any] struct {
	cfg    Config[M, E]
	snap   atomic.Pointer[compiled]
	picker *picker
	budget budget
	guard  *guard // 转换器看门狗；Config.Stuck 为 nil 时为 nil

	clientMu sync.Mutex
	clients  map[nodeKey]*http.Client // 每个节点自己的客户端（Server.client）
	conns    *conns                   // 带 TLS 档案的请求的连接池（OutRequest.TLS）
	profiles sync.Map                 // *TLSProfile → 查过的结果（profileInfo）；换快照时清空（档案在节点的选项里，换快照指针就换）
	sessions *sessions                // 会话状态（session.go）
}

// New 建一个 Server。要先 Apply 一份快照才能处理请求。
func New[M, E any](cfg Config[M, E]) *Server[M, E] {
	if cfg.MaxBody <= 0 {
		cfg.MaxBody = 32 << 20
	}
	if cfg.NewID == nil {
		cfg.NewID = randomID
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.MaxPending <= 0 {
		cfg.MaxPending = 100000
	}
	dec := maps.Clone(builtinDecoders)
	for k, f := range cfg.Decoders {
		dec[k] = f
	}
	cfg.Decoders = dec
	s := &Server[M, E]{cfg: cfg, picker: newPicker(), clients: map[nodeKey]*http.Client{}, conns: newConns(), guard: newGuard(cfg.ConverterLimit, cfg.Stuck),
		sessions: newSessions(cfg.SessionMax, cfg.SessionTTL, cfg.HeldMax, cfg.HeldIdle)}
	s.sessions.log = s.log
	return s
}

func randomID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// Apply 换上一份新快照：先查全部引用，全过才原子替换；有一处不过就整份不要，返回错误，旧快照照用。
// 快照交出以后调用方不能再改它。
func (s *Server[M, E]) Apply(snap *Snapshot) error {
	ups := make(map[string]bool, len(s.cfg.Upstreams))
	for k := range s.cfg.Upstreams {
		ups[k] = true
	}
	cls := make(map[string]bool, len(s.cfg.Clients))
	for k := range s.cfg.Clients {
		cls[k] = true
	}
	c, err := compile(snap, ups, cls)
	if err != nil {
		return err
	}
	c.mux = http.NewServeMux() // compile 查过写法、不重复，这里不会 panic
	for _, e := range c.entries {
		c.mux.Handle(e.Path, &entryHandler[M, E]{s: s, entry: e, client: s.cfg.Clients[e.Client]})
	}
	s.snap.Store(c)
	s.picker.reset(c)
	s.profiles.Clear()
	s.dropClients(c)
	return nil
}

// Route 按当前快照查路由：入口路径 + 路由键 → 第一条匹配的路由。还没有快照或没有路由时返回 false。
// 业务包的应用路由（例：本地数 token）要和核心用同一张路由表时用它。
func (s *Server[M, E]) Route(entryPath, key string) (Route, bool) {
	return s.RouteFor(entryPath, key, "")
}

// RouteFor 同 Route，按客户端（Caller.Harness）匹配带 Harness 的键。
func (s *Server[M, E]) RouteFor(entryPath, key, harness string) (Route, bool) {
	c := s.snap.Load()
	if c == nil {
		return Route{}, false
	}
	return c.route(entryPath, key, harness)
}

// MatchRouteFor 按候选路由键依次找路由（和核心挑路由同一套规则：先用有可用节点的，都没有再落到 Restrict 的）；
// 返回命中的路由、命中的键。业务包在核心尝试循环外查路由（数 token）时用它。
func (s *Server[M, E]) MatchRouteFor(entryPath string, keys []string, harness string) (Route, string, bool) {
	c := s.snap.Load()
	if c == nil {
		return Route{}, "", false
	}
	return c.matchKeys(entryPath, keys, harness)
}

// Converters 返回本程序编进来的上游转换器的实现名，排好序。业务包拼快照时用（5.5）。
func (s *Server[M, E]) Converters() []string {
	out := make([]string, 0, len(s.cfg.Upstreams))
	for k := range s.cfg.Upstreams {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Handler 返回按当前快照的入口分发的 http.Handler：换快照时入口跟着换，不用重建。没有快照、没有这个入口时回 404。
func (s *Server[M, E]) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := s.snap.Load()
		if c == nil {
			http.NotFound(w, r)
			return
		}
		c.mux.ServeHTTP(w, r)
	})
}

// Entry 报告当前快照里谁接请求 r：入口和它的路径写法。业务包分开模型入口和别的地址、给入口包一层（例：本地数 token）时用它。
func (s *Server[M, E]) Entry(r *http.Request) (*Entry, bool) {
	c := s.snap.Load()
	if c == nil {
		return nil, false
	}
	if _, pattern := c.mux.Handler(r); pattern != "" {
		e := c.entries[pattern]
		return e, e != nil
	}
	return nil, false
}

// client 是节点 n 自己的客户端：第一次用时从 Config.Client（没给时用默认的）复制一份，按节点 + 世代记下。
// 不同节点不共用上游连接：标准库的连接池在 Transport 里，复制后各是各的；带 TLS 档案的请求（conns）和 WebSocket 拨号
// 按这个客户端分连接池。节点从快照里拿掉以后，它的空闲连接在 Apply 时关掉（dropClients）。
func (s *Server[M, E]) client(n *Node) *http.Client {
	k := nodeKey{n.ID, n.Gen}
	s.clientMu.Lock()
	defer s.clientMu.Unlock()
	if c := s.clients[k]; c != nil {
		return c
	}
	var base *http.Client
	if s.cfg.HTTPClient != nil {
		base = s.cfg.HTTPClient(n.Endpoint)
	} else {
		base = defaultClient(n.Endpoint)
	}
	c := &http.Client{Transport: base.Transport, CheckRedirect: base.CheckRedirect, Jar: base.Jar, Timeout: base.Timeout}
	if t, ok := base.Transport.(*http.Transport); ok {
		c.Transport = t.Clone()
	}
	s.clients[k] = c
	return c
}

// NodeClient 是当前快照里节点 id 自己的客户端（名字暂定）：就是这个节点的对话请求用的那个（client），代理、拨号、根证书、
// 连接池都同。业务包替这个节点自己发的请求（例：刷新令牌、拉模型清单）用它，所以也不和别的节点共用上游连接。
// 节点不在当前快照里时返回 false。核心不知道这些请求是干什么的。
func (s *Server[M, E]) NodeClient(id string) (*http.Client, bool) {
	c := s.snap.Load()
	if c == nil {
		return nil, false
	}
	n := c.nodes[id]
	if n == nil {
		return nil, false
	}
	return s.client(n), true
}

// dropClients 换快照时调：不在新快照里的节点（删了、世代变了），关掉它的空闲连接，忘掉它的客户端。
// 正在用的连接不动，那次尝试做完由标准库或 conns 自己关。
func (s *Server[M, E]) dropClients(c *compiled) {
	keep := make(map[nodeKey]bool, len(c.snap.Nodes))
	for i := range c.snap.Nodes {
		keep[nodeKey{c.snap.Nodes[i].ID, c.snap.Nodes[i].Gen}] = true
	}
	var gone []*http.Client
	s.clientMu.Lock()
	for k, cl := range s.clients {
		if !keep[k] {
			gone = append(gone, cl)
			delete(s.clients, k)
		}
	}
	s.clientMu.Unlock()
	for _, cl := range gone {
		cl.CloseIdleConnections()
		s.conns.drop(cl)
	}
}

// profileInfo 是查过的 TLS 档案：内容写成的键（连接池按它分）和查的结果。
type profileInfo struct {
	key string
	err error
}

// checkProfile 查转换器给的 TLS 档案（每份只查一次），返回连接池用的键。
func (s *Server[M, E]) checkProfile(p *TLSProfile) (string, error) {
	if v, ok := s.profiles.Load(p); ok {
		pi := v.(profileInfo)
		return pi.key, pi.err
	}
	pi := profileInfo{key: profileKey(p), err: p.Check()}
	s.profiles.Store(p, pi)
	return pi.key, pi.err
}

// CloseIdle 关掉带 TLS 档案的请求的空闲连接（关停和测试用）。正在用的连接不动。
func (s *Server[M, E]) CloseIdle() { s.conns.closeIdle() }

// CloseHeld 关掉全部留着的上游 WebSocket 连接（held.go），之后也不再留（交班、关停时调；设计稿 5.8：换进程不迁移）。
// 正在用的连接等那次尝试做完再关。
func (s *Server[M, E]) CloseHeld() { s.sessions.closeHeld() }

func (s *Server[M, E]) log(level int, msg string, kv ...any) {
	if s.cfg.Reporter != nil {
		s.cfg.Reporter.Log(level, msg, kv...)
	}
}

type entryHandler[M, E any] struct {
	s      *Server[M, E]
	entry  *Entry
	client Client[M, E]
}

func (h *entryHandler[M, E]) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s := h.s
	c := &call[M, E]{s: s, client: h.client, path: h.entry.Path, start: s.cfg.Now(), id: s.cfg.NewID(),
		ctx: r.Context(), out: &out{w: w, g: s.guard}, exclude: map[nodeKey]bool{}, sameCount: map[string]int{}}
	c.meters = c.meterBuf[:0]
	c.slot = s.guard.open(c.id)
	c.out.slot = c.slot
	defer s.guard.close(c.slot)
	defer c.record()
	defer c.recoverPanic()
	c.snap = s.snap.Load()
	if c.snap == nil {
		c.failNow(Failure{Status: http.StatusServiceUnavailable, Code: CodeAPI, Message: "还没有配置快照"})
		return
	}
	caller, f := s.cfg.Callers.Lookup(r, h.entry)
	if f != nil {
		c.failNow(*f)
		return
	}
	c.caller = caller
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, s.cfg.MaxBody))
	var tooBig *http.MaxBytesError
	switch {
	case errors.As(err, &tooBig):
		c.failNow(Failure{Status: http.StatusRequestEntityTooLarge, Code: CodeTooLarge, Message: "请求体太大"})
		return
	case err != nil:
		s.log(LevelInfo, "读请求体失败", "req", c.id, "caller", caller.Name, "err", err)
		c.outcome = Disconnected
		return
	}
	hdr := r.Header.Clone()
	for _, k := range caller.Strip {
		hdr.Del(k)
	}
	c.req = &Req{Method: r.Method, Path: r.URL.Path, RawQuery: r.URL.RawQuery, Header: HeaderOf(hdr), Body: body, Opts: h.entry.Opts}
	c.serve()
}

// budget 是重试预算（照 Envoy retry budget）：正在重试的请求数不超过正在处理的请求数 × 占比，最少 3 个。
type budget struct {
	active, retrying atomic.Int64
}

func (b *budget) allow(ratio float64) bool {
	if ratio <= 0 {
		return true
	}
	limit := max(int64(float64(b.active.Load())*ratio), 3)
	return b.retrying.Load() < limit
}

// fail 是一次尝试的失败。
type failure struct {
	f         Failure
	sig       Signal
	real      bool // 上游回了错误（非 2xx 或流里的失败事件）
	fatal     bool // 客户端的错：不重试，直接回
	canceled  bool // 客户端断开
	noAttempt bool // 还没向上游发这次尝试（例如并发满载/取不到凭据）：不占 MaxAttempts
	outcome   Outcome
}

func explainFailure(status int, code, msg string) Failure {
	return Failure{Status: status, Code: code, Message: msg}
}

func (s *Server[M, E]) explain(kind string, f Failure, x ExplainInfo) Failure {
	if s.cfg.Explainer == nil {
		return f
	}
	x.Now = s.cfg.Now()
	return s.cfg.Explainer.Explain(kind, f, x)
}

// errString 给日志用，不带凭据。
func errString(err error) string { return fmt.Sprint(err) }

// recoverPanic：转换器（或核心）panic 时本请求回 500，记一条，进程不退（设计稿 9.2）。
func (c *call[M, E]) recoverPanic() {
	v := recover()
	if v == nil {
		return
	}
	c.s.log(LevelError, "处理请求时 panic，本请求回 500", "req", c.id, "panic", fmt.Sprint(v))
	c.outcome = Failed
	if c.out.committed() {
		return
	}
	defer func() { _ = recover() }() // 写错误时再 panic 就不写了
	f := Failure{Status: http.StatusInternalServerError, Code: CodeAPI, Message: "网关内部错误（请求编号 " + c.id + "）"}
	if c.w == nil && c.client != nil {
		c.w = c.client.Writer(c.ins)
	}
	_ = c.w.Fail(c.out, f)
}
