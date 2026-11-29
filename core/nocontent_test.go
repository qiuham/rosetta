package core

import (
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// TestNoContentRetriesOther：还没有可写出的内容时，连不上、首字节超时、空回复、流在可写出前断了，都换节点再试，
// 不摘除坏的节点；已经写给客户端的照旧不再试；Mode.Once 的不换节点。
func TestNoContentRetriesOther(t *testing.T) {
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }))
	defer good.Close()
	dead := func() string { // 连不上：监听过、又关了的地址
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		_ = ln.Close()
		return "http://" + ln.Addr().String()
	}()
	release := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer slow.Close()
	defer close(release) // 先放掉卡着的处理函数，再关服务
	empty := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer empty.Close()
	cut := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { // 回复头写了，内容没写完就断
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	}))
	defer cut.Close()
	for _, c := range []struct {
		name, bad string
	}{{"连不上", dead}, {"首字节超时", slow.URL}, {"空回复", empty.URL}, {"可写出前断了", cut.URL}} {
		t.Run(c.name, func(t *testing.T) {
			rep := &ejectLog{}
			ts := nodeServer(t, nodeUp{}, rep, Pool{Retry: RetryPolicy{MaxAttempts: 4}, Timeouts: Timeouts{FirstByte: 300 * time.Millisecond}},
				Node{ID: "bad", Endpoint: Endpoint{BaseURL: c.bad}}, Node{ID: "good", Endpoint: Endpoint{BaseURL: good.URL}})
			st, body := postX(t, ts.URL)
			rep.mu.Lock()
			defer rep.mu.Unlock()
			if st != 200 || body != "1\n" {
				t.Fatalf("要换到 good 成功：%d %q", st, body)
			}
			if len(rep.recs) != 1 || rep.recs[0].Attempts != 2 || rep.recs[0].Node != "good" {
				t.Fatalf("要试 2 次、最后在 good：%+v", rep.recs)
			}
			if len(rep.nodes) != 0 {
				t.Fatalf("不摘除：%v", rep.nodes)
			}
		})
	}
	t.Run("只试一次", func(t *testing.T) {
		rep := &ejectLog{}
		ts := nodeServer(t, nodeUp{once: true}, rep, Pool{Retry: RetryPolicy{MaxAttempts: 4}},
			Node{ID: "bad", Endpoint: Endpoint{BaseURL: dead}}, Node{ID: "good", Endpoint: Endpoint{BaseURL: good.URL}})
		if st, _ := postX(t, ts.URL); st != http.StatusBadGateway {
			t.Fatalf("Mode.Once 不换节点，要回 502：%d", st)
		}
	})
	t.Run("已写给客户端", func(t *testing.T) {
		half := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "100")
			_, _ = w.Write([]byte("part\n"))
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler)
		}))
		defer half.Close()
		rep := &ejectLog{}
		ts := nodeServer(t, nodeUp{}, rep, Pool{Retry: RetryPolicy{MaxAttempts: 4}},
			Node{ID: "bad", Endpoint: Endpoint{BaseURL: half.URL}}, Node{ID: "good", Endpoint: Endpoint{BaseURL: good.URL}})
		postX(t, ts.URL)
		time.Sleep(20 * time.Millisecond)
		rep.mu.Lock()
		defer rep.mu.Unlock()
		if len(rep.recs) != 1 || rep.recs[0].Attempts != 1 || rep.recs[0].Outcome != Truncated {
			t.Fatalf("写出以后断了：不再试，结局是截断：%+v", rep.recs)
		}
	})
}

// TestNoContentRecord：都空回复、最后回 502 时，请求记录写上最后一次尝试连上游的方式（sse）、失败原因（empty_body）、
// 收到的消息种类（没收到时为空）。11-29：查 502 要知道走的哪条路、为什么失败。
func TestNoContentRecord(t *testing.T) {
	sse := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
	}))
	defer sse.Close()
	rep := &ejectLog{}
	ts := nodeServer(t, nodeUp{}, rep, Pool{Retry: RetryPolicy{MaxAttempts: 2}},
		Node{ID: "a", Endpoint: Endpoint{BaseURL: sse.URL}}, Node{ID: "b", Endpoint: Endpoint{BaseURL: sse.URL}})
	if st, _ := postX(t, ts.URL); st != http.StatusBadGateway {
		t.Fatalf("要回 502：%d", st)
	}
	rep.mu.Lock()
	defer rep.mu.Unlock()
	if len(rep.recs) != 1 || rep.recs[0].UpstreamTransport != "sse" || rep.recs[0].Fail != "empty_body" || rep.recs[0].Events != "" {
		t.Fatalf("记录：%+v", rep.recs)
	}
}
