package anthropic

import (
	"strings"
	"testing"
	"time"

	"rosetta/sdk/convert"
	"rosetta/sdk/jsonv"
)

// 加了 advisor 工具就要带 advisor-tool-2026-03-01 beta：客户端没发时补（11-24 真实验证：用 key 登录的 Claude Code 不发这个 beta，
// 上游回 400）；thread: continue 不发工具时也要带（服务端的会话里有 advisor 工具）。
func TestAdvisorBeta(t *testing.T) {
	o := SubDefaults()
	client := convert.Header{{Name: "User-Agent", Value: "claude-cli/2.1.358 (external, sdk-cli)"},
		{Name: "Anthropic-Beta", Value: "claude-code-20250219,interleaved-thinking-2025-05-14"}}
	body := `{"model":"m","messages":[{"role":"user","content":"hi"}],"system":[{"type":"text","text":"x-anthropic-billing-header: cc_version=2.1.358.abc; cc_entrypoint=sdk-cli;"}],` +
		`"tools":[{"name":"Bash","description":"d","input_schema":{"type":"object"}}],"thinking":{"type":"adaptive"},"stream":true}`
	for _, cont := range []bool{false, true} {
		a := &convert.Attempt{RequestID: "r", Now: time.Unix(10, 0)}
		b := &ccBuild{o: &o, a: a, client: client}
		if cont { // 记下的状态对得上：continue，不发工具
			first := &ccBuild{o: &o, a: &convert.Attempt{RequestID: "r0"}, client: client}
			if _, _, err := first.assemble([]byte(body)); err != nil {
				t.Fatal(err)
			}
			tr := newReplyTracker()
			tr.msg, tr.req, tr.done = "msg_1", "req_1", true
			put(tr.h, "Tok")
			a.Session = &convert.Session{Data: tr.state(&first.thread), At: time.Unix(5, 0)}
			body = strings.Replace(body, `"content":"hi"}]`, `"content":"hi"},{"role":"assistant","content":[{"type":"text","text":"ok"}]},{"role":"user","content":"again"}]`, 1)
		}
		out, tp, err := b.assemble([]byte(body))
		if err != nil {
			t.Fatal(err)
		}
		n := jsonv.MustParse(string(out))
		if tp.cont != cont {
			t.Fatalf("continue=%v：%s", cont, out)
		}
		if n.Get("tools") == nil {
			t.Fatalf("continue=%v：2.1.358 实测 continue 也发完整 tools：%s", cont, out)
		}
		if beta := b.headers(false).Get("anthropic-beta"); !strings.Contains(beta, "advisor-tool-2026-03-01") {
			t.Errorf("continue=%v：anthropic-beta 要有 advisor-tool-2026-03-01：%s", cont, beta)
		}
	}
}

// 缓存标记没写 ttl 的补 1h，放在 type 后面（scope 前面，官方的先后）；写了的不动；字符串里的同样字样不动。
func TestCacheTTL(t *testing.T) {
	for _, c := range []struct {
		in, want string
		found    bool
	}{
		{`{"a":[{"cache_control":{"type":"ephemeral"}}]}`, `{"a":[{"cache_control":{"type":"ephemeral","ttl":"1h"}}]}`, true},
		{`{"a":[{"cache_control":{"type":"ephemeral","scope":"global"}}]}`,
			`{"a":[{"cache_control":{"type":"ephemeral","ttl":"1h","scope":"global"}}]}`, true},
		{`{"a":[{"cache_control":{"type":"ephemeral","ttl":"5m"}}]}`, `{"a":[{"cache_control":{"type":"ephemeral","ttl":"5m"}}]}`, true},
		{`{"t":"\"cache_control\":{\"type\":\"ephemeral\"}"}`, `{"t":"\"cache_control\":{\"type\":\"ephemeral\"}"}`, false},
		{`{"a":[{"cache_control":{"type":"ephemeral"}},{"cache_control":{"type":"ephemeral"}}]}`,
			`{"a":[{"cache_control":{"type":"ephemeral","ttl":"1h"}},{"cache_control":{"type":"ephemeral","ttl":"1h"}}]}`, true},
	} {
		got, found := cacheTTL([]byte(c.in))
		if string(got) != c.want || found != c.found {
			t.Errorf("%s → %s %v，要 %s %v", c.in, got, found, c.want, c.found)
		}
	}
}
