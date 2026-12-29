package llm

import (
	"slices"
	"strings"
	"time"

	"rosetta/sdk/convert"
)

// 选项结构可选实现的小能力接口：业务包按接口认，不看是哪家的转换器。

// AutoProbe 是会在对话前自动补发额度探测（ClassQuotaProbe）的。
type AutoProbe interface {
	// AutoProbeInterval 是离上一次探测多久以后再补；不大于 0 表示不自动探测。
	AutoProbeInterval() time.Duration
}

// RouteKeyExpander 是上游把思考档位写在模型名里、而某个客户端把两样分开发的（例：Antigravity CLI 发 gemini-4-neon 加 high，
// 上游的模型叫 gemini-4-neon-high）。
type RouteKeyExpander interface {
	// RouteClient 是这样发的客户端；别的客户端的请求不展开。
	RouteClient() string
	// RouteTarget 是模型 model 在档位 effort 的完整名；没有这个模型或档位时 ok 为假。
	RouteTarget(model, effort string) (target string, ok bool)
}

// effortTiers 是思考档位，从高到低（同 ir.Effort）。
var effortTiers = []string{"max", "xhigh", "high", "medium", "low", "minimal"}

// SplitEffort 只识别与展开顺序相同的档位，避免模型目录与路由各维护一份。
func SplitEffort(model string) (base, effort string, ok bool) {
	i := strings.LastIndexByte(model, '-')
	if i <= 0 || !slices.Contains(effortTiers, model[i+1:]) {
		return "", "", false
	}
	return model[:i], model[i+1:], true
}

// RouteKeys 是客户端 client 的请求的候选路由键，按先后试：请求的档位的完整名 → 客户端写的模型名 → 别的档位的完整名
// （从高到低；档位是 none 时从低到高）。没有要展开的就只有客户端写的模型名。
// opts 是各个号的选项，按加号的先后给（结果才固定）；调用方只传能展开的号。
func RouteKeys(client string, info convert.ClientInfo, opts []RouteKeyExpander) []string {
	var xs []RouteKeyExpander
	for _, x := range opts {
		if client != "" && x.RouteClient() == client {
			xs = append(xs, x)
		}
	}
	var keys []string
	add := func(k string) {
		if !slices.Contains(keys, k) {
			keys = append(keys, k)
		}
	}
	expand := func(effort string) {
		for _, x := range xs {
			if t, ok := x.RouteTarget(info.Model, effort); ok {
				add(t)
			}
		}
	}
	effort := strings.ToLower(strings.TrimSpace(info.Effort))
	off := effort == "none"
	if effort != "" && !off {
		expand(effort)
	}
	add(info.Model)
	tiers := slices.Clone(effortTiers)
	if off {
		slices.Reverse(tiers)
	}
	for _, t := range tiers {
		expand(t)
	}
	return keys
}

// AcceptsExpanded 防止同一规则内其他号的档位展开绕过本号的原名映射或排除项。
func (s *ModelScope) AcceptsExpanded(x RouteKeyExpander, name, key string) bool {
	if name == key {
		return true
	}
	if matchAny(s.c.ExcludeModels, name) {
		return false
	}
	if x == nil {
		return s.c.MapModel(name) == name
	}
	for _, effort := range effortTiers {
		if target, ok := x.RouteTarget(name, effort); ok && target == key {
			return true
		}
	}
	return false
}
