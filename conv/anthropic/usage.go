package anthropic

import (
	"strconv"

	"rosetta/sdk/convert"
	"rosetta/sdk/llm"
)

// 订阅号的用量窗口（回复头 anthropic-ratelimit-unified-*，样本 tui-unset/two-turn/009 等）：5 小时、7 天两个窗口，
// utilization 是 0–1 的小数，reset 是 Unix 秒。例：anthropic-ratelimit-unified-5h-utilization: 0.04。
// 交成计量的写法见 llm.AppendQuota。例：{anthropic.5h.minutes 300}、{anthropic.5h.used_permille 4000}、
// {anthropic.5h.reset_at 1795509000}。

// usageWindows 是两个窗口的计量名。
var usageWindows = [...]string{"anthropic.5h", "anthropic.7d"}

var usageHeaders = [...]struct {
	minutes      int64
	util, resetH string
}{
	{300, "anthropic-ratelimit-unified-5h-utilization", "anthropic-ratelimit-unified-5h-reset"},
	{10080, "anthropic-ratelimit-unified-7d-utilization", "anthropic-ratelimit-unified-7d-reset"},
}

// usageMeters 读两个窗口。utilization 缺或写不成数的窗口跳过；reset 缺了当作不知道。
func usageMeters(h convert.Header) []convert.Meter {
	var out []convert.Meter
	for i, w := range usageHeaders {
		u, err := strconv.ParseFloat(h.Get(w.util), 64)
		if h.Get(w.util) == "" || err != nil {
			continue
		}
		q := llm.QuotaWindow{Minutes: int(w.minutes), UsedPercent: u * 100}
		if sec, err := strconv.ParseInt(h.Get(w.resetH), 10, 64); err == nil && sec > 0 {
			q.ResetAt = sec
		}
		out = llm.AppendQuota(out, usageWindows[i], q)
	}
	return out
}
