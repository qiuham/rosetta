package testkit

import (
	"testing"

	"rosetta/sdk/convert"
)

// 允许清单：每行要有原因，不许整段，同一路径不许两次。
func TestLoadAllowRejects(t *testing.T) {
	for name, y := range map[string]string{
		"没有原因":  `- {path: header.host}`,
		"整段":    `- {path: body, reason: x}`,
		"写了两次":  "- {path: header.host, reason: a}\n- {path: header.host, reason: b}",
		"比法不认识": `- {path: header.host, reason: a, compare: regex}`,
		"字段拼错":  `- {path: header.host, reasn: a}`,
	} {
		if _, err := LoadAllow([]byte(y)); err == nil {
			t.Errorf("%s：要拒绝", name)
		}
	}
}

func TestMatchPath(t *testing.T) {
	for _, c := range []struct {
		pat, path string
		want      bool
	}{
		{"body.input[*].id", "body.input[3].id", true},
		{"body.input[*].id", "body.input[3].call_id", false},
		{"body.input[*].m.turn_id", "body.input[12].m.turn_id", true},
		{"header.Host", "header.host", true},
		{"header.x#a", "header.x#a", true},
		{"body.a", "body.ab", false},
	} {
		if got := matchPath(c.pat, c.path); got != c.want {
			t.Errorf("matchPath(%q, %q) = %v", c.pat, c.path, got)
		}
	}
}

// 允许清单指到整段（对象）要报差异；没用上的行也报。
func TestCompareAllowWholeAndUnused(t *testing.T) {
	off := &Wire{Line: "POST / HTTP/1.1", Header: convert.Header{{Name: "a", Value: "1"}}, Body: []byte(`{"x":{"y":1}}`)}
	ours := &Wire{Line: "POST / HTTP/1.1", Header: convert.Header{{Name: "a", Value: "1"}}, Body: []byte(`{"x":{"y":1}}`)}
	d := Compare(off, ours, Rules{Allow: []Allow{{Path: "body.x", Reason: "r"}, {Path: "body.z", Reason: "r"}}})
	kinds := map[string]bool{}
	for _, x := range d {
		kinds[x.Path+" "+x.Kind] = true
	}
	if !kinds["body.x 允许清单指到了整段（只许叶子值）"] || !kinds["body.z 允许清单这一行没用上"] {
		t.Fatalf("差异：%v", d)
	}
}
