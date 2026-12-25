package catalog

import (
	"fmt"
	"testing"
)

// 推荐映射：简称 → 最高档；清单里已有的名字不给；没有 haiku 时 claude-haiku-* → 最新、最高档的 sonnet；有 haiku 时不给。
func TestSuggest(t *testing.T) {
	for _, c := range []struct {
		models []string
		want   string
	}{
		{[]string{"claude-opus-5-5-high", "claude-opus-5-5-low", "claude-sonnet-5-5-high", "gemini-4-neon-high"},
			"map[claude-haiku-*:claude-sonnet-5-5-high claude-opus-5-5:claude-opus-5-5-high claude-sonnet-5-5:claude-sonnet-5-5-high gemini-4-neon:gemini-4-neon-high]"},
		// -low 比 -medium 先出现也选 -medium；简称本身在清单里不给；-thinking 比没后缀的旧版本新时，按版本挑 sonnet
		{[]string{"claude-opus-4-6-low", "claude-opus-4-6-medium", "gemini-3-flash", "gemini-3-flash-high", "claude-sonnet-4-6", "claude-sonnet-5-5-low", "claude-sonnet-5-5"},
			"map[claude-haiku-*:claude-sonnet-5-5 claude-opus-4-6:claude-opus-4-6-medium]"},
		{[]string{"claude-haiku-4-5", "claude-sonnet-4-6-thinking"}, "map[claude-sonnet-4-6:claude-sonnet-4-6-thinking]"},
		{[]string{"gemini-4-hydrogen-xhigh", "gemini-4-hydrogen-medium"}, "map[gemini-4-hydrogen:gemini-4-hydrogen-xhigh]"},
		{nil, "map[]"},
	} {
		if got := fmt.Sprint(Suggest(c.models)); got != c.want {
			t.Errorf("%v：\n得到 %s\n要   %s", c.models, got, c.want)
		}
	}
}

// 版本号按数比。
func TestNatural(t *testing.T) {
	if natural("claude-sonnet-5-5", "claude-sonnet-4-6") <= 0 || natural("gemini-3.10", "gemini-3.9") <= 0 || natural("a-1", "a-1") != 0 {
		t.Fatal("natural 比错了")
	}
}
