package core

import (
	"testing"

	"rosetta/sdk/plugin"
)

// 档案能写的扩展（plugin.Extensions，档案的 Check 用）和核心会写的扩展（tlsExtensions）要一项一项对上：
// 多了 Check 放过核心写不出的档案，少了 Check 拦下核心写得出的。
func TestExtensionsMatch(t *testing.T) {
	for id := range tlsExtensions {
		if !plugin.Extensions[id] {
			t.Errorf("扩展 %d 核心会写，plugin.Extensions 里没有", id)
		}
	}
	for id := range plugin.Extensions {
		if tlsExtensions[id] == nil {
			t.Errorf("扩展 %d 在 plugin.Extensions 里，核心不会写", id)
		}
	}
}
