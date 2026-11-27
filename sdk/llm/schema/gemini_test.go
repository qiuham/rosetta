package schema

import (
	"encoding/json"
	"testing"
)

func TestGemini(t *testing.T) {
	cases := []struct {
		name   string
		in     string
		claude bool
		want   string
	}{
		{"空的", ``, false, `{"type":"OBJECT"}`},
		{"没有属性的对象只写 type", `{"type":"object","properties":{}}`, false, `{"type":"OBJECT"}`},
		{"删不收的键，约束进说明，属性按名字排", `{"$schema":"x","type":"object","additionalProperties":false,"title":"T",` +
			`"properties":{"path":{"type":"string","description":"路径","minLength":1,"pattern":"^/"},"n":{"type":"integer","minimum":0}},"required":["path","gone"]}`, false,
			`{"type":"OBJECT","properties":{"n":{"type":"INTEGER","description":"(minimum: 0)"},"path":{"type":"STRING","description":"路径 (minLength: 1, pattern: ^/)"}},"required":["path"]}`},
		{"type 数组写成 nullable", `{"type":["string","null"]}`, false, `{"type":"STRING","nullable":true}`},
		{"type 大写", `{"type":"STRING"}`, false, `{"type":"STRING"}`},
		{"const 换成 enum，enum 值写成字符串", `{"type":"object","properties":{"a":{"const":"x"},"b":{"type":"integer","enum":[1,2]},"c":{"enum":[true,null]}}}`, false,
			`{"type":"OBJECT","properties":{"a":{"type":"STRING","enum":["x"]},"b":{"type":"STRING","enum":["1","2"]},"c":{"type":"STRING","enum":["true","null"]}}}`},
		{"$ref 展开，自己写的优先", `{"type":"object","properties":{"p":{"$ref":"#/$defs/P","description":"自己的"}},"$defs":{"P":{"type":"object","description":"定义的","properties":{"x":{"type":"string"}}}}}`, false,
			`{"type":"OBJECT","properties":{"p":{"type":"OBJECT","description":"自己的","properties":{"x":{"type":"STRING"}}}}}`},
		{"展不开的 $ref 写进说明", `{"type":"object","properties":{"p":{"$ref":"https://x/y"}}}`, false,
			`{"type":"OBJECT","properties":{"p":{"type":"OBJECT","description":"($ref: https://x/y)"}}}`},
		{"自己引用自己不死循环", `{"$ref":"#/definitions/N","definitions":{"N":{"type":"object","properties":{"next":{"$ref":"#/definitions/N"}}}}}`, false, ""},
		{"allOf 合并", `{"allOf":[{"type":"object","properties":{"b":{"type":"number"}},"required":["b"]},{"properties":{"a":{"type":"string"}},"required":["a"]}]}`, false,
			`{"type":"OBJECT","properties":{"a":{"type":"STRING"},"b":{"type":"NUMBER"}},"required":["b","a"]}`},
		{"anyOf 带 null 的一支合进来", `{"anyOf":[{"type":"string"},{"type":"null"}],"description":"d"}`, false,
			`{"type":"STRING","nullable":true,"description":"d"}`},
		{"多支 anyOf：Gemini 保留", `{"anyOf":[{"type":"string"},{"type":"object","properties":{"k":{"type":"string"}}}]}`, false,
			`{"anyOf":[{"type":"STRING"},{"type":"OBJECT","properties":{"k":{"type":"STRING"}}}]}`},
		{"多支 anyOf：Claude 只留最强的一支", `{"oneOf":[{"type":"string"},{"type":"object","properties":{"k":{"type":"string"}}}]}`, true,
			`{"type":"OBJECT","properties":{"k":{"type":"STRING"}}}`},
		{"数组缺 items、元组写法", `{"type":"object","properties":{"a":{"type":"array"},"b":{"type":"array","items":[{"type":"integer"}]},"c":{"prefixItems":[{"type":"boolean"}]},"d":{"type":"array","items":{}}}}`, false,
			`{"type":"OBJECT","properties":{"a":{"type":"ARRAY","items":{"type":"STRING"}},"b":{"type":"ARRAY","items":{"type":"INTEGER"}},"c":{"type":"ARRAY","items":{"type":"BOOLEAN"}},"d":{"type":"ARRAY","items":{"type":"STRING"}}}}`},
		{"属性名和关键字同名不删", `{"type":"object","properties":{"title":{"type":"string"},"format":{"type":"string"}}}`, false,
			`{"type":"OBJECT","properties":{"format":{"type":"STRING"},"title":{"type":"STRING"}}}`},
		{"不是对象的子 schema", `{"type":"object","properties":{"a":true}}`, false,
			`{"type":"OBJECT","properties":{"a":{"type":"STRING"}}}`},
	}
	for _, c := range cases {
		got := string(Gemini([]byte(c.in), c.claude))
		if !json.Valid([]byte(got)) {
			t.Errorf("%s：不是 JSON：%s", c.name, got)
			continue
		}
		if c.want != "" && got != c.want {
			t.Errorf("%s：\n得到 %s\n想要 %s", c.name, got, c.want)
		}
		if again := string(Gemini([]byte(c.in), c.claude)); again != got {
			t.Errorf("%s：缓存命中的结果要一样", c.name)
		}
	}
}

func TestGeminiDeep(t *testing.T) {
	in := `{"type":"string"}`
	for range 200 {
		in = `{"type":"object","properties":{"a":` + in + `}}`
	}
	out := Gemini([]byte(in), false)
	if !json.Valid(out) {
		t.Fatal("深的 schema 也要写成合法 JSON")
	}
	if len(out) >= len(in) {
		t.Errorf("超过 %d 层的部分要截掉：%d 字节", maxSchemaDepth, len(out))
	}
}

func TestGeminiBadUTF8(t *testing.T) {
	out := Gemini([]byte("{\"type\":\"string\",\"description\":\"a\xffb \\ud800\"}"), false)
	if !json.Valid(out) || string(out) != `{"type":"STRING","description":"a\ufffdb `+"\ufffd"+`"}` {
		t.Errorf("坏的 UTF-8、落单的代理对换成 U+FFFD：%s", out)
	}
}

func TestGeminiCacheSeparates(t *testing.T) {
	in := []byte(`{"anyOf":[{"type":"string"},{"type":"integer"}]}`)
	g, c := string(Gemini(in, false)), string(Gemini(in, true))
	if g == c {
		t.Fatalf("Gemini 和 Claude 的结果要分开缓存：%s", g)
	}
}
