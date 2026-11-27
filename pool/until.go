package pool

import (
	"math"
	"strconv"
	"strings"
	"time"
)

// Spec 是 error 规则里 cooldown 操作的时刻参数（docs/host.md 5.4）。
// Until、Seconds 是模板求值后的字符串，可能为空或不是数字。
// 例子：上游 429 回 {"error":{"resets_at":1763600000,"resets_in_seconds":3600}}，
// 规则写 until: '${get("error.resets_at")}'、seconds: '${get("error.resets_in_seconds")}'、for: 1h。
type Spec struct {
	Until   string        // Unix 秒（整数或小数），或 RFC 3339 时刻
	Seconds string        // 从现在起多少秒
	For     time.Duration // 固定时长
	Min     time.Duration // 不短于它；0 表示不限
	Max     time.Duration // 不长于它；0 表示不限
}

// Until 按 Spec 算冷却到哪个时刻。
//
// 取值顺序：Until → Seconds → For，取第一个有效的。
// 有效指能解析，并且算出的时刻晚于现在。
// 然后按 Min、Max 截，最后不超过 MaxCooldown（8 天）。
// 三项都无效时返回 false，表示不冷却。
//
// 例子：现在 10:00:00，Until 是 10:30:00 的 Unix 秒，Max 是 10 分钟，结果是 10:10:00。
func (p *Pool) Until(s Spec) (time.Time, bool) {
	return untilAt(p.now(), s)
}

func untilAt(now time.Time, s Spec) (time.Time, bool) {
	d, ok := pickDuration(now, s)
	if !ok {
		return time.Time{}, false
	}
	if s.Min > 0 && d < s.Min {
		d = s.Min
	}
	if s.Max > 0 && d > s.Max {
		d = s.Max
	}
	d = min(d, MaxCooldown)
	return now.Add(d), true
}

// pickDuration 按 Until → Seconds → For 取第一个有效的时长。
func pickDuration(now time.Time, s Spec) (time.Duration, bool) {
	if t, ok := parseInstant(s.Until); ok && t.After(now) {
		return t.Sub(now), true
	}
	if sec, ok := parseNumber(s.Seconds); ok && sec > 0 {
		return secondsToDuration(sec), true
	}
	if s.For > 0 {
		return s.For, true
	}
	return 0, false
}

// parseInstant 解析 Unix 秒或 RFC 3339 时刻。
func parseInstant(v string) (time.Time, bool) {
	v = strings.TrimSpace(v)
	if v == "" {
		return time.Time{}, false
	}
	if sec, ok := parseNumber(v); ok {
		if sec <= 0 || sec > float64(math.MaxInt32)*4 {
			return time.Time{}, false
		}
		whole, frac := math.Modf(sec)
		return time.Unix(int64(whole), int64(frac*1e9)), true
	}
	t, err := time.Parse(time.RFC3339, v)
	return t, err == nil
}

// parseNumber 解析十进制数。空串、NaN、无穷大都算无效。
func parseNumber(v string) (float64, bool) {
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

// secondsToDuration 把秒数转成时长。超过 MaxCooldown 的直接给 MaxCooldown，避免溢出。
func secondsToDuration(sec float64) time.Duration {
	if sec >= MaxCooldown.Seconds() {
		return MaxCooldown
	}
	return time.Duration(sec * float64(time.Second))
}
