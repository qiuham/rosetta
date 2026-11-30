package core

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// logRec 记下核心的日志（只看 Log）。
type logRec struct {
	mu    sync.Mutex
	lines []string
}

func (r *logRec) Eject(string, uint64, time.Time, string) {}
func (r *logRec) Meter(string, uint64, []Meter)           {}
func (r *logRec) Record(Record)                           {}
func (r *logRec) Log(level int, msg string, kv ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lines = append(r.lines, fmt.Sprint(level, " ", msg, " ", kv))
}

// find 返回含 msg 的那几行。
func (r *logRec) find(msg string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, l := range r.lines {
		if strings.Contains(l, msg) {
			out = append(out, l)
		}
	}
	return out
}

// 上游 WebSocket 断开原因的日志（核心常开，查 502 用）：对方发关闭帧时记关闭码、原因、断在第几条消息；
// TCP 直接断时记读错误的种类；尝试失败时记每条消息顶层的 type（不是 JSON 的记 -）；读者说读完、核心自己关的不记。不记消息内容。
func TestWSEndLog(t *testing.T) {
	_, base := newWSUpstream(t, map[string]func(*WSConn, http.ResponseWriter, *http.Request) bool{
		"close": func(c *WSConn, _ http.ResponseWriter, _ *http.Request) bool {
			if c != nil {
				// 先等客户端的消息到（读协程收走）：不然关的时候接收缓冲区里还有没读的字节，对方收到 RST 而不是关闭帧
				// （偶发，main 上 200 次约 1 次）。
				time.Sleep(30 * time.Millisecond)
				_ = c.WriteMessage(WSText, []byte(`{"type":"response.created","text":"secret-content"}`))
				_ = c.WriteMessage(WSText, []byte("ev:2"))
				_ = c.CloseWith(1011, "server overloaded")
			}
			return true
		},
		"drop": func(c *WSConn, _ http.ResponseWriter, _ *http.Request) bool {
			if c != nil {
				_ = c.WriteMessage(WSText, []byte("ev:1"))
				time.Sleep(30 * time.Millisecond)
				_ = c.NetConn().Close()
			}
			return true
		},
		"ok": func(c *WSConn, _ http.ResponseWriter, _ *http.Request) bool {
			if c != nil {
				_ = c.WriteMessage(WSText, []byte("ev:1"))
				_ = c.WriteMessage(WSText, []byte("done"))
				time.Sleep(50 * time.Millisecond)
			}
			return true
		}})
	for _, c := range []struct {
		node string
		want []string // 日志里要有的
	}{
		{"close", []string{"上游 WebSocket 断了", "msgs 2", "kind close", "close_code 1011", "close_reason server overloaded", "status 502", "truncated true",
			"events response.created -"}},
		{"drop", []string{"上游 WebSocket 断了", "msgs 1", "kind eof", "truncated true"}},
		{"ok", nil},
	} {
		rec := &logRec{}
		s := New(Config[int, int]{Clients: map[string]Client[int, int]{"POST /x": lineEntry{}},
			Upstreams: map[string]Upstream[int, int]{"conv": wsTestUp{}}, Callers: anyCaller{}, Credentials: tokenCreds{}, Reporter: rec})
		snap := &Snapshot{Pools: []Pool{{Name: "p", Retry: RetryPolicy{MaxAttempts: 1}}}, Entries: entriesFor("POST /x"), Routes: []Route{{EntryPath: "POST /x", Pool: "p"}},
			Nodes: []Node{{ID: c.node, Pool: "p", Converter: "conv", Weight: 1, Endpoint: Endpoint{BaseURL: base}}}}
		if err := s.Apply(snap); err != nil {
			t.Fatal(err)
		}
		ts := httptest.NewServer(s.Handler())
		post(t, ts.URL+"/x")
		ts.Close()
		got := rec.find("上游 WebSocket 断了")
		if c.want == nil {
			if len(got) != 0 {
				t.Errorf("%s：读完以后核心自己关的不记：%v", c.node, got)
			}
			continue
		}
		if len(got) != 1 {
			t.Fatalf("%s：要一行断开日志：%v", c.node, rec.lines)
		}
		for _, w := range c.want {
			if !strings.Contains(got[0], w) {
				t.Errorf("%s：日志 %q 里没有 %q", c.node, got[0], w)
			}
		}
		t.Logf("%s：%s", c.node, got[0])
		if strings.Contains(got[0], "ev:") || strings.Contains(got[0], "secret") || strings.Contains(got[0], "Bearer") {
			t.Errorf("%s：日志里不许有消息内容、令牌：%q", c.node, got[0])
		}
	}
}
