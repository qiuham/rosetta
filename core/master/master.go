// Package master 是 rosetta serve 的主进程（照 Nginx 的 master + worker）：
//
//   - 主进程很小、常驻：持有监听的套接字，自己不接请求；起工作进程，把套接字交给它，盯着它。
//   - 工作进程（同一个程序，环境变量 ROSETTA_LISTEN_FD 告诉它是工作进程）在这个套接字上接请求。
//   - 工作进程编好新程序后，请主进程换：主进程用新程序起新工作进程，它报就绪后，叫旧工作进程交班
//     （旧的自己按 compile.drain 关空闲连接、等手上的请求和流完了退出）。
//   - 新工作进程没报就绪就退出了（或 1 分钟内没报）：杀掉它，旧的接着干，告诉旧的“没换成”。
//   - 工作进程就绪后崩溃：用上一份跑过的程序重起（退回）；崩溃的那一版记下来，告诉以后的工作进程别再编它。
//   - 工作进程卡死（自己报 hung，或心跳停了超过 HeartbeatTimeout）：先强杀它，再和崩溃一样退回。不能先起接班的再杀：
//     卡住的进程可能正拿着数据库的写锁（SQLite），接班的开库会等不到锁、起不来（实测）。
//     交班中的旧工作进程心跳停了，也直接强杀（它手上的请求本来就要断）。
//
// 主进程不认识上游、模板、配置的别的部分：只读 rosetta.yaml 的 listen。换程序时工作进程给的
// “构建标识”对主进程是一串不透明的文字，只用来告诉以后的工作进程哪一版崩溃过。
package master

import (
	"bufio"
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"go.yaml.in/yaml/v3"
)

// 主进程和工作进程之间的约定（环境变量）。
const (
	EnvListenFD = "ROSETTA_LISTEN_FD"  // 监听的套接字（工作进程里的文件描述符）；有这个变量就是工作进程
	EnvMasterFD = "ROSETTA_MASTER_FD"  // 和主进程说话的套接字
	EnvKeepBins = "ROSETTA_KEEP_BINS"  // 主进程可能退回去用的程序（路径，用 os.PathListSeparator 分开）：清理编译工作区时别删
	EnvBadBuild = "ROSETTA_BAD_BUILDS" // 就绪后崩溃过的构建标识（逗号分开）：别再编、别再换
)

// 控制套接字上一行一条消息：
//
//	工作进程 → 主进程：ready；replace <构建标识> <程序路径>；alive（心跳，报就绪后每秒一条）；
//	                  hung <原因>（自己发现卡死了：例如一个请求在转换器里超过 5 秒）
//	主进程 → 工作进程：drain（交班退出）；failed <原因>（没换成）
const (
	msgReady   = "ready"
	msgReplace = "replace"
	msgAlive   = "alive"
	msgHung    = "hung"
	msgDrain   = "drain"
	msgFailed  = "failed"
)

// heartbeatEvery 是工作进程发心跳的间隔。
const heartbeatEvery = time.Second

// Options 是 Run 的选项。
type Options struct {
	Listen    string        // 监听地址
	Bin       string        // 第一个工作进程用的程序；空时用主进程自己的程序（ownProgram）
	Args      []string      // 工作进程的命令行参数（不含程序名）
	Log       *slog.Logger  // nil 时不写日志
	ReadyWait time.Duration // 新工作进程最多等多久报就绪，默认 1 分钟
	// HeartbeatTimeout：报了就绪的工作进程心跳停了这么久，算卡死，默认 10 秒。
	HeartbeatTimeout time.Duration
}

// Listen 读配置目录 rosetta.yaml 的 listen（主进程只认这一个键）；没写时返回 def。
func Listen(dir, def string) (string, error) {
	b, err := os.ReadFile(filepath.Join(dir, "rosetta.yaml"))
	if err != nil {
		return "", err
	}
	var c struct {
		Listen string `yaml:"listen"`
	}
	if err := yaml.Unmarshal(b, &c); err != nil {
		return "", fmt.Errorf("rosetta.yaml：%w", err)
	}
	if c.Listen == "" {
		return def, nil
	}
	return c.Listen, nil
}

// build 是一份可以起工作进程的程序。
type build struct {
	bin, tag string // tag 是工作进程给的构建标识；第一份（主进程自己的程序）是空
}

