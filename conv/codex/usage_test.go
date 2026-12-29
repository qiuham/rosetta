package codex

import (
	"slices"
	"testing"
	"time"

	"rosetta/sdk/convert"
	"rosetta/sdk/llm"
	"rosetta/sdk/testkit/perfcap"
)

// 查额度的回复（合成的，形状照样本 side/*-wham_usage.resp.body 和 CPA 的 CodexAdditionalRateLimit）：primary 有 reset_at；
// secondary 只有 reset_after_seconds（按 now 算）；窗口长度 0 的跳过；additional_rate_limits 每一项管 limit_name 的模型；
// 写不成 JSON 时一个也不交。
func TestWhamMeters(t *testing.T) {
	now := time.Unix(1795000000, 0)
	b := []byte(`{"plan_type":"plus","rate_limit":{"allowed":true,` +
		`"primary_window":{"used_percent":12.5,"limit_window_seconds":18000,"reset_after_seconds":100,"reset_at":1795003600},` +
		`"secondary_window":{"used_percent":40,"limit_window_seconds":604800,"reset_after_seconds":7200}},` +
		`"additional_rate_limits":[{"limit_name":"GPT-6 Spark","metered_feature":"codex_spark","rate_limit":{` +
		`"primary_window":{"used_percent":3,"limit_window_seconds":18000,"reset_at":1795001000},"secondary_window":{"used_percent":1,"limit_window_seconds":0}}}]}`)
	got := llm.Quotas(whamMeters(nil, b, now))
	want := []llm.QuotaWindow{{Minutes: 300, UsedPercent: 12.5, ResetAt: 1795003600}, {Minutes: 10080, UsedPercent: 40, ResetAt: 1795007200},
		{Scope: "GPT-6 Spark", Minutes: 300, UsedPercent: 3, ResetAt: 1795001000}}
	if !slices.Equal(got, want) {
		t.Fatalf("窗口：%+v", got)
	}
	if ms := whamMeters(nil, []byte(`{"rate_limit":`), now); ms != nil {
		t.Fatalf("写坏的回复不交窗口：%+v", ms)
	}
	if ms := whamMeters(nil, []byte(`{"rate_limit":{"primary_window":null,"secondary_window":null}}`), now); ms != nil {
		t.Fatalf("没有窗口：%+v", ms)
	}
}

// 用量：读 primary、secondary 两个窗口；窗口长度是 0（pro 号的 secondary）、缺头、写不成数的窗口跳过。
// 从以前 executor/openai 的 TestUsage 搬来。
func TestUsageMeters(t *testing.T) {
	h := convert.Header{
		{Name: "x-codex-primary-used-percent", Value: "12.5"},
		{Name: "x-codex-primary-window-minutes", Value: "300"},
		{Name: "x-codex-primary-reset-at", Value: "1763600000"},
		{Name: "x-codex-secondary-used-percent", Value: "40"},
		{Name: "x-codex-secondary-window-minutes", Value: "10080"},
	}
	want := []convert.Meter{
		{Name: "codex.primary.minutes", Value: 300}, {Name: "codex.primary.used_permille", Value: 12500},
		{Name: "codex.primary.reset_at", Value: 1763600000},
		{Name: "codex.secondary.minutes", Value: 10080}, {Name: "codex.secondary.used_permille", Value: 40000},
	}
	if got := usageMeters(h); !slices.Equal(got, want) {
		t.Fatalf("用量：%+v", got)
	}
	h[4].Value = "0"   // secondary 窗口长度 0
	h[0].Value = "abc" // primary 百分比写不成数
	if got := usageMeters(h); len(got) != 0 {
		t.Fatalf("窗口长度 0、百分比写不成数的应跳过：%+v", got)
	}
	if got := usageMeters(convert.Header{{Name: "Content-Type", Value: "text/event-stream"}}); got != nil {
		t.Fatalf("没有用量头时应返回空：%+v", got)
	}
}

// 没有用量头时不分配。
func TestUsageMetersAllocs(t *testing.T) {
	if perfcap.Race {
		t.Skip("-race 下分配次数不准")
	}
	empty := convert.Header{{Name: "Content-Type", Value: "text/event-stream"}}
	if n := testing.AllocsPerRun(100, func() { _ = usageMeters(empty) }); n != 0 {
		t.Fatalf("没有用量头时分配 %.0f 次，要 0", n)
	}
}
