package llm

import (
	"slices"
	"testing"

	"rosetta/sdk/convert"
)

// 额度窗口写成计量再认回来：名字照约定（<窗口>.minutes 等，Scope 接在 @ 后面），不知道的重置时刻不交；别的计量不管。
func TestQuotaMeters(t *testing.T) {
	ws := []QuotaWindow{{Minutes: 300, UsedPercent: 12.5, ResetAt: 1795003600},
		{Scope: "Gemini Models", Minutes: 10080, UsedPercent: 0.131, ResetAt: 1795600000},
		{Scope: "gemini-4-neon-high", UsedPercent: 0.005}}
	var ms []convert.Meter
	for i, w := range ws {
		ms = AppendQuota(ms, []string{"codex.primary", "google.gemini-weekly", "google.m"}[i], w)
	}
	ms = append(ms, convert.Meter{Name: "input_tokens", Value: 7})
	names := []string{}
	for _, m := range ms[:3] {
		names = append(names, m.Name)
	}
	if !slices.Equal(names, []string{"codex.primary.minutes", "codex.primary.used_permille", "codex.primary.reset_at"}) || ms[1].Value != 12500 {
		t.Fatalf("计量名：%+v", ms[:3])
	}
	if ms[3].Name != "google.gemini-weekly@Gemini Models.minutes" || ms[4].Value != 131 {
		t.Fatalf("Scope 接在 @ 后面：%+v", ms[3:5])
	}
	want := slices.Clone(ws)
	want[2].UsedPercent = 0.005 // 乘 1000 取整：0.005% 是 5
	if got := Quotas(ms); !slices.Equal(got, want) {
		t.Fatalf("认回来：%+v", got)
	}
	if got := Quotas([]convert.Meter{{Name: "input_tokens", Value: 1}}); got != nil {
		t.Fatalf("没有窗口：%+v", got)
	}
}
