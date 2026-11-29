package master

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// 测试里的工作进程是测试程序自己（经软链接起，软链接的名字决定它怎么做）：
//
//	*early*：没报就绪就退出
//	别的：接请求，GET / 回自己的名字；/replace?tag=&bin= 请主进程换；/crash 崩溃；/info 回收到的 failed 和 BAD_BUILDS
func TestMain(m *testing.M) {
	if os.Getenv("MASTER_TEST_WORKER") == "1" && IsWorker() {
		fakeWorker()
		return
	}
	os.Exit(m.Run())
}

func fakeWorker() {
	name := filepath.Base(os.Args[0])
	if strings.Contains(name, "early") {
		os.Exit(1)
	}
	ln, c, err := Worker()
	if err != nil {
		os.Exit(2)
	}
	var mu sync.Mutex
	var failed []string
	hs := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/replace":
			_ = c.Replace(r.URL.Query().Get("tag"), r.URL.Query().Get("bin"))
		case "/crash":
			os.Exit(3)
		case "/stop": // 卡死：整个进程停住，心跳也停
			_ = syscall.Kill(os.Getpid(), syscall.SIGSTOP)
		case "/info":
			mu.Lock()
			_, _ = io.WriteString(w, strings.Join(failed, ";")+"|"+strings.Join(BadBuilds(), ","))
			mu.Unlock()
			return
		}
		_, _ = io.WriteString(w, name)
	})}
	go func() { _ = hs.Serve(ln) }()
	_ = c.Ready()
	c.Recv(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = hs.Shutdown(ctx)
	}, func(reason string) {
		mu.Lock()
		failed = append(failed, reason)
		mu.Unlock()
	})
	os.Exit(0)
}

// masterEnv 是一个跑着的主进程：工作进程是测试程序自己的软链接。
type masterEnv struct {
	t      *testing.T
	dir    string
	addr   string
	cl     *http.Client
	cancel context.CancelFunc
	done   chan error
}

// startMaster 建软链接 bins[0..]（第一个是主进程自己的程序），起主进程。
func startMaster(t *testing.T, o Options, bins ...string) (*masterEnv, []string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	e := &masterEnv{t: t, dir: t.TempDir(), cl: &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 2 * time.Second},
		done: make(chan error, 1)}
	var paths []string
	for _, n := range bins {
		p := filepath.Join(e.dir, n)
		if err := os.Symlink(exe, p); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, p)
	}
	t.Setenv("MASTER_TEST_WORKER", "1")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	e.addr = ln.Addr().String()
	_ = ln.Close()
	o.Listen, o.Bin, o.Args, o.ReadyWait = e.addr, paths[0], []string{"-test.run=^$"}, 5*time.Second
	ctx, cancel := context.WithCancel(context.Background())
	e.cancel = cancel
	go func() { e.done <- Run(ctx, o) }()
	return e, paths
}

func (e *masterEnv) get(path string) string {
	resp, err := e.cl.Get("http://" + e.addr + path)
	if err != nil {
		return "错误：" + err.Error()
	}
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	return string(b)
}

// wait 等到回答连续 5 次是 want（旧的退完）。
func (e *masterEnv) wait(want string) {
	e.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	n := 0
	for time.Now().Before(deadline) {
		if e.get("/") == want {
			if n++; n >= 5 {
				return
			}
		} else {
			n = 0
		}
		time.Sleep(20 * time.Millisecond)
	}
	e.t.Fatalf("等不到 %s，现在回 %s", want, e.get("/"))
}

// stop 取消主进程，等它退出，查监听已关。
func (e *masterEnv) stop() {
	e.t.Helper()
	e.cancel()
	select {
	case err := <-e.done:
		if err != nil {
			e.t.Fatal(err)
		}
	case <-time.After(15 * time.Second):
		e.t.Fatal("主进程没退出")
	}
	if _, err := net.DialTimeout("tcp", e.addr, 200*time.Millisecond); err == nil {
		e.t.Error("主进程退出后还能连上")
	}
}

