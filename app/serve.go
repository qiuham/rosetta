package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"rosetta/core/master"
)

// Serve 加载配置目录、在 listen 地址上接请求，直到 ctx 取消。配置目录热加载；listen、database、平台设置的 base_url
// 只在启动时读（令牌地址等平台选项每次从当前配置读）。后台给还没有模型清单的号自动补拉（catalog.Run）。
// ctx 取消时优雅关闭，最多等 30 秒。
//
// rosetta serve 里它跑在主进程（package master）起的工作进程里：监听的套接字由主进程给。
// 新的就绪后主进程叫这个进程交班：回复带 Connection: close，空闲满 drain 的连接才关，
// 等手上的请求和流完了（最多 drain_timeout）返回 nil。主进程没了也这样交班退出。
// 不是工作进程时（测试）自己监听，不参与交班。
func Serve(ctx context.Context, dir string, log *slog.Logger) error {
	g, err := New(dir, Options{Log: log})
	if err != nil {
		return err
	}
	defer func() { _ = g.Close() }()
	for _, err := range g.CheckCredentials() {
		log.Error("凭据不能用，这个账号的请求会失败；重新加号后不用重启", "err", err)
	}
	ln, mc, err := g.listen()
	if err != nil {
		return err
	}
	bctx, stopBackground := context.WithCancel(ctx)
	defer stopBackground()
	go g.Run(bctx)
	sv := &serving{g: g, log: log, ln: ln, cs: &conns{m: map[net.Conn]connState{}}}
	h := g.Handler
	sv.hs = &http.Server{ReadHeaderTimeout: 30 * time.Second, ConnState: sv.cs.hook, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if sv.draining.Load() {
			// 交班：客户端不再复用这条连接，下一个请求新建连接，由新工作进程接。
			w.Header().Set("Connection", "close")
		}
		h.ServeHTTP(w, r)
	})}
	al := &acceptedListener{Listener: ln, first: make(chan struct{})}
	errc := make(chan error, 1)
	go func() { errc <- sv.hs.Serve(al) }()
	log.Info("rosetta 开始监听", "listen", ln.Addr().String(), "version", g.Loader.Status().Version, "worker", mc != nil)
	sv.drainc = make(chan struct{})
	if mc != nil {
		// 等 Serve 真的开始 Accept 了再报就绪。
		select {
		case <-al.first:
		case err := <-errc:
			return err
		}
		if err := sv.ready(mc); err != nil {
			return err
		}
	}
	return sv.loop(ctx, errc, mc, stopBackground)
}

// loop 接请求，直到 ctx 取消、Serve 出错、或主进程叫交班；收到重启请求时由主进程切换程序。
func (sv *serving) loop(ctx context.Context, errc chan error, mc *master.Conn, stopBackground func()) error {
	for {
		select {
		case err := <-errc:
			return err
		case <-ctx.Done():
			sctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			return sv.hs.Shutdown(sctx)
		case b := <-sv.g.restart:
			sv.replace(mc, b)
		case <-sv.drainc:
			stopBackground()
			sv.drain(ctx)
			return nil
		}
	}
}

type restartRequest struct{ bin, tag string }

func (sv *serving) replace(mc *master.Conn, b restartRequest) {
	sv.pending.Store(&b)
	if err := mc.Replace(b.tag, b.bin); err != nil {
		sv.pending.Store(nil)
		sv.handoffFailed(b, err)
	}
}

func (sv *serving) handoffFailed(b restartRequest, err error) {
	sv.g.restarting.Store(false)
	sv.log.Error("网页上要求的重启没成，接着用这个进程", "bin", b.bin, "err", err)
}

// listen 取监听的套接字：主进程起的工作进程用主进程给的；不是工作进程时（测试）自己监听。
func (g *Gateway) listen() (net.Listener, *master.Conn, error) {
	ln, mc, err := master.Worker()
	if err != nil {
		return nil, nil, err
	}
	if mc != nil {
		return ln, mc, nil
	}
	ln, err = net.Listen("tcp", g.Listen)
	return ln, nil, err
}

// serving 是工作进程接请求的那一套：交班时用。
type serving struct {
	g        *Gateway
	log      *slog.Logger
	ln       net.Listener
	hs       *http.Server
	cs       *conns
	draining atomic.Bool
	drainc   chan struct{}                  // 主进程叫交班时关
	pending  atomic.Pointer[restartRequest] // 请主进程换的那一份，等回话
}

