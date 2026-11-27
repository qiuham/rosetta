package anthropic

import (
	"bytes"
	"strings"
	"testing"
)

func TestXXH64(t *testing.T) {
	for in, want := range map[string]uint64{"": 0xEF46DB3751D8E999, "abc": 0x44BC2CF5AD770999,
		"Nobody inspects the spammish repetition": 0xFBCEA83C8A378BF1} {
		if got := xxh64([]byte(in), 0); got != want {
			t.Errorf("xxh64(%q) = %x，要 %x", in, got, want)
		}
	}
}

// cchSeed 是 official.yaml 的 claude_code.cch_seed：下面照 CPA 的期望值算，也查默认值没写错。
var cchSeed = subDefaults.ClaudeCode.cchSeed()

// TestXX64Stream：流式的和一次算的相同（各种切法）。
func TestXX64Stream(t *testing.T) {
	b := []byte(strings.Repeat("Nobody inspects the spammish repetition 0123456789", 9))
	for n := 0; n <= len(b); n += 7 {
		for cut := 1; cut < 70; cut += 13 {
			x := newXX64(cchSeed)
			rest := b[:n]
			for len(rest) > 0 {
				k := min(cut, len(rest))
				x.write(rest[:k])
				rest = rest[k:]
			}
			if x.sum() != xxh64(b[:n], cchSeed) {
				t.Fatalf("长度 %d 每段 %d：流式的不同", n, cut)
			}
		}
	}
	if xxh64(cchView([]byte(cchBase)), cchSeed) != cchHash([]byte(cchBase), cchSeed) {
		t.Fatal("cchHash 和 cchView 不一致")
	}
}

// cchBase 和下面的期望值抄自 CPA 的测试（claude_signing_test.go，CPA 说是对 Claude Code 2.1.220 实测的）。
const cchBase = `{"model":"model-a","messages":[{"role":"user","content":[{"type":"text","text":"x"}]}],"system":[{"type":"text","text":"x-anthropic-billing-header: cc_version=2.1.220.test; cc_entrypoint=sdk-cli; cch=00000;"},{"type":"text","text":"system-x"}],"tools":[],"metadata":{"user_id":"meta-x"},"max_tokens":1,"thinking":{"type":"adaptive","display":"omitted"},"context_management":{"edits":[{"type":"clear_thinking_20251015","keep":"all"}]},"output_config":{"effort":"high"},"stream":true}`

func TestCCH(t *testing.T) {
	r := strings.Replace
	for _, c := range []struct{ name, body, want string }{
		{"base", cchBase, "7ee87"},
		{"model 的值不算", r(cchBase, `"model":"model-a"`, `"model":"model-b"`, 1), "7ee87"},
		{"max_tokens 不算", r(cchBase, `"max_tokens":1`, `"max_tokens":2`, 1), "7ee87"},
		{"消息变了", r(cchBase, `"text":"x"`, `"text":"y"`, 1), "b9cc8"},
		{"系统提示变了", r(cchBase, `"system-x"`, `"system-y"`, 1), "a30d3"},
		{"stream 变了", r(cchBase, `"stream":true`, `"stream":false`, 1), "60400"},
		{"多一个字段", r(cchBase, `"stream":true}`, `"stream":true,"extra_top":"extra"}`, 1), "2d622"},
		{"键顺序反过来", `{"stream":true,"output_config":{"effort":"high"},"context_management":{"edits":[{"type":"clear_thinking_20251015","keep":"all"}]},"thinking":{"type":"adaptive","display":"omitted"},"max_tokens":1,"metadata":{"user_id":"meta-x"},"tools":[],"system":[{"type":"text","text":"x-anthropic-billing-header: cc_version=2.1.220.test; cc_entrypoint=sdk-cli; cch=00000;"},{"type":"text","text":"system-x"}],"messages":[{"role":"user","content":[{"type":"text","text":"x"}]}],"model":"model-a"}`, "e5b6c"},
		{"里层 model 的值不算", r(cchBase, `"metadata":{"user_id":"meta-x"}`, `"metadata":{"user_id":"meta-x","model":"a"}`, 1), "0601b"},
		{"顶层 fallbacks 不算", r(cchBase, `"stream":true}`, `"stream":true,"fallbacks":[{"model":"fallback-a"}]}`, 1), "7ee87"},
		{"末尾连着两个", r(cchBase, `"metadata":{"user_id":"meta-x"}`, `"metadata":{"user_id":"meta-x","max_tokens":999,"fallbacks":[{"model":"fallback-model"}]}`, 1), "4589b"},
		{"model 夹在中间", r(cchBase, `"metadata":{"user_id":"meta-x"}`, `"metadata":{"user_id":"meta-x","max_tokens":999,"model":"nested-model","fallbacks":[{"model":"fallback-model"}]}`, 1), "0601b"},
		{"只有 billing 块", `{"system":[{"type":"text","text":"x-anthropic-billing-header: cc_version=2.1.220.test; cc_entrypoint=sdk-cli; cch=00000;"}]}`, "f2edb"},
	} {
		b := []byte(c.body)
		at := bytes.Index(b, []byte("cch=00000")) + 4
		got := string(signCCH(b, at, cchSeed)[at : at+5])
		if got != c.want {
			t.Errorf("%s：cch %s，要 %s", c.name, got, c.want)
		}
	}
}
