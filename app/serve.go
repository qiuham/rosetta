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

// Serve 加载配置目录、在 listen 地址上接请求，直到 ctx 取消。配置目录热加载；listen、database、插件设置的 base_url
// 只在启动时读（令牌地址等插件选项每次从当前配置读）。后台给还没有模型清单的号自动补拉（catalog.Run）。
// ctx 取消时优雅关闭，最多等 30 秒。
//
// rosetta serve 里它跑在主进程（package master）起的工作进程里：监听的套接字由主进程给。
// 这时配置 compile 开着的话，源码变了就后台编新程序；编好、自检过了，请主进程用新程序起新工作进程（见 compile.go）。
// 新的就绪后主进程叫这个进程交班：回复带 Connection: close，空闲满 compile.drain 的连接才关，
// 等手上的请求和流完了（最多 compile.drain_timeout）返回 nil。主进程没了也这样交班退出。
// 不是工作进程时（测试）自己监听，不做后台编译。
func Serve(ctx context.Context, dir string, log *slog.Logger) error {
	g, err := New(dir, Options{Log: log})
	if err != nil {
		return err
	}
	defer func() { _ = g.Close() }()
	for _, err := range g.CheckCredentials() {
		log.Error("凭据不能用，这个账号的请求会失败；重新加号后不用重启", "err", err)
	}
	ln, mc, err := g.listen(log)
	if err != nil {
		return err
	}
	bctx, stopBuild := context.WithCancel(ctx)
	defer stopBuild()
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
	log.Info("rosetta 开始监听", "listen", ln.Addr().String(), "version", g.Loader.Status().Version, "worker", mc != nil,
		"source", g.compile.Status().Running)
	sv.drainc = make(chan struct{})
	if mc != nil {
		// 等 Serve 真的开始 Accept 了再报就绪。
		select {
		case <-al.first:
		case err := <-errc:
			return err
		}
		if err := sv.ready(bctx, mc); err != nil {
			return err
		}
	} else if g.Loader.Current().Compile.Enabled {
		log.Warn("不是主进程起的工作进程，不做后台编译（rosetta serve 才有主进程）")
	}
	return sv.loop(ctx, errc, mc, stopBuild)
}

// loop 接请求，直到 ctx 取消、Serve 出错、或主进程叫交班；中间把编好的新程序交给主进程换。
func (sv *serving) loop(ctx context.Context, errc chan error, mc *master.Conn, stopBuild func()) error {
	for {
		select {
		case err := <-errc:
			return err
		case <-ctx.Done():
			sctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			return sv.hs.Shutdown(sctx)
		case b := <-sv.g.compile.ready:
			sv.replace(mc, b)
		case b := <-sv.g.restart:
			sv.replace(mc, b)
		case <-sv.drainc:
			stopBuild()
			sv.drain(ctx)
			return nil
		}
	}
}

// replace 请主进程用 b 换掉这个工作进程；没换成时记下（后台编译的写进编译状态）。
func (sv *serving) replace(mc *master.Conn, b built) {
	sv.pending.Store(&b)
	if err := mc.Replace(b.tag, b.bin); err != nil {
		sv.pending.Store(nil)
		sv.handoffFailed(b, err)
	}
}

func (sv *serving) handoffFailed(b built, err error) {
	if b.restart {
		sv.log.Error("网页上要求的重启没成，接着用这个进程", "bin", b.bin, "err", err)
		return
	}
	sv.g.compile.handoffFailed(b.bin, err)
}

// listen 取监听的套接字：主进程起的工作进程用主进程给的（先自查程序和构建清单）；不是工作进程时（测试）自己监听。
func (g *Gateway) listen(log *slog.Logger) (net.Listener, *master.Conn, error) {
	ln, mc, err := master.Worker()
	if err != nil {
		return nil, nil, err
	}
	if mc != nil {
		// 自查：程序和它的构建清单对得上才接班（对不上就不报就绪，主进程按就绪前失败处理）。
		m, err := g.compile.selfCheck()
		if err != nil {
			_ = ln.Close()
			return nil, nil, err
		}
		if m != nil {
			log.Info("程序和构建清单对得上", "source", m.Source.Hash[:16], "go", m.Toolchain.Go, "built_at", m.BuiltAt)
		}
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
	drainc   chan struct{}         // 主进程叫交班时关
	pending  atomic.Pointer[built] // 请主进程换的那一份，等回话
}

// ready 向主进程报就绪，开始收主进程的消息、后台编译。
func (sv *serving) ready(ctx context.Context, mc *master.Conn) error {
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
	go sv.g.compile.run(ctx, 2*time.Second)
	sv.g.worker.Store(true)
	return nil
}

// drain 交班：回复带 Connection: close，空闲满 compile.drain 的连接才关，等手上的请求和流完了（最多 compile.drain_timeout）。
func (sv *serving) drain(ctx context.Context) {
	c := sv.g.Loader.Current().Compile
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