type worker struct {
	b       build
	cmd     *exec.Cmd
	conn    net.Conn
	ready   bool
	drain   bool // 已叫它交班
	restart bool // 是崩溃后退回起的
	hung    bool // 心跳停了，已强杀
	t0      time.Time
	beat    time.Time // 最近一次心跳（只在主进程的 loop 里读写）
}

type event struct {
	w    *worker
	kind string // ready、replace、alive、exit、timeout
	tag  string
	bin  string
	err  error
}

type master struct {
	o      Options
	log    *slog.Logger
	lf     *os.File // 监听套接字的文件（交给每个工作进程）
	events chan event
	done   chan struct{} // Run 返回后关：别的协程不再往 events 发
	chain  []build       // 跑过的程序，最后一个是当前的；第一个（主进程自己的程序）永远留着
	bad    []string
	live   map[*worker]bool
	cur    *worker // 在接请求的工作进程
	cand   *worker // 在起、还没报就绪的工作进程
	fails  int     // 连续崩溃次数（退避用）
}

// Run 监听 o.Listen、起工作进程，直到 ctx 取消：这时叫全部工作进程退出（SIGTERM），等它们退完返回 nil。
// 第一个工作进程没起来返回错误。
func Run(ctx context.Context, o Options) error {
	if o.Bin == "" {
		exe, err := ownProgram()
		if err != nil {
			return err
		}
		o.Bin = exe
	}
	if o.ReadyWait <= 0 {
		o.ReadyWait = time.Minute
	}
	if o.HeartbeatTimeout <= 0 {
		o.HeartbeatTimeout = 10 * time.Second
	}
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	ln, err := net.Listen("tcp", o.Listen)
	if err != nil {
		return err
	}
	defer func() { _ = ln.Close() }()
	lf, err := ln.(*net.TCPListener).File()
	if err != nil {
		return err
	}
	defer func() { _ = lf.Close() }()
	m := &master{o: o, log: o.Log, lf: lf, events: make(chan event, 16), done: make(chan struct{}), chain: []build{{bin: o.Bin}}, live: map[*worker]bool{}}
	defer close(m.done)
	m.log.Info("主进程开始监听", "listen", ln.Addr().String(), "bin", o.Bin)
	w, err := m.start(build{bin: o.Bin}, false)
	if err != nil {
		return err
	}
	m.cand = w
	return m.loop(ctx)
}

// ownProgram 是主进程自己的程序。Linux 上用 /proc/<pid>/exe：程序文件被换掉（网页上一键更新，selfupdate）以后，
// 它还指着主进程正在跑的那一份，新程序崩溃时退回的还是旧的。别的系统用 os.Executable。
func ownProgram() (string, error) {
	if runtime.GOOS == "linux" {
		p := "/proc/" + strconv.Itoa(os.Getpid()) + "/exe"
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	return os.Executable()
}

func (m *master) loop(ctx context.Context) error {
	tick := time.NewTicker(m.o.HeartbeatTimeout / 4)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return m.shutdown()
		case <-tick.C:
			if err := m.checkBeats(); err != nil {
				_ = m.shutdown()
				return err
			}
		case e := <-m.events:
			if err := m.handle(e); err != nil {
				_ = m.shutdown()
				return err
			}
		}
	}
}

func (m *master) handle(e event) error {
	w := e.w
	switch e.kind {
	case msgAlive:
		w.beat = time.Now()
	case msgReady:
		if w == m.cand {
			m.ready(w)
		}
	case msgReplace:
		m.replace(w, e.tag, e.bin)
	case msgHung:
		if w.ready {
			return m.hang(w, "工作进程报卡死："+e.tag)
		}
	case "timeout":
		if w != m.cand || w.ready {
			return nil
		}
		_ = w.cmd.Process.Kill() // 之后的 exit 不再算它
		return m.notReady(w, fmt.Errorf("%v 内没报就绪", m.o.ReadyWait))
	case "exit":
		return m.exited(w, e.err)
	}
	return nil
}

