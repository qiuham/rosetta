package llm_test

import (
	"testing"

	"rosetta/sdk/convert"
	"rosetta/sdk/llm"
)

// 套餐写成计量再认回来一样；空名字不写；几个取最后一个；别的计量不干扰。
func TestPlanMeters(t *testing.T) {
	ms := []convert.Meter{{Name: "input_tokens", Value: 9}, {Name: "plan@", Value: 1}}
	if _, ok := llm.PlanOf(ms); ok {
		t.Fatal("没有套餐")
	}
	if got := llm.AppendPlan(ms, ""); len(got) != len(ms) {
		t.Fatal("空名字不写")
	}
	ms = llm.AppendPlan(llm.AppendPlan(ms, "Max 5x"), "Max 20x")
	if name, ok := llm.PlanOf(ms); !ok || name != "Max 20x" {
		t.Fatalf("套餐：%q %v", name, ok)
	}
}

// 套餐名表：按先后查，第一个查到的算；不分大小写、去首尾空白；都查不到是空串。
func TestPlanName(t *testing.T) {
	tab := map[string]string{"prolite": "Pro 5x", "claude_team": "Team", "Claude_Team.Premium": "Team 6.25x"}
	for _, c := range []struct {
		keys []string
		want string
	}{
		{[]string{"prolite"}, "Pro 5x"},
		{[]string{" ProLite "}, "Pro 5x"},
		{[]string{"claude_team.premium", "claude_team"}, "Team 6.25x"},
		{[]string{"claude_team.standard", "claude_team"}, "Team"},
		{[]string{"", "nope"}, ""},
		{nil, ""},
	} {
		if got := llm.PlanName(tab, c.keys...); got != c.want {
			t.Errorf("%q：%q，要 %q", c.keys, got, c.want)
		}
	}
}
