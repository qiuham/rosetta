package core

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// TestWaitAllCooled：所有候选都在冷却、最早恢复在 max_wait_total 以内时等一次再挑；超过上限不等，直接回 429。
func TestWaitAllCooled(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) }))
	defer up.Close()

	until := time.Now().Add(150 * time.Millisecond)
	ts := nodeServer(t, nodeUp{}, &ejectLog{}, Pool{Retry: RetryPolicy{MaxAttempts: 1, MaxWaitTotal: time.Second}},
		Node{ID: "a", Endpoint: Endpoint{BaseURL: up.URL}, Ejections: []Ejection{{Until: until}}})
	start := time.Now()
	if st, body := postX(t, ts.URL); st != 200 || body != "1\n" {
		t.Fatalf("等冷却结束后应成功：%d %q", st, body)
	}
	if d := time.Since(start); d < 100*time.Millisecond {
		t.Fatalf("应该等冷却结束，只用了 %s", d)
	}

	ts2 := nodeServer(t, nodeUp{}, &ejectLog{}, Pool{Retry: RetryPolicy{MaxAttempts: 1, MaxWaitTotal: 50 * time.Millisecond}},
		Node{ID: "a", Endpoint: Endpoint{BaseURL: up.URL}, Ejections: []Ejection{{Until: time.Now().Add(time.Hour)}}})
	start = time.Now()
	if st, _ := postX(t, ts2.URL); st != http.StatusTooManyRequests {
		t.Fatalf("要等的超过上限应直接回 429：%d", st)
	}
	if d := time.Since(start); d > 500*time.Millisecond {
		t.Fatalf("超过上限不该等：用了 %s", d)
	}
}
