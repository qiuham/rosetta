package responses

import (
	"encoding/json"
	"testing"
)

// 工具 schema 清理（照 CPA stripIncompatiblePatterns，#7690、#6579）：uniqueItems、超出 int64 的数值边界、
// 含 \p{…}、\P{…}、\0 的 pattern 和 patternProperties 的键删掉；别的不动，键顺序不变；用不着改的原样返回。
func TestNormalizeSchemaClean(t *testing.T) {
	for _, c := range []struct{ name, in, want string }{
		{"uniqueItems", `{"type":"object","properties":{"tags":{"type":"array","uniqueItems":true,"items":{"type":"string"}}}}`,
			`{"type":"object","properties":{"tags":{"type":"array","items":{"type":"string"}}}}`},
		{"超出 int64", `{"type":"object","properties":{"n":{"type":"integer","minimum":-9223372036854775809,"maximum":18446744073709551615,` +
			`"exclusiveMinimum":0,"exclusiveMaximum":1e30}}}`,
			`{"type":"object","properties":{"n":{"type":"integer","exclusiveMinimum":0}}}`},
		{"没超出的留着", `{"type":"object","properties":{"n":{"type":"number","minimum":-9223372036854775808,"maximum":9.2e18,"multipleOf":0.5,` +
			`"exclusiveMaximum":1.5}}}`, ``},
		{"pattern", `{"type":"object","properties":{"a":{"type":"string","pattern":"^\\p{L}+$"},"b":{"type":"string","pattern":"^\\\\p{x}$"},` +
			`"c":{"type":"string","pattern":"a\\0"}}}`,
			`{"type":"object","properties":{"a":{"type":"string"},"b":{"type":"string","pattern":"^\\\\p{x}$"},"c":{"type":"string"}}}`},
		{"patternProperties", `{"type":"object","properties":{},"patternProperties":{"^\\P{Lu}":{"type":"string"},"^x$":{"type":"string","uniqueItems":false}}}`,
			`{"type":"object","properties":{},"patternProperties":{"^x$":{"type":"string"}}}`},
		{"名字叫 uniqueItems 的属性不删", `{"type":"object","properties":{"uniqueItems":{"type":"boolean"},"pattern":{"type":"string"}}}`, ``},
		{"数组里的子 schema", `{"type":"object","properties":{"x":{"anyOf":[{"type":"array","uniqueItems":true},{"type":"string","pattern":"\\p{N}"}]}}}`,
			`{"type":"object","properties":{"x":{"anyOf":[{"type":"array"},{"type":"string"}]}}}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := string(NormalizeSchema(json.RawMessage(c.in)))
			want := c.want
			if want == "" {
				want = c.in
			}
			if got != want {
				t.Fatalf("\n得到 %s\n要   %s", got, want)
			}
		})
	}
}

// outOfInt64 的边界（照 CPA isNumericBoundOutOfInt64）。
func TestOutOfInt64(t *testing.T) {
	for in, want := range map[string]bool{
		"9223372036854775807": false, "9223372036854775808": true, "-9223372036854775808": false, "-9223372036854775809": true,
		"1e18": false, "1e19": true, "9.2e18": false, "9.3e18": true, "1.5": false, "1e-5": false, "0.0": false,
		"1e400": true, "1e-400": false, "123.000e17": true, "12.3e17": false,
	} {
		if got := outOfInt64(in); got != want {
			t.Errorf("%s：得到 %v，要 %v", in, got, want)
		}
	}
}
