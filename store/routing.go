package store

import (
	"errors"
	"fmt"
	"math"
	"path"
	"strings"
	"time"
)

// RoutingRule 是一条模型路由规则：按客户端请求的模型名匹配，按先后（Position 小的在前）首条匹配的启用规则生效。
// 例：{Pattern: "deepseek-*", Stages: [{[平台 deepseek 权重 3, 账号 mm01 权重 1]}, {[平台 bailian]}]}：先在 deepseek 和 mm01 里挑，
// 都用不了再用 bailian。
type RoutingRule struct {
	ID       int64
	Pattern  string // 模型名，或 path.Match 写法的通配（例 deepseek-*）；全部规则里唯一
	Enabled  bool
	Position int            // 规则的先后，小的先匹配
	Stages   []RoutingStage // 按先后用：前一阶段的目标都用不了才用后一阶段
	// Strategy、RebindOn 为空表示用全局默认（配置里的 routing）。
	Strategy string
	RebindOn string
	// OnExhausted 是各阶段都用不了时怎么办；存的时候空串写成 stop。
	OnExhausted string
	Note        string
	UpdatedAt   time.Time
}

// RoutingStage 是规则里的一个阶段：一组同样优先的目标，在里面怎么挑由策略定。
type RoutingStage struct {
	Targets []RoutingTarget `json:"targets"`
}

// RoutingTarget 是阶段里的一个目标：一个平台（它的全部账号）或一个账号。
type RoutingTarget struct {
	Type     string `json:"type"` // RoutingPlatform 或 RoutingAccount
	TargetID string `json:"target_id"`
	Weight   int    `json:"weight"` // 只有 weighted_round_robin 用；存的时候 0 写成 1，不能是负数
}

// 路由目标类型。
const (
	RoutingPlatform = "platform"
	RoutingAccount  = "account"
)

// 挑目标的策略（RoutingRule.Strategy）。
const (
	RoutingFillFirst          = "fill_first"           // 固定用第一个可用的
	RoutingRoundRobin         = "round_robin"          // 等权轮转
	RoutingWeightedRoundRobin = "weighted_round_robin" // 按权重平滑轮转
)

// 会话已经绑定账号时，哪种失败换号后改绑（RoutingRule.RebindOn）。
const (
	RoutingRebindAny   = "any"   // 换号成功就改绑
	RoutingRebindQuota = "quota" // 限流、额度、鉴权、模型缺失、停用才改绑
	RoutingRebindNever = "never" // 不换号
)

// 各阶段都用不了时怎么办（RoutingRule.OnExhausted）。
const (
	RoutingStop        = "stop"         // 报错
	RoutingFallbackAll = "fallback_all" // 再用规则没点到的其余账号
)

// CheckRoutingStrategy、CheckRoutingRebindOn 查策略、改绑的写法；空串不认（规则里空串表示用全局默认，由调用方先判断）。
func CheckRoutingStrategy(s string) error {
	return oneOf("选择策略", s, RoutingFillFirst, RoutingRoundRobin, RoutingWeightedRoundRobin)
}

// CheckRoutingRebindOn 见 CheckRoutingStrategy。
func CheckRoutingRebindOn(s string) error {
	return oneOf("会话改绑", s, RoutingRebindAny, RoutingRebindQuota, RoutingRebindNever)
}

func oneOf(what, s string, allowed ...string) error {
	for _, a := range allowed {
		if s == a {
			return nil
		}
	}
	return fmt.Errorf("%s %q 不认识，只能是 %s", what, s, strings.Join(allowed, "、"))
}

// Normalize 补默认值（OnExhausted、权重，去掉模式两头的空白），再查写法。SaveRoutingRule 存之前调；
// 目标在不在（平台、账号）由管理接口查：停用的规则允许悬空目标。
func (r *RoutingRule) Normalize() error {
	r.Pattern = strings.TrimSpace(r.Pattern)
	if r.Pattern == "" {
		return errors.New("路由规则要写模型匹配模式")
	}
	if _, err := path.Match(r.Pattern, ""); err != nil {
		return fmt.Errorf("模型匹配模式 %q 写错了：%w", r.Pattern, err)
	}
	if r.Strategy != "" {
		if err := CheckRoutingStrategy(r.Strategy); err != nil {
			return err
		}
	}
	if r.RebindOn != "" {
		if err := CheckRoutingRebindOn(r.RebindOn); err != nil {
			return err
		}
	}
	if r.OnExhausted == "" {
		r.OnExhausted = RoutingStop
	}
	if err := oneOf("耗尽处理", r.OnExhausted, RoutingStop, RoutingFallbackAll); err != nil {
		return err
	}
	if len(r.Stages) == 0 {
		return errors.New("路由规则至少要有一个阶段")
	}
	for i := range r.Stages {
		if err := r.Stages[i].normalize(); err != nil {
			return fmt.Errorf("路由阶段 %d：%w", i+1, err)
		}
	}
	return nil
}

func (s *RoutingStage) normalize() error {
	if len(s.Targets) == 0 {
		return errors.New("至少要有一个路由目标")
	}
	for i := range s.Targets {
		t := &s.Targets[i]
		if err := oneOf("路由目标类型", t.Type, RoutingPlatform, RoutingAccount); err != nil {
			return err
		}
		if t.TargetID == "" {
			return errors.New("路由目标要写平台或账号")
		}
		if t.Weight < 0 {
			return fmt.Errorf("路由目标 %s 的权重不能是负数：%d", t.TargetID, t.Weight)
		}
		if int64(t.Weight) > math.MaxUint32 {
			return fmt.Errorf("路由目标 %s 的权重超过上限 %d", t.TargetID, uint64(math.MaxUint32))
		}
		if t.Weight == 0 {
			t.Weight = 1
		}
	}
	return nil
}
