package admin

import "rosetta/store"

// latencyBody 是一组成功请求的耗时统计（毫秒）。samples 是样本数；没有样本时 avg、p50、p95 都是 null。
type latencyBody struct {
	Avg     *float64 `json:"avg"`
	P50     *int64   `json:"p50"`
	P95     *int64   `json:"p95"`
	Samples int      `json:"samples"`
}

// performanceBody 是一组请求的性能：首字耗时、总耗时（只算成功请求）和首字后输出速度。
// 速度是 1000 × 输出 token 合计 ÷（耗时 - 首字）合计，只算成功、输出至少 2 个、有首字且首字后至少 50ms 的请求；没有样本时 null。
type performanceBody struct {
	TTFTMS     latencyBody `json:"ttft_ms"`
	DurationMS latencyBody `json:"duration_ms"`
	AvgTPS     *float64    `json:"avg_tps"`
}

func newLatencyBody(s store.LatencyStats) latencyBody {
	return latencyBody{Avg: s.AvgMS, P50: s.P50MS, P95: s.P95MS, Samples: s.Samples}
}

func newPerformanceBody(m *store.RequestMetrics) performanceBody {
	if m == nil {
		return performanceBody{}
	}
	return performanceBody{TTFTMS: newLatencyBody(m.TTFT), DurationMS: newLatencyBody(m.Duration), AvgTPS: m.TPSAvg}
}
