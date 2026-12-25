package schema

import (
	"encoding/json"
	"testing"
)

func TestFunctionParameters(t *testing.T) {
	for _, c := range []struct{ name, in, want string }{
		{"empty", ``, `{"type":"object","properties":{}}`},
		{"null", `null`, `{"type":"object","properties":{}}`},
		{"非对象", `[1]`, `{"type":"object","properties":{}}`},
		{"有属性原样", `{"type":"object","properties":{"x":{"type":"string"}},"$schema":"https://json-schema.org/draft/2020-12/schema"}`,
			`{"type":"object","properties":{"x":{"type":"string"}},"$schema":"https://json-schema.org/draft/2020-12/schema"}`},
		{"缺 properties 补空", `{"type":"object"}`, `{"type":"object","properties":{}}`},
		{"properties null 补空", `{"type":"object","properties":null}`, `{"type":"object","properties":{}}`},
		{"非 object 原样", `{"type":"string","pattern":"^x$"}`, `{"type":"string","pattern":"^x$"}`},
		{"不删合法约束", `{"type":"object","properties":{"x":{"uniqueItems":true}},"$defs":{"a":{"type":"string"}}}`,
			`{"type":"object","properties":{"x":{"uniqueItems":true}},"$defs":{"a":{"type":"string"}}}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := string(FunctionParameters(json.RawMessage(c.in))); got != c.want {
				t.Fatalf("得到 %s\n要   %s", got, c.want)
			}
		})
	}
}
