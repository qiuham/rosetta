package app

import (
	"io"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"time"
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
