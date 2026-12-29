package core

import (
	"testing"

	"rosetta/sdk/convert"
)

// 档案能写的扩展（convert.Extensions，档案的 Check 用）和核心会写的扩展（tlsExtensions）要一项一项对上：
// 多了 Check 放过核心写不出的档案，少了 Check 拦下核心写得出的。
func TestExtensionsMatch(t *testing.T) {
	for id := range tlsExtensions {
		if !convert.Extensions[id] {
			t.Errorf("扩展 %d 核心会写，convert.Extensions 里没有", id)
		}
	}
	for id := range convert.Extensions {
		if tlsExtensions[id] == nil {
			t.Errorf("扩展 %d 在 convert.Extensions 里，核心不会写", id)
		}
	}
}
