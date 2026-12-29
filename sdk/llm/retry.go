package llm

import (
	"math"
	"strconv"
	"strings"
	"time"

	"rosetta/sdk/convert"
)

// RetryAfter 读 Retry-After 头：秒数或 HTTP 日期，算出还要等多久。没写、写错、是负数、超过 convert.MaxEject 时 ok 为假。
// 转换器的错误分类共用它（以前 anthropic、codex、antigravity 各写一份，11-26 并成一处）。
// 例子："30" → 30 秒；"Wed, 26 Nov 2026 10:00:30 GMT"、now 是 10:00:00 → 30 秒；日期已过 → 0。
func RetryAfter(v string, now time.Time) (time.Duration, bool) {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0, false
	}
	if f, err := strconv.ParseFloat(v, 64); err == nil {
		if f < 0 || f > convert.MaxEject.Seconds() {
			return 0, false
		}
		return time.Duration(f * float64(time.Second)), true
	}
	t, err := convert.ParseTime(v)
	if err != nil {
		return 0, false
	}
	d := max(t.Sub(now), 0)
	if d > convert.MaxEject {
		return 0, false
	}
	return d, true
}

// Wait 是 Retry-After 写成错误表事实的等待时长：没写或写错时 -1（预设用自己的默认值）。
func Wait(v string, now time.Time) time.Duration {
	if d, ok := RetryAfter(v, now); ok {
		return d
	}
	return -1
}

// ParseInstant 读 Unix 秒（可带小数）或 RFC 3339 的时刻，给上游错误体里的重置时刻用。
func ParseInstant(v string) (time.Time, bool) {
	v = strings.TrimSpace(v)
	if v == "" {
		return time.Time{}, false
	}
	if sec, ok := ParseNumber(v); ok {
		if sec <= 0 || sec > float64(math.MaxInt32)*4 {
			return time.Time{}, false
		}
		whole, frac := math.Modf(sec)
		return time.Unix(int64(whole), int64(frac*1e9)), true
	}
	t, err := time.Parse(time.RFC3339, v)
	return t, err == nil
}

// ParseNumber 读一个有限数字，给上游错误体里的秒数、百分比等用。
func ParseNumber(v string) (float64, bool) {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0, false
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}
