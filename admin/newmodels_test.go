package admin

import (
	"encoding/json"
	"strings"
	"testing"

	"rosetta/sdk/cred"
)

// 新模型（v5-detail）：各号已同步的清单里有、模型目录（x-catalog 的映射，默认值加插件设置）里没有的，按名字排，不重复；
// 隐藏的不算。没有模型目录的插件是 nil（不提示）。
func TestNewModels(t *testing.T) {
	schema := json.RawMessage(`{"type":"object","properties":{"agy":{"type":"object","properties":{"models":{"type":"object","x-catalog":true}}},
		"model_map":{"type":"object"}}}`)
	defaults := json.RawMessage(`{"agy":{"models":{"m-old":{"name":"Old"}}},"model_map":{"x":"m-mapped"}}`)
	convs := []Converter{{Name: "c", Schema: schema, Defaults: defaults}}
	settings := map[string]any{"agy": map[string]any{"models": map[string]any{"m-added": map[string]any{}}}}
	accts := []pluginAccount{
		{Models: []cred.ModelEntry{{Slug: "m-old"}, {Slug: "m-new2"}, {Slug: "m-hidden", Visibility: "hide"}}},
		{Models: []cred.ModelEntry{{Slug: "m-added"}, {Slug: "m-new1"}, {Slug: "m-new2"}, {Slug: "m-mapped"}}},
	}
	if got := strings.Join(newModels(convs, settings, accts), ","); got != "m-mapped,m-new1,m-new2" {
		t.Fatalf("新模型：%q", got)
	}
	plain := []Converter{{Name: "c", Schema: json.RawMessage(`{"type":"object","properties":{"model_map":{"type":"object"}}}`), Defaults: json.RawMessage(`{}`)}}
	if got := newModels(plain, nil, accts); got != nil {
		t.Fatalf("没有模型目录的插件不比：%v", got)
	}
}
