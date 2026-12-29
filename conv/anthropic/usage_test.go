package anthropic

import (
	"strconv"
	"strings"
	"testing"

	"rosetta/sdk/convert"
)

// 订阅号的用量窗口：5 小时、7 天两个窗口的 utilization（小数）、reset（Unix 秒）交成计量；写不成数的窗口跳过。
func TestUsageMeters(t *testing.T) {
	h := convert.Header{{Name: "anthropic-ratelimit-unified-5h-utilization", Value: "0.04"},
		{Name: "anthropic-ratelimit-unified-5h-reset", Value: "1795509000"}, {Name: "anthropic-ratelimit-unified-7d-utilization", Value: "x"}}
	var got []string
	for _, m := range usageMeters(h) {
		got = append(got, m.Name+"="+strconv.FormatInt(m.Value, 10))
	}
	if want := "anthropic.5h.minutes=300,anthropic.5h.used_permille=4000,anthropic.5h.reset_at=1795509000"; strings.Join(got, ",") != want {
		t.Fatalf("%v，要 %s", got, want)
	}
}
