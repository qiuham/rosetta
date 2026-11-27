package toolname_test

import (
	"strings"
	"testing"

	"rosetta/sdk/llm/ir"
	"rosetta/sdk/llm/toolname"
)

func TestShortToolNamesKeepsShortOriginal(t *testing.T) {
	long := strings.Repeat("x", 70)
	r := &ir.Request{Tools: []ir.Tool{{Kind: ir.ToolFunction, Name: long}, {Kind: ir.ToolFunction, Name: long[:64]}}}
	short, rev := toolname.ShortToolNames(r, 64)
	if short[long[:64]] != long[:64] || short[long] != long[:62]+"_1" {
		t.Fatalf("不超长的名字要保持原名：%v", short)
	}
	if len(rev) != 1 || rev[long[:62]+"_1"] != long {
		t.Fatalf("反向表只放改过名的：%v", rev)
	}
}

func TestShortToolNamesNone(t *testing.T) {
	r := &ir.Request{Tools: []ir.Tool{{Kind: ir.ToolFunction, Name: "Read"}}}
	if s, rev := toolname.ShortToolNames(r, 64); s != nil || rev != nil {
		t.Fatalf("没有超长的名字时返回 nil：%v %v", s, rev)
	}
}

func TestTruncateUTF8(t *testing.T) {
	if got := toolname.Truncate("ab中", 4); got != "ab" {
		t.Fatalf("不切断 UTF-8 字符：%q", got)
	}
}
