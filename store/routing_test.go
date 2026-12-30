package store

import (
	"strings"
	"testing"
)

// Normalize 查写法：每种写错都说清楚错在哪。
func TestRoutingRuleNormalize(t *testing.T) {
	for want, edit := range map[string]func(*RoutingRule){
		"":         func(*RoutingRule) {},
		"要写模型匹配模式": func(r *RoutingRule) { r.Pattern = "  " },
		"写错了":      func(r *RoutingRule) { r.Pattern = "a[" },
		"选择策略":     func(r *RoutingRule) { r.Strategy = "random" },
		"会话改绑":     func(r *RoutingRule) { r.RebindOn = "x" },
		"耗尽处理":     func(r *RoutingRule) { r.OnExhausted = "x" },
		"至少要有一个阶段": func(r *RoutingRule) { r.Stages = nil },
		"路由阶段 2：至少要有一个路由目标": func(r *RoutingRule) { r.Stages = append(r.Stages, RoutingStage{}) },
		"路由目标类型":            func(r *RoutingRule) { r.Stages[0].Targets[0].Type = "group" },
		"路由目标要写":            func(r *RoutingRule) { r.Stages[0].Targets[0].TargetID = "" },
		"不能是负数":             func(r *RoutingRule) { r.Stages[0].Targets[0].Weight = -1 },
	} {
		r := RoutingRule{Pattern: "m-*", Stages: []RoutingStage{{Targets: []RoutingTarget{{Type: RoutingPlatform, TargetID: "openai"}}}}}
		edit(&r)
		err := r.Normalize()
		if (want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), want)) {
			t.Errorf("%v，要“%s”", err, want)
		}
	}
	for _, f := range []func(string) error{CheckRoutingStrategy, CheckRoutingRebindOn} {
		if f("") == nil {
			t.Error("空串不是有效的写法")
		}
	}
}
