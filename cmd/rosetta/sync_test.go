package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rosetta/app"
	"rosetta/testsupport/fakecodex"
)

// rosetta sync：从配置读 listen、从 ROSETTA_KEY 读 key，调正在跑的 rosetta 的 POST /sync，打印每个号的清单。
func TestSyncCmd(t *testing.T) {
	fc := fakecodex.New(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	dir := t.TempDir()
	conf := fmt.Sprintf("listen: %s\ndatabase: data/rosetta.db\n"+
		"plugin_settings:\n  openai: {base_url: %q, token_url: %q}\n",
		addr, fc.URL+"/backend-api/codex", fc.URL+"/oauth/token")
	if err := os.WriteFile(filepath.Join(dir, "rosetta.yaml"), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	key := addKey(t, dir, "t")
	addAccount(t, dir, "cx01")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- app.Serve(ctx, dir, slog.New(slog.DiscardHandler)) }()
	t.Cleanup(func() { cancel(); <-done })
	for range 100 {
		if res, err := http.Get("http://" + addr + "/healthz"); err == nil {
			_ = res.Body.Close()
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	t.Setenv(keyEnv, "")
	if err := syncCmd([]string{dir}); err == nil || !strings.Contains(err.Error(), keyEnv) {
		t.Fatalf("没设 key 时应该报错：%v", err)
	}
	t.Setenv(keyEnv, key)
	out := capture(t, func() error { return syncCmd([]string{dir}) })
	for _, want := range []string{"插件 OpenAI：可用模型共 11 个", "账号 cx01：11 个模型",
		"gpt-6.1-sol", "codex-auto-review  hide", "0.98.0"} {
		if !strings.Contains(out, want) {
			t.Errorf("缺 %q：\n%s", want, out)
		}
	}
}

func TestDialAddr(t *testing.T) {
	for in, want := range map[string]string{":3000": "127.0.0.1:3000", "0.0.0.0:1": "127.0.0.1:1", "[::]:2": "[::1]:2", "10.0.0.5:3": "10.0.0.5:3"} {
		if got := dialAddr(in); got != want {
			t.Errorf("%s → %s，要 %s", in, got, want)
		}
	}
}
