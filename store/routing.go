package store

import "time"

// RoutingRule 是一条模型路由规则：按客户端请求的模型名匹配，展开成有序的层（Tier）和层里的账号。
// Pattern 是模型名精确值或 path.Match 风格的通配（例 deepseek-*）；* 是默认规则。
// Strategy 目前只支持 round_robin；FallbackRest 为真时，规则里的目标都用不了会继续用链外剩下的账号。
type RoutingRule struct {
	ID           int64
	Pattern      string
	Enabled      bool
	Strategy     string
	FallbackRest bool
	SortOrder    int
	Note         string
	UpdatedAt    time.Time
	Targets      []RoutingTarget
}

// RoutingTarget 是路由规则某一层里的一个目标：平台（platform）或单个账号（account）。Tier 小的层先用，同层按权重轮流。
type RoutingTarget struct {
	Tier     int
	Seq      int
	Type     string // platform 或 account
	TargetID string
	Weight   int
}

// 路由目标类型。
const (
	RoutingPlatform = "platform"
	RoutingAccount  = "account"
)