// ready 是新工作进程报了就绪：它接班，旧的交班。
func (m *master) ready(w *worker) {
	w.ready, m.cand, w.beat = true, nil, time.Now()
	old := m.cur
	m.cur = w
	if m.chain[len(m.chain)-1] != w.b {
		m.chain = append(m.chain, w.b)
		if len(m.chain) > 3 { // 主进程自己的程序 + 上一份 + 当前的
			m.chain = append(m.chain[:1], m.chain[len(m.chain)-2:]...)
		}
	}
	if old == nil {
		m.log.Info("工作进程已就绪", "worker_pid", w.cmd.Process.Pid, "bin", w.b.bin, "restart", w.restart)
		return
	}
	old.drain = true
	old.send(msgDrain)
	m.log.Info("新工作进程已就绪，旧的交班", "worker_pid", w.cmd.Process.Pid, "old_worker_pid", old.cmd.Process.Pid, "bin", w.b.bin,
		"start", time.Since(w.t0).Round(time.Millisecond))
}

// replace 是在接请求的工作进程请主进程用程序 bin（构建标识 tag）换掉它。
func (m *master) replace(w *worker, tag, bin string) {
	if w != m.cur || w.drain {
		return
	}
	if m.cand != nil {
		w.send(msgFailed + " 正在起另一个工作进程")
		return
	}
	if contains(m.bad, tag) {
		w.send(msgFailed + " 这一版的工作进程就绪后崩溃过")
		return
	}
	m.log.Info("换工作进程", "bin", bin, "build", tag)
	nw, err := m.start(build{bin: bin, tag: tag}, false)
	if err != nil {
		w.send(msgFailed + " 起不来：" + oneLine(err.Error()))
		return
	}
	m.cand = nw
}

// exited 是一个工作进程退出了。
func (m *master) exited(w *worker, err error) error {
	delete(m.live, w)
	switch {
	case w.hung:
		m.log.Info("卡住的工作进程已退出", "worker_pid", w.cmd.Process.Pid, "err", err)
	case w == m.cand:
		return m.notReady(w, fmt.Errorf("没报就绪就退出了：%v", err))
	case w == m.cur && !w.drain:
		return m.crashed(w, err)
	default:
		m.log.Info("工作进程退出", "worker_pid", w.cmd.Process.Pid, "err", err)
	}
	return nil
}

// checkBeats 查心跳：心跳停了的工作进程按卡死处理。
func (m *master) checkBeats() error {
	now := time.Now()
	for w := range m.live {
		if !w.ready || w.hung || now.Sub(w.beat) < m.o.HeartbeatTimeout {
			continue
		}
		if err := m.hang(w, fmt.Sprintf("心跳停了 %v", now.Sub(w.beat).Round(time.Millisecond))); err != nil {
			return err
		}
	}
	return nil
}

// hang 处理卡死的工作进程：先强杀；在接请求的那个按崩溃退回上一份跑过的程序，交班中的不用退回。
func (m *master) hang(w *worker, why string) error {
	if w.hung {
		return nil
	}
	w.hung = true
	_ = w.cmd.Process.Kill()
	if w != m.cur {
		m.log.Error("交班中的工作进程卡死，强杀", "worker_pid", w.cmd.Process.Pid, "why", why)
		return nil
	}
	m.cur = nil
	m.log.Error("工作进程卡死，强杀，退回上一份跑过的程序", "worker_pid", w.cmd.Process.Pid, "bin", w.b.bin, "why", why)
	m.drop(w.b)
	if m.cand != nil {
		m.cand.restart = true
		return nil
	}
	return m.startTop()
}

// notReady 是新工作进程没起来：换程序的，旧的接着干；退回起的，再往前退。
func (m *master) notReady(w *worker, err error) error {
	m.cand = nil
	if m.cur == nil && len(m.chain) == 1 && !w.restart {
		return fmt.Errorf("工作进程没起来：%w", err) // 刚启动
	}
	if !w.restart {
		m.log.Error("新工作进程没起来，旧的接着干", "bin", w.b.bin, "err", err)
		if m.cur != nil {
			m.cur.send(msgFailed + " 新工作进程没起来：" + oneLine(err.Error()))
		}
		return nil
	}
	m.log.Error("退回的工作进程也没起来", "bin", w.b.bin, "err", err)
	m.drop(w.b)
	return m.startTop()
}

// crashed 是在接请求的工作进程崩溃了：退回上一份跑过的程序。
func (m *master) crashed(w *worker, err error) error {
	m.cur = nil
	m.log.Error("工作进程崩溃，退回上一份跑过的程序", "worker_pid", w.cmd.Process.Pid, "bin", w.b.bin, "err", err,
		"ran", time.Since(w.t0).Round(time.Millisecond))
	if time.Since(w.t0) > time.Minute {
		m.fails = 0
	}
	m.drop(w.b)
	if m.cand != nil { // 正好在换：等它就绪接手；它也没起来时再退回
		m.cand.restart = true
		return nil
	}
	return m.startTop()
}

