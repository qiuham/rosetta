package app

import (
	"encoding/json"
	"strings"
	"testing"

	"rosetta/config"
	"rosetta/sdk/opt"
)

// 插件详情页改版（v5-detail）：每个插件的每个选项都标了分组（opt.Sections，标签 section=），网页按它画目录，不靠猜。
// 结构字段写了 section 就整个放进那一组（例 TLS 档案、余额查询）；没写时它的字段各自要写（例 Claude Code、agy 下面的字段）。
func TestEveryOptionHasSection(t *testing.T) {
	schemas := map[string][]byte{}
	for _, e := range registry {
		b, err := e.Schema()
		if err != nil {
			t.Fatal(err)
		}
		schemas[e.Name] = b
	}
	host, err := opt.Schema(config.HostSettings{})
	if err != nil {
		t.Fatal(err)
	}
	schemas["插件设置的宿主键"] = host
	for name, b := range schemas {
		var s map[string]any
		if err := json.Unmarshal(b, &s); err != nil {
			t.Fatal(err)
		}
		if missing := unsectioned(s, ""); len(missing) > 0 {
			t.Errorf("%s 有选项没写 section：%s", name, strings.Join(missing, "、"))
		}
	}
}

// 反例：没写 section 的选项要被认出来（防上面的检查自己失灵）。
func TestUnsectionedFindsMissing(t *testing.T) {
	type inner struct {
		A string `yaml:"a" jsonschema:"section=body"`
		B string `yaml:"b"`
	}
	type o struct {
		X string `yaml:"x" jsonschema:"section=connection"`
		Y inner  `yaml:"y"`
		Z inner  `yaml:"z" jsonschema:"section=quota"` // 整个结构放进额度，里面的 b 不用再写
	}
	b, err := opt.Schema(o{})
	if err != nil {
		t.Fatal(err)
	}
	var s map[string]any
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(unsectioned(s, ""), ","); got != "y.b" {
		t.Fatalf("没写 section 的选项：%q，应为 y.b", got)
	}
}

// unsectioned 是 Schema s 里没写 x-section 的叶子选项（路径用点连起来）。写了 x-section 的结构整个算有；没写的结构往里找。
func unsectioned(s map[string]any, prefix string) []string {
	props, _ := s["properties"].(map[string]any)
	order, _ := s["x-order"].([]any)
	var out []string
	for _, k := range order {
		p, _ := props[k.(string)].(map[string]any)
		path := prefix + k.(string)
		switch {
		case p["x-section"] != nil:
		case p["properties"] != nil:
			out = append(out, unsectioned(p, path+".")...)
		default:
			out = append(out, path)
		}
	}
	return out
}
