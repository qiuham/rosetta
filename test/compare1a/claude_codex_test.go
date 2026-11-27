package compare1a

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"rosetta/sdk/llm"
	"rosetta/sdk/testkit/perfcap"
)

// Claude 请求体 → Codex 请求体，端到端：照常和 strip_thinking 各一次。
// 旧的一边：旧 claude 解码 →（strip 时照 pipeline/attempt.go 删思考块）→ codec/responses 编码；
// 新的一边：sdk/format/claude 解码 → conv/codex.Converter.Build，strip 那一次 Attempt.Marks 带 llm.MarkStripThinking。
// 输入：形状 4 个、testdata/edge/req 的合成边界请求、带思考块的 2 个合成请求、testdata/private/cap 的真实抓包。
// 形状、边界请求、真实抓包里的思考块都不带 Codex 签名，编码时本来就丢，strip 改变不了结果；
// 带 rs1 签名（rosetta 打包的 Codex encrypted_content）的那个才看得出 strip 删了思考块。

// edgeReqCases 是 testdata/edge/req/*.json（合成的 Claude 请求体）。
func edgeReqCases(tb testing.TB) []reqCase {
	files, err := filepath.Glob(filepath.Join(perfcap.Root(), "testdata", "edge", "req", "*.json"))
	if err != nil || len(files) == 0 {
		tb.Fatalf("没有 testdata/edge/req：%v", err)
	}
	var out []reqCase
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			tb.Fatal(err)
		}
		out = append(out, reqCase{name: "edge-req-" + filepath.Base(f), body: b})
	}
	return out
}

// thinkingCases 是带思考块的合成请求：一个带 rs1 签名（包里是 Codex 的 encrypted_content），一个带真 Claude 签名。
func thinkingCases() []reqCase {
	pack, _ := json.Marshal(map[string]any{"ext": map[string]string{"encrypted_content": "gAAAenc", "id": "rs_1"}, "model": perfModel})
	rs1 := "rs1.responses." + base64.RawURLEncoding.EncodeToString(pack)
	body := func(sig string) []byte {
		return []byte(`{"model":"gpt-5.5","max_tokens":100,"stream":true,"messages":[{"role":"user","content":"一"},` +
			`{"role":"assistant","content":[{"type":"thinking","thinking":"想","signature":"` + sig + `"},{"type":"text","text":"答"}]},` +
			`{"role":"user","content":"二"}]}`)
	}
	return []reqCase{{name: "thinking-rs1", body: body(rs1)}, {name: "thinking-claude-sig", body: body("EqQBCkYIBxgCKkBx")}}
}

// claudeToCodexCases 是端到端的全部样例：每个输入照常、strip 各一个。nPriv 是真实抓包的输入个数。
func claudeToCodexCases(tb testing.TB) (all []reqCase, nPriv int) {
	in := append(shapeCases(), edgeReqCases(tb)...)
	in = append(in, thinkingCases()...)
	caps := captureCases(tb)
	in = append(in, caps...)
	for _, c := range in {
		n, s := c, c
		n.name += " normal"
		s.name += " strip"
		s.strip = true
		all = append(all, n, s)
	}
	return all, len(caps)
}

func TestClaudeToCodexCompare(t *testing.T) {
	all, nPriv := claudeToCodexCases(t)
	g := loadPair[goldReq](t, "claude_to_codex.json")
	var normal, strip []reqCase
	for _, c := range all {
		if c.strip {
			strip = append(strip, c)
		} else {
			normal = append(normal, c)
		}
	}
	s1, e1, n1 := compareRequests(t, g, normal, nil)
	s2, e2, n2 := compareRequests(t, g, strip, []string{llm.MarkStripThinking})
	t.Logf("Claude → Codex 端到端：%d 个输入（合成 %d，真实抓包 %d）× 照常、strip_thinking", len(normal), len(normal)-nPriv, nPriv)
	t.Logf("  照常：比了 %d，字节相同 %d，两边都报错 %d", n1, s1, e1)
	t.Logf("  strip_thinking：比了 %d，字节相同 %d，两边都报错 %d", n2, s2, e2)
	if s1+e1 != n1 || s2+e2 != n2 {
		t.Fail()
	}
	finishRecord(t, g, "claude_to_codex.json")
	g.done(t, 2*nPriv)
}
