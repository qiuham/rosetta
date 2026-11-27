package core

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// waitUp 是假上游转换器：非 2xx 时叫同一节点等 wait 再试（例：Retry-After）。
type waitUp struct {
	nodeUp
	wait time.Duration
}

func (u waitUp) Build(in Input[int], a *Attempt) (*OutRequest, UpstreamReader[int], error) {
	or, _, err := u.nodeUp.Build(in, a)
	return or, waitReader{wait: u.wait}, err
}

type waitReader struct {
	nodeReader
	wait time.Duration
}

func (r waitReader) Classify(e *ErrReply) Verdict {
	return Verdict{Signal: Signal{Then: RetrySame, Times: 1, Wait: r.wait, Reason: "retry_after"}, Failure: Failure{Status: e.Status, Message: "x"}}
}

// 叫等的时长超过单次等待上限：不在这个节点上干等，摘除它到那时、换节点；没超过的照旧同节点等了再试。
func TestLongWaitEjects(t *testing.T) {
	var bad atomic.Int32
	limited := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		bad.Add(1)
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer limited.Close()
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) }))
	defer good.Close()
	rep := &ejectLog{}
	start := time.Now()
	ts := nodeServer(t, waitUp{wait: time.Hour}, rep, Pool{Retry: RetryPolicy{MaxAttempts: 4, MaxWait: time.Second}},
		Node{ID: "bad", Endpoint: Endpoint{BaseURL: limited.URL}}, Node{ID: "good", Endpoint: Endpoint{BaseURL: good.URL}})
	if st, _ := postX(t, ts.URL); st != 200 {
		t.Fatalf("要换到 good：%d", st)
	}
	rep.mu.Lock()
	defer rep.mu.Unlock()
	if bad.Load() != 1 || len(rep.nodes) != 1 || rep.nodes[0] != "bad" || time.Since(start) > 900*time.Millisecond {
		t.Fatalf("bad 只发 1 次、摘除 bad、不等：发了 %d 次，摘除 %v，用了 %s", bad.Load(), rep.nodes, time.Since(start))
	}

	bad.Store(0)
	rep2 := &ejectLog{}
	ts2 := nodeServer(t, waitUp{wait: 10 * time.Millisecond}, rep2, Pool{Retry: RetryPolicy{MaxAttempts: 4, MaxWait: time.Second}},
		Node{ID: "bad", Endpoint: Endpoint{BaseURL: limited.URL}})
	if st, _ := postX(t, ts2.URL); st != http.StatusTooManyRequests || bad.Load() != 2 {
		t.Fatalf("短的等待照旧同节点再试一次：%d，发了 %d 次", st, bad.Load())
	}
}
