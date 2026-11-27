package app

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"rosetta/config"
)

// 交班：停止接新连接；正在回的流回完；旧连接上新来的请求照接（回复带 Connection: close）；空闲满 idle 的连接才关。
func TestConnsDrain(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	cs := &conns{m: map[net.Conn]connState{}}
	var draining atomic.Bool
	hs := &http.Server{ConnState: cs.hook, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if draining.Load() {
			w.Header().Set("Connection", "close")
		}
		if r.URL.Path == "/slow" {
			w.WriteHeader(200)
			w.(http.Flusher).Flush()
			<-release
		}
		_, _ = io.WriteString(w, "ok")
	})}
	go func() { _ = hs.Serve(ln) }()
	defer hs.Close()
	url := "http://" + ln.Addr().String()
	slow := make(chan string, 1)
	go func() {
		resp, err := http.Get(url + "/slow")
		if err != nil {
			slow <- err.Error()
			return
		}
		b, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		slow <- string(b)
	}()
	// 一条空闲的长连接。
	idleCl := &http.Client{Transport: &http.Transport{}}
	if _, err := getAll(idleCl, url+"/"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)

	draining.Store(true)
	done := make(chan int, 1)
	t0 := time.Now()
	go func() { done <- cs.drain(ln, 300*time.Millisecond, 5*time.Second) }()
	time.Sleep(50 * time.Millisecond)
	if _, err := net.DialTimeout("tcp", ln.Addr().String(), 200*time.Millisecond); err == nil {
		t.Error("交班后还能连上（应该停止接新连接）")
	}
	// 空闲连接还没满 300 毫秒：复用它发请求，照接，回复带 Connection: close。
	resp, err := getAll(idleCl, url+"/")
	if err != nil {
		t.Fatalf("交班期间旧连接上的请求失败：%v", err)
	}
	if !resp.Close {
		t.Error("交班期间的回复应该带 Connection: close")
	}
	select {
	case n := <-done:
		t.Fatalf("流还没完就返回了：剩 %d", n)
	case <-time.After(400 * time.Millisecond):
	}
	close(release)
	if got := <-slow; got != "ok" {
		t.Fatalf("流被掐断：%q", got)
	}
	if n := <-done; n != 0 {
		t.Fatalf("还剩 %d 条连接", n)
	}
	if d := time.Since(t0); d > 3*time.Second {
		t.Fatalf("交班太久：%v", d)
	}
}

// getAll 发 GET，读完回复体、关掉。
func getAll(cl *http.Client, url string) (*http.Response, error) {
	resp, err := cl.Get(url)
	if err != nil {
		return nil, err
	}
	_, _ = io.ReadAll(resp.Body)
	return resp, resp.Body.Close()
}