// ready 向主进程报就绪，开始收主进程的消息。
func (sv *serving) ready(mc *master.Conn) error {
	stuck := func(req string, d time.Duration) {
		if err := mc.Hung(fmt.Sprintf("请求 %s 卡在转换器里 %v", req, d.Round(time.Millisecond))); err != nil {
			sv.log.Error("向主进程报卡死没报出去，等主进程按心跳判", "err", err)
		}
	}
	sv.g.stuck.Store(&stuck)
	if err := mc.Ready(); err != nil {
		return fmt.Errorf("向主进程报就绪：%w", err)
	}
	go mc.Recv(func() { close(sv.drainc) }, func(reason string) {
		if b := sv.pending.Swap(nil); b != nil {
			sv.handoffFailed(*b, errors.New(reason))
		}
	})
	sv.g.worker.Store(true)
	return nil
}

// drain 交班：回复带 Connection: close，空闲满 drain 的连接才关，等手上的请求和流完了（最多 drain_timeout）。
func (sv *serving) drain(ctx context.Context) {
	c := sv.g.Loader.Current()
	sv.log.Info("主进程叫交班：等手上的请求和流完了退出", "drain", c.Drain)
	sv.draining.Store(true)
	// 留着的上游 WebSocket 连接（会话的长连接）不迁移：交班时关掉，新进程第一次请求新开（设计稿 5.8）。
	sv.g.Core.CloseHeld()
	t1 := time.Now()
	left := make(chan int, 1)
	go func() { left <- sv.cs.drain(sv.ln, c.Drain, c.DrainTimeout) }()
	select {
	case n := <-left:
		if n > 0 {
			sv.log.Warn("等手上的请求和流到了上限，强关剩下的连接", "left", n, "drain_timeout", c.DrainTimeout)
		}
	case <-ctx.Done():
		sctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = sv.hs.Shutdown(sctx)
	}
	_ = sv.hs.Close()
	sv.log.Info("手上的请求和流都完了，退出", "wait", time.Since(t1).Round(time.Millisecond))
}

// acceptedListener 在第一次 Accept 时关 first：http.Server 真的开始接连接了。
type acceptedListener struct {
	net.Listener
	once  sync.Once
	first chan struct{}
}

func (l *acceptedListener) Accept() (net.Conn, error) {
	l.once.Do(func() { close(l.first) })
	return l.Listener.Accept()
}

// ---- 接班 ----

// conns 记着每条连接的状态和进入这个状态的时刻：交班时按它关空闲的旧连接。
type conns struct {
	mu sync.Mutex
	m  map[net.Conn]connState
}

type connState struct {
	st    http.ConnState
	since time.Time
}

// hook 挂在 http.Server.ConnState 上。
func (c *conns) hook(nc net.Conn, st http.ConnState) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if st == http.StateClosed || st == http.StateHijacked {
		delete(c.m, nc)
		return
	}
	c.m[nc] = connState{st, time.Now()}
}

// drain 交班：先停止接新连接（关这个进程手里的监听套接字，新程序手里那份不受影响）；
// 旧连接上来的请求照接，回复带 Connection: close（由 Serve 的处理器加），回完连接就关；
// 空闲（或连上了还没发请求）满 idle 的连接才由这里关——刚回完一个长流的连接，客户端往往马上复用，
// 这时关会撞上客户端正发的请求，所以要等它空闲一阵。全部连接都关了返回 0；到 timeout 还剩几条，返回剩几条。
func (c *conns) drain(ln net.Listener, idle, timeout time.Duration) int {
	_ = ln.Close()
	deadline := time.Now().Add(timeout)
	for {
		c.mu.Lock()
		now := time.Now()
		for nc, s := range c.m {
			if (s.st == http.StateIdle || s.st == http.StateNew) && now.Sub(s.since) >= idle {
				_ = nc.Close()
				delete(c.m, nc)
			}
		}
		n := len(c.m)
		c.mu.Unlock()
		if n == 0 {
			return 0
		}
		if now.After(deadline) {
			return n
		}
		time.Sleep(50 * time.Millisecond)
	}
}
