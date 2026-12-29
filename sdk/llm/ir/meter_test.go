package ir

import (
	"fmt"
	"testing"

	"rosetta/sdk/convert"
	"rosetta/sdk/testkit/perfcap"
)

// 一批事件里取最后一个用量，交 4 个计量（PerRequest、替换）；没有用量时一个都不交。
func TestUsageMeters(t *testing.T) {
	a, b := Usage{Input: 1, CacheRead: 2, CacheWrite: 3, Output: 4}, Usage{Input: 10, CacheRead: 20, CacheWrite: 30, Output: 40}
	got := fmt.Sprint(UsageMeters(nil, []Event{{Kind: EvMessageStart}, {Kind: EvMessageDelta, Usage: &a}, {Kind: EvMessageStop, Usage: &b}}))
	want := fmt.Sprint([]convert.Meter{{Name: MeterInput, Value: 10, Scope: convert.PerRequest}, {Name: MeterCacheRead, Value: 20, Scope: convert.PerRequest},
		{Name: MeterCacheWrite, Value: 30, Scope: convert.PerRequest}, {Name: MeterOutput, Value: 40, Scope: convert.PerRequest}})
	if got != want {
		t.Fatalf("得到 %s\n要   %s", got, want)
	}
	if ms := UsageMeters(nil, []Event{{Kind: EvMessageDelta}}); ms != nil {
		t.Fatalf("没有用量时应不交：%v", ms)
	}
}

// 读 token 用量不多分配：Step.Meter（核心复用）有空间时 0 次分配。
func TestUsageMetersAllocs(t *testing.T) {
	if perfcap.Race {
		t.Skip("-race 下分配次数不准")
	}
	u := Usage{Input: 1, CacheRead: 2, CacheWrite: 3, Output: 4}
	evs := []Event{{Kind: EvBlockDelta}, {Kind: EvMessageDelta, Usage: &u}}
	buf := make([]convert.Meter, 0, 8)
	if n := testing.AllocsPerRun(100, func() { _ = UsageMeters(buf[:0], evs) }); n != 0 {
		t.Fatalf("交 token 计量分配 %.0f 次，要 0", n)
	}
	if n := testing.AllocsPerRun(100, func() { _ = UsageMeters(buf[:0], evs[:1]) }); n != 0 {
		t.Fatalf("没有用量时分配 %.0f 次，要 0", n)
	}
}
