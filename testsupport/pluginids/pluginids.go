// Package pluginids 给测试的配置目录写插件目录（compile.plugins，默认 <配置目录>/plugins）的 state.json：
// 预置插件用固定的插件编号（真用时是装上时随机生成的），测试里按编号写号、接口参数、断言。
// 编号和插件类型故意不同：代码把编号和类型弄混时测试会失败。
package pluginids

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// 预置插件的固定编号。
const (
	Anthropic = "p_a00001"
	OpenAI    = "p_a00002"
	Google    = "p_a00003"
	DeepSeek  = "p_a00004"
)

// ByType 是插件类型 → 固定编号。
var ByType = map[string]string{"anthropic": Anthropic, "openai": OpenAI, "google": Google, "deepseek": DeepSeek}

// Seed 在配置目录 dir 的 plugins/state.json 写上 4 个预置插件的固定编号（名称取插件声明的显示名）。
func Seed(t testing.TB, dir string) {
	t.Helper()
	names := map[string]string{"anthropic": "Anthropic", "openai": "OpenAI", "google": "Google", "deepseek": "DeepSeek"}
	st := map[string]map[string]any{}
	for typ, id := range ByType {
		st[id] = map[string]any{"type": typ, "name": names[typ], "version": "preset", "removed": false}
	}
	b, err := json.MarshalIndent(map[string]any{"plugins": st}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "plugins", "state.json")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
}
