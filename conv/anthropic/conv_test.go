package anthropic_test

import (
	"strings"
	"testing"

	"rosetta/conv/anthropic"
	"rosetta/sdk/errtab"
	"rosetta/sdk/format/claude"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/opt"
	"rosetta/sdk/plugin"
)

// build 用 Claude 入口（直通）跑一次 Build，返回请求头。
func build(t *testing.T, up plugin.Upstream[ir.Request, ir.Event], o any, client plugin.Header) plugin.Header {
	t.Helper()
	out, _, err := up.Build(plugin.Input[ir.Request]{Raw: &plugin.Req{Header: client, Body: []byte(`{}`)}},
		&plugin.Attempt{Opts: o, ClientFormat: "claude", Class: llm.ClassSummary})
	if err != nil {
		t.Fatal(err)
	}
	return out.Header
}

func values(h plugin.Header, name string) []string {
	var out []string
	for _, f := range h {
		if strings.EqualFold(f.Name, name) {
			out = append(out, f.Value)
		}
	}
	return out
}

// anthropic-sub 的 anthropic-beta：
//   - 客户端是 Claude Code（User-Agent claude-cli/…）时客户端的照转，主请求补回第一方的 beta（official.go firstPartyBetas）；
//     没有 oauth 值时插在 claude-code-20250219 后面，没有 claude-code 值时放第一个；
//   - 客户端不是 Claude Code 时照 claude -p 的那一串（选项 claude_code.betas）加主请求的第一方 beta，客户端要的别的排在后面；
//   - headers 选项删了它时只剩 oauth 值（以前 executor/anthropic 的 TestOAuthBuildHeaders）。
func TestOAuthBeta(t *testing.T) {
	sub := anthropic.SubDefaults()
	cc := func(beta string) plugin.Header {
		return plugin.Header{{Name: "User-Agent", Value: "claude-cli/2.1.331 (external, cli)"}, {Name: "Anthropic-Beta", Value: beta}}
	}
	// 空的请求体，类别是辅助请求（应用层认的）：按 Claude Code 的辅助请求补（prompt-caching-scope、inline-tools、advisor-tool，排在官方顺序里它前面
	// 最近的、已有的值后面；没有缓存标记，不补 extended-cache-ttl）
	for in, want := range map[string]string{
		"claude-code-20250219,context-1m-2025-08-07":       "claude-code-20250219,oauth-2025-04-20,prompt-caching-scope-2026-01-05,inline-tools-2026-09-15,advisor-tool-2026-03-01,context-1m-2025-08-07",
		"context-1m-2025-08-07":                            "oauth-2025-04-20,prompt-caching-scope-2026-01-05,inline-tools-2026-09-15,advisor-tool-2026-03-01,context-1m-2025-08-07",
		"oauth-2025-04-20,context-management-2025-06-27,x": "oauth-2025-04-20,context-management-2025-06-27,prompt-caching-scope-2026-01-05,inline-tools-2026-09-15,advisor-tool-2026-03-01,x",
	} {
		got := values(build(t, anthropic.Sub{}, &sub, cc(in)), "Anthropic-Beta")
		if len(got) != 1 || got[0] != want {
			t.Errorf("%s → %q，要 %s", in, got, want)
		}
	}
	got := values(build(t, anthropic.Sub{}, &sub, plugin.Header{{Name: "Anthropic-Beta", Value: "context-1m-2025-08-07"}}), "Anthropic-Beta")
	want := strings.Join(sub.ClaudeCode.Betas, ",")
	if len(got) != 1 || !strings.HasPrefix(got[0], want[:40]) || !strings.HasSuffix(got[0], ",context-1m-2025-08-07") ||
		!strings.Contains(got[0], "message-threads-2026-08-12") {
		t.Errorf("不是 Claude Code 的客户端：%q", got)
	}
	del := anthropic.SubDefaults()
	del.Headers = []opt.Header{{Name: "Anthropic-Beta", Delete: true}}
	if got := values(build(t, anthropic.Sub{}, &del, cc("x")), "Anthropic-Beta"); len(got) != 1 || got[0] != "oauth-2025-04-20" {
		t.Errorf("删了 anthropic-beta 时 %q", got)
	}
	key := anthropic.KeyDefaults()
	if got := values(build(t, anthropic.Key{}, &key, plugin.Header{{Name: "Anthropic-Beta", Value: "a"}, {Name: "Anthropic-Beta", Value: "b"}}), "Anthropic-Beta"); len(got) != 2 {
		t.Errorf("anthropic-key 照转两条 anthropic-beta、不补 oauth 值：%q", got)
	}
}

// 选项：固定头不许写进 headers、pass_headers；API key 的转换器不许用 credential_invalid。
func TestValidate(t *testing.T) {
	bad := []opt.Base{
		{Headers: []opt.Header{{Name: "authorization", Value: "x"}}},
		{Headers: []opt.Header{{Name: "Accept", Value: "x"}}},
		{PassHeaders: []string{"x-api-*"}},
		{PassHeaders: []string{"content-type"}},
	}
	for _, b := range bad {
		k := anthropic.KeyOptions{Options: claude.Options{Base: b}}
		s := anthropic.SubOptions{Base: b}
		c := claude.Options{Base: b}
		if k.Validate() == nil || s.Validate() == nil || c.Validate() == nil {
			t.Errorf("%+v 应该报错", b)
		}
	}
	// 都许用 credential_invalid（api key 号的凭据回“不刷新”，核心摘除、换号）；没登记的预设名都拒绝。claude.Options 是
	// SDK 里 claude 格式的通用上游的选项（插件 deepseek 用）。
	k, s, c := anthropic.KeyDefaults(), anthropic.SubDefaults(), claude.DefaultOptions()
	k.Errors, s.Errors, c.Errors = []errtab.Row{{Status: 401, Signal: "credential_invalid"}}, []errtab.Row{{Status: 401, Signal: "credential_invalid"}},
		[]errtab.Row{{Status: 401, Signal: "explode"}}
	if k.Validate() != nil || s.Validate() != nil || c.Validate() == nil {
		t.Error("错误表的预设")
	}
	ok := anthropic.SubDefaults()
	ok.Base = opt.Base{PassHeaders: []string{"x-trace-*"}, Headers: []opt.Header{{Name: "X-App", Value: "y"}}}
	if err := ok.Validate(); err != nil {
		t.Error(err)
	}
}

// Mode：Claude 入口和数 token 直通，Responses 入口转换。
func TestMode(t *testing.T) {
	for _, up := range []plugin.Upstream[ir.Request, ir.Event]{anthropic.Key{}, anthropic.Sub{}, claude.Upstream{}} {
		if m := up.Mode("", "claude", false); !m.RawRequest || !m.RawReply {
			t.Error("Claude 入口要直通")
		}
		if m := up.Mode(llm.OpCountTokens, "claude", false); !m.RawRequest || !m.RawReply {
			t.Error("数 token 要直通")
		}
		if m := up.Mode("", "responses", true); m.RawRequest || m.RawReply {
			t.Error("Responses 入口要转换")
		}
	}
}