func TestMasterReplaceAndFallback(t *testing.T) {
	e, p := startMaster(t, Options{}, "w-base", "w-v2", "w-early", "w-v3")
	v2, early, v3 := p[1], p[2], p[3]
	e.wait("w-base") // 启动就绪
	e.get("/replace?tag=b2&bin=" + v2)
	e.wait("w-v2") // 换

	e.get("/replace?tag=b-early&bin=" + early)
	time.Sleep(500 * time.Millisecond)
	if got := e.get("/"); got != "w-v2" {
		t.Fatalf("新工作进程没起来，应该还是旧的：%s", got)
	}
	if got := e.get("/info"); !strings.Contains(got, "新工作进程没起来") {
		t.Fatalf("旧的应该收到“没换成”：%s", got)
	}

	e.get("/replace?tag=b3&bin=" + v3)
	e.wait("w-v3")
	e.get("/crash") // 就绪后崩溃：退回上一份跑过的
	e.wait("w-v2")
	if got := e.get("/info"); !strings.HasSuffix(got, "|b3") {
		t.Fatalf("退回的工作进程应该知道 b3 崩溃过：%s", got)
	}
	e.get("/replace?tag=b3&bin=" + v3)
	time.Sleep(300 * time.Millisecond)
	if got := e.get("/info"); !strings.Contains(got, "崩溃过") {
		t.Fatalf("崩溃过的那一版不该再换：%s", got)
	}
	if got := e.get("/"); got != "w-v2" {
		t.Fatalf("还应该是 w-v2：%s", got)
	}

	e.get("/crash") // 上一份也崩：退回主进程自己的程序
	e.wait("w-base")
	e.stop()
}

// 工作进程卡死（心跳停了）：主进程退回上一份跑过的程序接班，再强杀卡住的进程。
func TestMasterHungWorker(t *testing.T) {
	e, p := startMaster(t, Options{HeartbeatTimeout: 1500 * time.Millisecond}, "w-base", "w-v2")
	e.wait("w-base")
	e.get("/replace?tag=b2&bin=" + p[1])
	e.wait("w-v2")
	go e.get("/stop") // 停住的进程不回这个请求
	t0 := time.Now()
	e.wait("w-base")
	if d := time.Since(t0); d < time.Second {
		t.Fatalf("心跳超时前就换了：%v", d)
	}
	if got := e.get("/info"); !strings.HasSuffix(got, "|b2") {
		t.Fatalf("接班的工作进程应该知道 b2 坏了：%s", got)
	}
	e.stop() // 卡住的没被强杀的话，主进程退不出来
}

// 第一个工作进程没起来：Run 报错返回。
func TestMasterFirstWorkerFails(t *testing.T) {
	exe, _ := os.Executable()
	p := filepath.Join(t.TempDir(), "w-early")
	if err := os.Symlink(exe, p); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MASTER_TEST_WORKER", "1")
	err := Run(context.Background(), Options{Listen: "127.0.0.1:0", Bin: p, Args: []string{"-test.run=^$"}, ReadyWait: 5 * time.Second})
	if err == nil || !strings.Contains(err.Error(), "没起来") {
		t.Fatalf("应该报没起来：%v", err)
	}
}

func TestListen(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "rosetta.yaml"), []byte("listen: 127.0.0.1:9\nplugin_settings: {}\n"), 0o600)
	if l, err := Listen(dir, "127.0.0.1:1"); err != nil || l != "127.0.0.1:9" {
		t.Fatalf("%q %v", l, err)
	}
	_ = os.WriteFile(filepath.Join(dir, "rosetta.yaml"), []byte("plugin_settings: {}\n"), 0o600)
	if l, err := Listen(dir, "127.0.0.1:1"); err != nil || l != "127.0.0.1:1" { // 没写 listen：用给的默认值
		t.Fatalf("%q %v", l, err)
	}
}

// 主进程自己的程序：Linux 上是 /proc/<pid>/exe（程序文件被网页上的一键更新换掉以后，退回的还是正在跑的这一份）。
func TestOwnProgram(t *testing.T) {
	p, err := ownProgram()
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "linux" && p != "/proc/"+strconv.Itoa(os.Getpid())+"/exe" {
		t.Fatalf("Linux 上要用 /proc/<pid>/exe：%s", p)
	}
}
