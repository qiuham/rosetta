package catalog

import (
	"slices"
	"strconv"
	"strings"
)

// 推荐的模型名映射（暂定名）：加号时按号拉到的模型清单算一份，网页预填，用户可改可删（用户 11-26 定，照 sub2api 的体验）。
// 只给建议，不写进任何设置；规则和插件无关，只看清单里的名字。
//
// 出处：sub2api 的预设映射 frontend/src/composables/useModelWhitelist.ts 第 397 到 435 行（“Opus 5.5→High”：
// claude-opus-5-5 → claude-opus-5-5-high；“4 Argon→High”；“Haiku→Sonnet”：claude-haiku-* → sonnet），
// 和 backend/internal/domain/constants.go 第 112 到 191 行的 DefaultAntigravityModelMapping（claude-opus-4-6 →
// claude-opus-4-6-thinking，haiku → sonnet）。sub2api 是写死的表；这里按清单算同样的几条规则，清单变了建议跟着变。

// tiers 是档位后缀，越靠前档越高：同一个简称有几档时推荐最高的一档。
var tiers = []string{"-xhigh", "-high", "-thinking", "-medium", "-low"}

// fallbacks 是“清单里没有这一族就用那一族”：{没有的族, 顶上的族}。例：Antigravity 没有 haiku，claude-haiku-* 换成 sonnet。
var fallbacks = [][2]string{{"claude-haiku-", "claude-sonnet-"}}

// Suggest 按模型清单 models 推荐映射（客户端发的名字 → 清单里的名字）：
//  1. 简称 → 全名：清单里有带档位后缀的名字、而去掉后缀的简称不在清单里时，简称换成最高的一档。
//     例：清单有 claude-opus-5-5-high、claude-opus-5-5-low → claude-opus-5-5 → claude-opus-5-5-high。
//  2. 整族顶替：清单里一个 claude-haiku- 开头的都没有、有 claude-sonnet- 开头的，claude-haiku-* → 最新的 sonnet
//     （版本号按数比，同一版本取最高档）。
//
// 清单里已有的名字不给映射（原名发就行）。
func Suggest(models []string) map[string]string {
	have := map[string]bool{}
	for _, m := range models {
		have[m] = true
	}
	out := map[string]string{}
	rank := map[string]int{}
	for _, m := range models {
		base, r := split(m)
		if r < 0 || base == "" || have[base] {
			continue
		}
		if cur, ok := rank[base]; !ok || r < cur {
			out[base], rank[base] = m, r
		}
	}
	for _, f := range fallbacks {
		missing, alt := f[0], f[1]
		if slices.ContainsFunc(models, func(m string) bool { return strings.HasPrefix(m, missing) }) {
			continue
		}
		if best := newest(models, alt); best != "" {
			out[missing+"*"] = best
		}
	}
	return out
}

// split 去掉档位后缀：返回简称和档（tiers 里的下标）；没有档位后缀时档是 -1。
func split(m string) (string, int) {
	for i, s := range tiers {
		if base, ok := strings.CutSuffix(m, s); ok {
			return base, i
		}
	}
	return m, -1
}

// newest 是清单里 prefix 开头的名字里最新的（简称的版本号按数比），同一版本取最高档；没有时是空串。
func newest(models []string, prefix string) string {
	best := ""
	for _, m := range models {
		if !strings.HasPrefix(m, prefix) {
			continue
		}
		if best == "" {
			best = m
			continue
		}
		b1, r1 := split(m)
		b2, r2 := split(best)
		c := natural(b1, b2)
		if c > 0 || (c == 0 && rankOf(r1) < rankOf(r2)) {
			best = m
		}
	}
	return best
}

// rankOf 把档换成能比的数：没有档位后缀的排在 -high 后面、-thinking 前面（推断：不带后缀的是默认档）。
func rankOf(r int) int {
	if r < 0 {
		return 3 // 在 -high（2）和 -thinking（4）之间：同一版本有 -high 时选 -high
	}
	return r * 2
}

// natural 比两个名字：连续的数字按数比，别的按字符比。例：claude-sonnet-5-5 > claude-sonnet-4-6；gemini-3.10 > gemini-3.9。
func natural(a, b string) int {
	for a != "" && b != "" {
		da, db := digits(a), digits(b)
		if da > 0 && db > 0 {
			x, _ := strconv.Atoi(a[:da])
			y, _ := strconv.Atoi(b[:db])
			if x != y {
				return x - y
			}
			a, b = a[da:], b[db:]
			continue
		}
		if a[0] != b[0] {
			return int(a[0]) - int(b[0])
		}
		a, b = a[1:], b[1:]
	}
	return len(a) - len(b)
}

func digits(s string) int {
	n := 0
	for n < len(s) && s[n] >= '0' && s[n] <= '9' {
		n++
	}
	return n
}
