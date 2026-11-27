package toolname

import (
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"rosetta/sdk/llm/ir"
)

// 工具名缩短：上游对工具名有长度上限时，格式包用这里的函数给超长的名字定短名（docs/host.md 9.3）。
// 和格式无关，几个上游格式包共用；上限由各格式包给。

// gatewayToolName 认出网关生成的长工具名：`[mcp_]<服务名>-<十六进制编号…>_<工具名>`。
// 例子：mcp_github-12345678-9abc-def0_add-issue-comment。照 CPA codex_claude_request.go。
var gatewayToolName = regexp.MustCompile(`^(?:mcp_)?([a-z][a-z0-9-]*?)-[0-9a-f]{6,}(?:-[0-9a-f]+)*_(.+)$`)

// ShortToolName 把一个超过 limit 字节的名字缩短到 limit 以内，不管撞名。规则照 CPA shortenNameIfNeeded：
//  1. mcp__<服务>__<工具> 先试 mcp__<工具>。
//  2. 还太长、而且像网关名，试 mcp__<服务词>_<工具>。
//  3. 都不行就截断。
func ShortToolName(name string, limit int) string {
	if len(name) <= limit {
		return name
	}
	if strings.HasPrefix(name, "mcp__") {
		if idx := strings.LastIndex(name, "__"); idx > 0 {
			rest := name[idx+2:]
			cand := "mcp__" + rest
			if len(cand) <= limit {
				return cand
			}
			if m := gatewayToolName.FindStringSubmatch(rest); m != nil {
				if readable := "mcp__" + m[1] + "_" + m[2]; len(readable) <= limit {
					return readable
				}
			}
			return Truncate(cand, limit)
		}
	}
	return Truncate(name, limit)
}

// Truncate 截到 n 个字节以内，不切断 UTF-8 字符。
func Truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for s != "" && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

// ShortToolNames 给请求里出现的全部工具名（工具表、历史里的 tool_use、tool_choice 指定的）定短名。
// 没有超过 limit 的名字时返回两个 nil（常见情况，不分配）。
// 返回 short：原名 → 短名（每个名字都有）；reverse：改过名的那些，短名 → 原名（写进 r.ToolNames）。
//
// 确定性：同样的名字表（同样的顺序）永远得到同样的短名，上游的前缀缓存才能命中。
// 不超长的名字先占位、保持原名；超长的按出现顺序缩短，撞名时加 _1、_2 区分。
// 和 CPA 的差异：CPA 按出现顺序边占位边缩短，一个短名可能抢走后面一个原样名字，那个原样名字反而被改名。
func ShortToolNames(r *ir.Request, limit int) (short, reverse map[string]string) {
	if !hasLongName(r, limit) {
		return nil, nil
	}
	names := toolNamesOf(r)
	used := map[string]bool{}
	short = map[string]string{}
	for _, n := range names {
		if len(n) <= limit {
			used[n] = true
			short[n] = n
		}
	}
	for _, n := range names {
		if _, done := short[n]; done {
			continue
		}
		cand := ShortToolName(n, limit)
		uniq := cand
		for i := 1; used[uniq]; i++ {
			suffix := "_" + strconv.Itoa(i)
			uniq = Truncate(cand, limit-len(suffix)) + suffix
		}
		used[uniq] = true
		short[n] = uniq
	}
	for orig, s := range short {
		if orig == s {
			continue
		}
		if reverse == nil {
			reverse = map[string]string{}
		}
		reverse[s] = orig
	}
	return short, reverse
}

// toolNamesOf 按固定顺序列出请求里出现的工具名：工具表、历史里的 tool_use、tool_choice 指定的。
func toolNamesOf(r *ir.Request) []string {
	var names []string
	for _, t := range r.Tools {
		if t.Name != "" {
			names = append(names, t.Name)
		}
	}
	for _, m := range r.Messages {
		for _, b := range m.Blocks {
			if b.Kind == ir.KindToolUse && b.ToolUse != nil && b.ToolUse.Name != "" {
				names = append(names, b.ToolUse.Name)
			}
		}
	}
	if r.ToolChoice.Name != "" {
		names = append(names, r.ToolChoice.Name)
	}
	return names
}

// hasLongName 报告请求里有没有超过 limit 的工具名。
func hasLongName(r *ir.Request, limit int) bool {
	for _, t := range r.Tools {
		if len(t.Name) > limit {
			return true
		}
	}
	for _, m := range r.Messages {
		for _, b := range m.Blocks {
			if b.Kind == ir.KindToolUse && b.ToolUse != nil && len(b.ToolUse.Name) > limit {
				return true
			}
		}
	}
	return len(r.ToolChoice.Name) > limit
}
