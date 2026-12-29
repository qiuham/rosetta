package codex

import (
	"strconv"
	"strings"

	"rosetta/sdk/convert"
	"rosetta/sdk/llm"
)

// 用量窗口交成计量的写法见 llm.AppendQuota。例子：{codex.primary.minutes 300}、{codex.primary.used_permille 42500}、
// {codex.primary.reset_at 1763600000}。

type usageHeaders struct{ name, percent, minutes, resetAt string }

// 实测（2026-11-19）：primary 是 5 小时或每周窗口；pro 号的 secondary 窗口长度是 0，表示没有这个窗口，不记。
var usageWindows = [...]usageHeaders{
	{"codex.primary", "X-Codex-Primary-Used-Percent", "X-Codex-Primary-Window-Minutes", "X-Codex-Primary-Reset-At"},
	{"codex.secondary", "X-Codex-Secondary-Used-Percent", "X-Codex-Secondary-Window-Minutes", "X-Codex-Secondary-Reset-At"},
}

// usageMeters 读 x-codex-primary-*、x-codex-secondary-* 两个窗口（照以前 executor/openai.Usage）。点数余额 x-codex-credits-* 不读（用户 11-27 定）。
// 已用百分比或窗口长度缺、写不成数、窗口长度不大于 0 的窗口跳过；reset-at 是 Unix 秒，缺了当作不知道。
// 计量按尝试、替换。
func usageMeters(h convert.Header) []convert.Meter {
	var out []convert.Meter
	for _, w := range usageWindows {
		pct, mins := first(h, w.percent), first(h, w.minutes)
		if pct == "" || mins == "" {
			continue
		}
		p, err := strconv.ParseFloat(pct, 64)
		if err != nil {
			continue
		}
		m, err := strconv.Atoi(mins)
		if err != nil || m <= 0 {
			continue
		}
		q := llm.QuotaWindow{Minutes: m, UsedPercent: p}
		if s := first(h, w.resetAt); s != "" {
			if sec, err := strconv.ParseInt(s, 10, 64); err == nil && sec > 0 {
				q.ResetAt = sec
			}
		}
		out = llm.AppendQuota(out, w.name, q)
	}
	return out
}

// first 是第一个同名头的值（以前按标准库的规范写法取第一个）。
func first(h convert.Header, k string) string {
	for _, f := range h {
		if strings.EqualFold(f.Name, k) {
			return f.Value
		}
	}
	return ""
}
