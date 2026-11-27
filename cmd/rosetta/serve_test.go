package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"rosetta/config"
	"rosetta/core/master"
)

// 测试程序被主进程当工作进程起的时候，照 rosetta 的 main 跑（os.Args[1:] 是 serve <配置目录>）。
func TestMain(m *testing.M) {
	if os.Getenv("ROSETTA_TEST_AS_MAIN") == "1" && master.IsWorker() {
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// rosetta serve 的主进程 + 真的工作进程（app.Serve）：工作进程在主进程的套接字上接请求、报就绪；
// 主进程收到取消，叫工作进程退出，等它退完。
func TestServeMasterWorker(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	dir := t.TempDir()
	conf := fmt.Sprintf("listen: %s\ndatabase: data/rosetta.db\nplugin_settings: {}\n", addr)
	if err := os.WriteFile(filepath.Join(dir, "rosetta.yaml"), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	exe, _ := os.Executable()
	t.Setenv("ROSETTA_TEST_AS_MAIN", "1")
	listen, err := master.Listen(dir, config.DefaultListen)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- master.Run(ctx, master.Options{Listen: listen, Bin: exe, Args: []string{"serve", dir}, ReadyWait: 30 * time.Second})
	}()
	ok := false
	for range 300 {
		if res, err := http.Get("http://" + addr + "/healthz"); err == nil {
			_ = res.Body.Close()
			ok = res.StatusCode == 200
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !ok {
		t.Fatal("工作进程没接上请求")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(40 * time.Second):
		t.Fatal("主进程没退出")
	}
}
