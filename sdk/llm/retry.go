package llm

import (
	"strconv"
	"strings"
	"time"

	"rosetta/sdk/plugin"
)

// RetryAfter 读 Retry-After 头：秒数或 HTTP 日期，算出还要等多久。没写、写错、是负数、超过 plugin.MaxEject 时 ok 为假。
// 转换器的错误分类共用它（以前 anthropic、codex、antigravity 各写一份，11-26 并成一处）。
// 例子："30" → 30 秒；"Wed, 26 Nov 2026 10:00:30 GMT"、now 是 10:00:00 → 30 秒；日期已过 → 0。
func RetryAfter(v string, now time.Time) (time.Duration, bool) {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0, false
	}
	if f, err := strconv.ParseFloat(v, 64); err == nil {
		if f < 0 || f > plugin.MaxEject.Seconds() {
			return 0, false
		}
		return time.Duration(f * float64(time.Second)), true
	}
	t, err := plugin.ParseTime(v)
	if err != nil {
		return 0, false
	}
	return max(t.Sub(now), 0), true
}