// drop 把坏的那一份 b 记下来（以后的工作进程别再编它），从跑过的程序里去掉（主进程自己的程序除外）。
func (m *master) drop(b build) {
	if b.tag != "" && !contains(m.bad, b.tag) {
		m.bad = append(m.bad, b.tag)
	}
	if n := len(m.chain); n > 1 && m.chain[n-1] == b {
		m.chain = m.chain[:n-1]
	}
}

// startTop 用跑过的程序里最后一份起工作进程（退回）。
func (m *master) startTop() error {
	next := m.chain[len(m.chain)-1]
	// 连续崩溃时退避：0、1、2、4 … 最多 30 秒。期间连接在监听队列里等着。
	if m.fails > 0 {
		d := min(time.Second<<(m.fails-1), 30*time.Second)
		m.log.Warn("连续崩溃，等一会再起", "wait", d, "fails", m.fails)
		time.Sleep(d)
	}
	m.fails++
	nw, err := m.start(next, true)
	if err != nil {
		return fmt.Errorf("退回的工作进程起不来：%w", err)
	}
	m.cand = nw
	return nil
}

// start 起一个工作进程：fd 3 是监听的套接字，fd 4 是和主进程说话的套接字。
func (m *master) start(b build, restart bool) (*worker, error) {
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		return nil, err
	}
	mine, theirs := os.NewFile(uintptr(fds[0]), "master"), os.NewFile(uintptr(fds[1]), "worker")
	defer func() { _ = theirs.Close() }()
	conn, err := net.FileConn(mine)
	_ = mine.Close()
	if err != nil {
		return nil, err
	}
	var keep []string
	for _, c := range m.chain {
		keep = append(keep, c.bin)
	}
	cmd := exec.Command(b.bin, m.o.Args...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	cmd.ExtraFiles = []*os.File{m.lf, theirs}
	cmd.Env = append(os.Environ(), EnvListenFD+"=3", EnvMasterFD+"=4",
		EnvKeepBins+"="+strings.Join(keep, string(os.PathListSeparator)), EnvBadBuild+"="+strings.Join(m.bad, ","))
	if err := cmd.Start(); err != nil {
		_ = conn.Close()
		return nil, err
	}
	w := &worker{b: b, cmd: cmd, conn: conn, restart: restart, t0: time.Now()}
	m.live[w] = true
	m.log.Info("起工作进程", "worker_pid", cmd.Process.Pid, "bin", b.bin, "restart", restart)
	go func() {
		sc := bufio.NewScanner(conn)
		for sc.Scan() {
			f := strings.SplitN(sc.Text(), " ", 3)
			switch {
			case f[0] == msgAlive:
				m.post(event{w: w, kind: msgAlive})
			case f[0] == msgReady:
				m.post(event{w: w, kind: msgReady})
			case f[0] == msgReplace && len(f) == 3:
				m.post(event{w: w, kind: msgReplace, tag: f[1], bin: f[2]})
			case f[0] == msgHung:
				m.post(event{w: w, kind: msgHung, tag: strings.Join(f[1:], " ")})
			}
		}
	}()
	go func() {
		err := cmd.Wait()
		_ = conn.Close()
		m.post(event{w: w, kind: "exit", err: err})
	}()
	time.AfterFunc(m.o.ReadyWait, func() { m.post(event{w: w, kind: "timeout"}) })
	return w, nil
}

func (m *master) post(e event) {
	select {
	case m.events <- e:
	case <-m.done:
	}
}

func (w *worker) send(msg string) {
	_ = w.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	_, _ = w.conn.Write([]byte(msg + "\n"))
}

// shutdown 叫全部工作进程退出（SIGTERM：它们按自己的做法优雅关，最多 30 秒），等退完；60 秒还没退的杀掉。
func (m *master) shutdown() error {
	for w := range m.live {
		_ = w.cmd.Process.Signal(syscall.SIGTERM)
	}
	kill := time.After(60 * time.Second)
	for len(m.live) > 0 {
		select {
		case e := <-m.events:
			if e.kind == "exit" {
				delete(m.live, e.w)
			}
		case <-kill:
			for w := range m.live {
				m.log.Warn("工作进程 60 秒没退，杀掉", "worker_pid", w.cmd.Process.Pid)
				_ = w.cmd.Process.Kill()
			}
			kill = nil
		}
	}
	m.log.Info("工作进程都退了，主进程退出")
	return nil
}