// 源码快照：只进编译和测试要的文件（含 _test.go、testdata，不含 .git、node_modules、web、testdata/private）；
// 快照只读；哈希按内容算，内容不变哈希不变（改时间不算），改一个字节哈希就变；同一个哈希复用现成的快照。
func TestSnapshot(t *testing.T) {
	from, root := t.TempDir(), filepath.Join(t.TempDir(), "snap")
	t.Cleanup(func() { _ = removeTree(root) })
	write := func(p, s string) {
		_ = os.MkdirAll(filepath.Dir(filepath.Join(from, p)), 0o755)
		if err := os.WriteFile(filepath.Join(from, p), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module x\n")
	write("a/a.go", "package a\n")
	write("a/a_test.go", "package a\n")
	write("a/testdata/x.json", "{}")
	write("testdata/private/cap/secret.json", "{}")
	write(".git/HEAD", "x")
	write("web/node_modules/x.js", "x")
	write("admin/dist/app/index.html", "<p>")
	s1, err := snapshot(from, root, nil)
	if err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]bool{"go.mod": true, "a/a.go": true, "a/a_test.go": true, "a/testdata/x.json": true,
		"admin/dist/app/index.html": true, "testdata/private": false, ".git": false, "web": false} {
		_, err := os.Stat(filepath.Join(s1.Snapshot, p))
		if (err == nil) != want {
			t.Errorf("%s：在不在应该是 %v", p, want)
		}
	}
	if s1.Files != 5 {
		t.Errorf("文件数 %d，应为 5", s1.Files)
	}
	if err := os.WriteFile(filepath.Join(s1.Snapshot, "a/a.go"), []byte("x"), 0o644); err == nil {
		t.Error("快照里的文件应该只读")
	}
	if err := os.WriteFile(filepath.Join(s1.Snapshot, "new.go"), []byte("x"), 0o644); err == nil {
		t.Error("快照目录应该只读")
	}
}

// 快照的哈希按内容算：只改修改时刻哈希不变、复用现成的快照；改一个字节哈希就变；清理只留指定的。
func TestSnapshotHash(t *testing.T) {
	from, root := t.TempDir(), filepath.Join(t.TempDir(), "snap")
	t.Cleanup(func() { _ = removeTree(root) })
	write := func(p, s string) {
		_ = os.MkdirAll(filepath.Dir(filepath.Join(from, p)), 0o755)
		if err := os.WriteFile(filepath.Join(from, p), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module x\n")
	write("a/a.go", "package a\n")
	s1, err := snapshot(from, root, nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Add(time.Hour)
	_ = os.Chtimes(filepath.Join(from, "a/a.go"), now, now)
	s2, err := snapshot(from, root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if s2 != s1 {
		t.Errorf("内容没变，快照应该相同：%+v %+v", s1, s2)
	}
	write("a/a.go", "package a \n")
	s3, err := snapshot(from, root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if s3.Hash == s1.Hash {
		t.Error("改了内容，哈希应该变")
	}
	cleanSnaps(root, []string{s3.Hash})
	if _, err := os.Stat(s1.Snapshot); err == nil {
		t.Error("不留的快照应该删掉")
	}
	if _, err := os.Stat(s3.Snapshot); err != nil {
		t.Error("留着的快照不该删")
	}
	if es, _ := os.ReadDir(root); len(es) != 1 {
		t.Errorf("临时目录应该清掉：%d 项", len(es))
	}
	if _, err := snapshot(t.TempDir(), root, nil); err == nil || !strings.Contains(err.Error(), "go.mod") {
		t.Errorf("没有 go.mod 的目录应该报错：%v", err)
	}
}

// 快照和清理不碰别人的文件：源码目录一个字节都不改；工作区里别人放的文件、不是快照名字的目录都不删。
func TestSnapshotOnlyOwnFiles(t *testing.T) {
	from, work := t.TempDir(), t.TempDir()
	root := filepath.Join(work, "snap")
	_ = os.WriteFile(filepath.Join(from, "go.mod"), []byte("module x\n"), 0o644)
	_ = os.MkdirAll(filepath.Join(root, "notes"), 0o755)
	_ = os.WriteFile(filepath.Join(root, "notes", "a.txt"), []byte("别人的文件"), 0o644)
	before, _ := sourceSig(from)
	s, err := snapshot(from, root, nil)
	if err != nil {
		t.Fatal(err)
	}
	cleanSnaps(root, nil)
	if after, _ := sourceSig(from); after != before {
		t.Error("源码目录被改了")
	}
	if _, err := os.Stat(filepath.Join(root, "notes", "a.txt")); err != nil {
		t.Error("别人的文件被删了")
	}
	if _, err := os.Stat(s.Snapshot); err == nil {
		t.Error("快照应该被清掉")
	}
}

// buildFixture 建一个最小的 Go 源码目录（cmd/rosetta 收到 check 参数时退出 0）和编译配置。
func buildFixture(t *testing.T) (write func(p, s string), c config.Compile, b *builder) {
	t.Helper()
	if testing.Short() {
		t.Skip("要跑 go build")
	}
	src, work := t.TempDir(), t.TempDir()
	t.Cleanup(func() { _ = removeTree(work) })
	write = func(p, s string) {
		_ = os.MkdirAll(filepath.Dir(filepath.Join(src, p)), 0o755)
		if err := os.WriteFile(filepath.Join(src, p), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module x\n\ngo 1.26\n")
	write("go.sum", "")
	write("cmd/rosetta/main.go", "package main\n\nimport \"os\"\n\nfunc main() {\n\tif len(os.Args) > 1 && os.Args[1] == \"check\" {\n\t\tos.Exit(0)\n\t}\n\tos.Exit(1)\n}\n")
	write("cmd/rosetta/testdata/s.json", "{}")
	c = config.Compile{Enabled: true, Source: src, Go: "go", Work: work, Cache: filepath.Join(work, "gocache"), Jobs: 2, Baseline: "860a9eb"}
	return write, c, &builder{dir: t.TempDir(), log: slog.New(slog.DiscardHandler)}
}

// 从快照断网编一个最小程序：go vet、go build、自检（rosetta check）、构建清单记全 9.3 的项，程序哈希对得上。
func TestBuildFromSnapshot(t *testing.T) {
	_, c, b := buildFixture(t)
	snap, err := snapshot(c.Source, filepath.Join(c.Work, "snap"), nil)
	if err != nil {
		t.Fatal(err)
	}
	m, err := b.build(context.Background(), c, snap, nil)
	if err != nil {
		t.Fatal(err)
	}
	sum, _, _ := fileSHA256(m.Program.Path)
	if sum != m.Program.SHA256 || m.Source.Hash != snap.Hash || m.Deps.GoSum == "" || m.Toolchain.Go == "" ||
		m.Materials.Testdata == "" || m.Baseline != "860a9eb" || m.Defaults != "无" || len(m.Checks) != 3 {
		t.Fatalf("清单不全：%+v", m)
	}
	got, err := readManifest(m.Program.Path + ".json")
	if err != nil || got.Program.SHA256 != sum {
		t.Fatalf("读回清单：%v %+v", err, got)
	}
	for _, f := range []string{"GOPROXY=off", "GOFLAGS=-mod=readonly", "GOTOOLCHAIN=local", "CGO_ENABLED=0"} {
		if !slices.Contains(m.Flags, f) {
			t.Errorf("清单的构建参数缺 %s：%v", f, m.Flags)
		}
	}
}

// 编不过：报错，不留程序和清单。
func TestBuildFromSnapshotFails(t *testing.T) {
	write, c, b := buildFixture(t)
	write("cmd/rosetta/main.go", "package main\n\nfunc main() { x }\n")
	snap, err := snapshot(c.Source, filepath.Join(c.Work, "snap"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.build(context.Background(), c, snap, nil); err == nil {
		t.Fatal("编不过应该报错")
	}
	if ms, _ := filepath.Glob(filepath.Join(c.Work, "bin", "rosetta-*")); len(ms) > 0 {
		t.Errorf("编不过不该留程序：%v", ms)
	}
}

// 清理旧程序：正在跑的这个（按真实路径比，工作区写成相对路径也认得出）和主进程要留着退回用的都不删。
func TestCleanBinsKeepsSelf(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"rosetta-1", "rosetta-1.json", "rosetta-2", "rosetta-3", "rosetta-3.json", "other"} {
		if err := os.WriteFile(filepath.Join(dir, n), nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(dir)
	cleanBins(".", filepath.Join(dir, "rosetta-1"), []string{filepath.Join(dir, "rosetta-2")})
	for n, want := range map[string]bool{"rosetta-1": true, "rosetta-1.json": true, "rosetta-2": true, "rosetta-3": false,
		"rosetta-3.json": false, "other": true} {
		_, err := os.Stat(filepath.Join(dir, n))
		if (err == nil) != want {
			t.Errorf("%s：在不在应该是 %v", n, want)
		}
	}
}
