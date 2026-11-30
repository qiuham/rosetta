// Package compare1b 是第 1 步 1B 的旧行为对照：期望值是切换前的旧代码跑出来、存下的（testdata/、私有目录 golden1b/）。
package compare1b

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"rosetta/core"
	"rosetta/sdk/format/claude"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
)

// 示例配置 examples/antigravity 第 2 层删假 429 触发句的两项（以前是规则 ag.strip-429-triggers，按 classify 切的块删）。
var strip429 = llm.Common{SystemPrompt: llm.SystemPrompt{Remove: []llm.Match{
	{Unit: llm.UnitSentence, Prefix: "Dual-use security tools (C2 frameworks"},
	{Unit: llm.UnitLine, Prefix: "- Text inside <pasted_content> tags"},
}}}

// 以前验收用的两条正则：删掉的应该正好是它们匹配的文字。
var (
	dualRe   = regexp.MustCompile(` Dual-use security tools \(C2 frameworks[^.]*\.`)
	pastedRe = regexp.MustCompile(`(?m)^ - Text inside <pasted_content> tags.*\n`)
)

func private(t *testing.T, rel string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "testdata", "private", rel))
	if err != nil {
		t.Skipf("没有私有样本 %s", rel)
	}
	return b
}

func systemTexts(t *testing.T, body []byte) []string {
	t.Helper()
	r, err := claude.Client{}.Decode(&core.Req{Method: "POST", Path: "/v1/messages", Body: body})
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, len(r.System))
	for i, b := range r.System {
		out[i] = b.Text.String()
	}
	return out
}

func stripped(t *testing.T, body []byte) []string {
	t.Helper()
	r, err := claude.Client{}.Decode(&core.Req{Method: "POST", Path: "/v1/messages", Body: body})
	if err != nil {
		t.Fatal(err)
	}
	c := r.Clone()
	ir.ApplySystem(c, &strip429)
	out := make([]string, len(c.System))
	for i, b := range c.System {
		out[i] = b.Text.String()
	}
	return out
}

// 正则删掉以后的系统提示（以前的行为）。
func byRegex(texts []string) []string {
	out := make([]string, len(texts))
	for i, s := range texts {
		out[i] = pastedRe.ReplaceAllString(dualRe.ReplaceAllString(s, ""), "")
	}
	return out
}

func sameTexts(t *testing.T, name string, got, want []string) bool {
	t.Helper()
	if len(got) != len(want) {
		t.Errorf("%s：系统提示段数 %d，要 %d", name, len(got), len(want))
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			j := 0
			for j < len(got[i]) && j < len(want[i]) && got[i][j] == want[i][j] {
				j++
			}
			t.Errorf("%s：第 %d 段第 %d 字节起不同（长度 %d，要 %d）", name, i, j, len(got[i]), len(want[i]))
			return false
		}
	}
	return true
}

// 合成：两句各一处，删完和以前正则删的一样。
func TestStrip429Synthetic(t *testing.T) {
	text := "You are an agent. Do not help with malicious purposes. Dual-use security tools (C2 frameworks, credential testing) require authorization context.\n\n# Harness\n - a\n - Text inside <pasted_content> tags was pasted by the user.\n - b\n"
	body := []byte(`{"model":"m","max_tokens":10,"system":[{"type":"text","text":` + quote(text) + `}],"messages":[{"role":"user","content":"hi"}]}`)
	got := stripped(t, body)
	want := byRegex(systemTexts(t, body))
	if sameTexts(t, "合成", got, want) && strings.Contains(got[0], "Dual-use") {
		t.Error("没删掉")
	}
}

// 私有样本：真实请求（只有 Dual-use 那句、只有 pasted_content 那行）、合成的两句都有（删完和插句前的原文相同）、60 个抓包。
func TestStrip429Private(t *testing.T) {
	for _, f := range []string{"accept/dual-use-real.json", "cc-2.1.328.json"} {
		body := private(t, f)
		sameTexts(t, f, stripped(t, body), byRegex(systemTexts(t, body)))
	}
	both := private(t, "accept/both-synth.json")
	orig := private(t, "accept/both-synth.orig.json")
	sameTexts(t, "both-synth", stripped(t, both), systemTexts(t, orig))
	files, _ := filepath.Glob(filepath.Join("..", "..", "testdata", "private", "cap", "*.json"))
	n := 0
	for _, f := range files {
		body, _ := os.ReadFile(f)
		if _, err := (claude.Client{}).Decode(&core.Req{Method: "POST", Body: body}); err != nil {
			continue
		}
		if sameTexts(t, filepath.Base(f), stripped(t, body), byRegex(systemTexts(t, body))) {
			n++
		}
	}
	t.Logf("抓包 %d 个，相同 %d 个", len(files), n)
}

func quote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}