func contains(s []string, x string) bool {
	for _, v := range s {
		if v == x {
			return true
		}
	}
	return false
}

func oneLine(s string) string { return strings.ReplaceAll(s, "\n", " ") }

// ---- 工作进程这一边 ----

// IsWorker 报这个进程是不是主进程起的工作进程。
func IsWorker() bool { return os.Getenv(EnvListenFD) != "" }

// Conn 是工作进程和主进程之间的控制套接字。
type Conn struct {
	c    net.Conn
	mu   sync.Mutex // 心跳和别的消息从不同协程写
	beat sync.Once
}

// Worker 取主进程交来的监听套接字和控制套接字。不是工作进程时都返回 nil。
func Worker() (net.Listener, *Conn, error) {
	lv, mv := os.Getenv(EnvListenFD), os.Getenv(EnvMasterFD)
	if lv == "" {
		return nil, nil, nil
	}
	_ = os.Unsetenv(EnvListenFD)
	_ = os.Unsetenv(EnvMasterFD)
	file := func(v, name string) (*os.File, error) {
		fd, err := strconv.Atoi(v)
		if err != nil {
			return nil, fmt.Errorf("%s=%q 不是文件描述符", name, v)
		}
		return os.NewFile(uintptr(fd), name), nil
	}
	lf, err := file(lv, EnvListenFD)
	if err != nil {
		return nil, nil, err
	}
	ln, err := net.FileListener(lf)
	_ = lf.Close()
	if err != nil {
		return nil, nil, err
	}
	mf, err := file(mv, EnvMasterFD)
	if err != nil {
		_ = ln.Close()
		return nil, nil, err
	}
	c, err := net.FileConn(mf)
	_ = mf.Close()
	if err != nil {
		_ = ln.Close()
		return nil, nil, err
	}
	return ln, &Conn{c: c}, nil
}

// KeepBins 是主进程可能退回去用的程序（清理编译工作区时别删）。
func KeepBins() []string { return filepath.SplitList(os.Getenv(EnvKeepBins)) }

// BadBuilds 是就绪后崩溃过的构建标识。
func BadBuilds() []string {
	if v := os.Getenv(EnvBadBuild); v != "" {
		return strings.Split(v, ",")
	}
	return nil
}

func (c *Conn) write(s string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, err := c.c.Write([]byte(s + "\n"))
	return err
}

// Ready 告诉主进程：已经在接请求了。之后每秒发一条心跳，直到控制套接字断了。
func (c *Conn) Ready() error {
	if err := c.write(msgReady); err != nil {
		return err
	}
	c.beat.Do(func() {
		go func() {
			t := time.NewTicker(heartbeatEvery)
			defer t.Stop()
			for range t.C {
				if c.write(msgAlive) != nil {
					return
				}
			}
		}()
	})
	return nil
}

// Replace 请主进程用程序 bin 起新工作进程换掉这个；tag 是构建标识（不能有空格）。
func (c *Conn) Replace(tag, bin string) error {
	if strings.ContainsAny(tag, " \n") || strings.Contains(bin, "\n") {
		return fmt.Errorf("构建标识 %q 或程序路径 %q 不能带空格、换行", tag, bin)
	}
	return c.write(msgReplace + " " + tag + " " + bin)
}

// Hung 告诉主进程：这个工作进程卡死了（例如一个请求在转换器里超过 5 秒）。主进程强杀它，退回上一份跑过的程序。
func (c *Conn) Hung(reason string) error {
	return c.write(msgHung + " " + oneLine(reason))
}

// Recv 读主进程的消息，直到套接字关了（主进程没了）；读到 drain 调 drain，读到 failed 调 failed(原因)。
// 主进程没了也调 drain：交班退出，不留没人管的工作进程。
func (c *Conn) Recv(drain func(), failed func(reason string)) {
	sc := bufio.NewScanner(c.c)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == msgDrain:
			drain()
			return
		case strings.HasPrefix(line, msgFailed+" "):
			failed(strings.TrimPrefix(line, msgFailed+" "))
		}
	}
	drain()
}
