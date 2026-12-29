package anthropic

import (
	"testing"

	"rosetta/sdk/convert"
	"rosetta/sdk/jsonv"
	"rosetta/sdk/llm"
)

// 第一方 beta 规则：按请求类别、系统/思考参数、缓存标记筛；日期值在 YAML，代码按前缀匹配。
func TestFirstPartyBetaRules(t *testing.T) {
	o := SubDefaults()
	body := jsonv.MustParse(`{"system":[{"type":"text","text":"s"}],"thinking":{"type":"adaptive"}}`)
	has := func(xs []string, s string) bool { return contains(xs, s) }
	cases := []struct {
		name          string
		class         reqClass
		body          *jsonv.Node
		entry         string
		cached, count bool
		want, not     []string
	}{
		{"main", classMain, body, epSDK, true, false,
			[]string{"prompt-caching-scope-2026-01-05", "mid-conversation-system-clear-at-2026-08-21", "thinking-binding-controls-2026-08-01",
				"cache-diagnosis-2026-04-07", "message-threads-2026-08-12", "tool-provenance-2026-10-26",
				"inline-tools-2026-09-15", "advisor-tool-2026-03-01", "extended-cache-ttl-2025-04-11"},
			[]string{"server-side-fallback-2026-07-01", "claude-code-side-query-2026-09-29"}},
		{"followup", classFollowup, body, epSDK, false, false,
			[]string{"server-side-fallback-2026-07-01", "tool-provenance-2026-10-26", "message-threads-2026-08-12"},
			[]string{"extended-cache-ttl-2025-04-11", "claude-code-side-query-2026-09-29"}},
		{"title", classTitle, body, epSDK, false, false,
			[]string{"claude-code-side-query-2026-09-29", "tool-provenance-2026-10-26"},
			[]string{"server-side-fallback-2026-07-01", "message-threads-2026-08-12"}},
		{"summary", classSummary, body, epSDK, false, false,
			[]string{"tool-provenance-2026-10-26", "mid-conversation-system-clear-at-2026-08-21"},
			[]string{"message-threads-2026-08-12", "server-side-fallback-2026-07-01"}},
		{"quota", classQuota, nil, epSDK, false, false,
			[]string{"prompt-caching-scope-2026-01-05"},
			[]string{"tool-provenance-2026-10-26", "message-threads-2026-08-12", "inline-tools-2026-09-15"}},
		{"count", classMain, body, epSDK, true, true, nil, []string{"prompt-caching-scope-2026-01-05", "tool-provenance-2026-10-26"}},
		{"main-cli", classMain, body, epCLI, true, false,
			[]string{"prompt-caching-scope-2026-01-05", "message-threads-2026-08-12"},
			[]string{"tool-provenance-2026-10-26"}},
		{"main-unknown-entry", classMain, body, "", true, false, nil, []string{"tool-provenance-2026-10-26"}},
	}
	for _, c := range cases {
		b := &ccBuild{o: &o, a: &convert.Attempt{Class: llm.ClassMain}, class: c.class, body: c.body, cached: c.cached, billing: billingFields{entrypoint: c.entry}}
		got := b.firstPartyBetas(c.count)
		for _, x := range c.want {
			if !has(got, x) {
				t.Errorf("%s：少了 %s（%v）", c.name, x, got)
			}
		}
		for _, x := range c.not {
			if has(got, x) {
				t.Errorf("%s：不该有 %s（%v）", c.name, x, got)
			}
		}
	}
	if contains(o.ClaudeCode.FirstPartyBetas, "cyber-verification-status-2026-10-26") {
		t.Error("cyber-verification-status 是 API key 直连官方才有的，不应进订阅号的 first_party_betas")
	}
}
