package anthropic

import (
	"net/http"
	"testing"
	"time"
)

// retryAfter：秒数、HTTP 日期、毫秒都认，夹在 5 秒到 5 分钟；没有头时 5 秒（照 CPA parseClaudeRetryAfter）。
func TestRetryAfter(t *testing.T) {
	now := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		h    http.Header
		want time.Duration
	}{
		{http.Header{}, 5 * time.Second},
		{http.Header{"Retry-After": {"30"}}, 30 * time.Second},
		{http.Header{"Retry-After": {"1"}}, 5 * time.Second},
		{http.Header{"Retry-After": {"3600"}}, 5 * time.Minute},
		{http.Header{"Retry-After": {now.Add(time.Minute).Format(http.TimeFormat)}}, time.Minute},
		{http.Header{"Retry-After-Ms": {"12000"}}, 12 * time.Second},
	} {
		if got := retryAfter(c.h, now, 5*time.Second, 5*time.Minute); got != c.want {
			t.Errorf("%v → %v，要 %v", c.h, got, c.want)
		}
	}
}
