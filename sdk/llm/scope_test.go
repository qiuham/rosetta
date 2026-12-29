package llm

import (
	"slices"
	"testing"
	"time"

	"rosetta/sdk/convert"
)

func TestModelScope(t *testing.T) {
	at := time.Unix(100, 0)
	listed := []convert.Model{{ID: "a", Created: at}, {ID: "b"}, {ID: "bad"}}
	c := &Common{ModelMap: map[string]string{"x": "a", "claude-*": "b", "claude-opus-*": "gone", "a2": "bad", "b": "a"}, ExcludeModels: []string{"bad", "claude-no*"}}
	s := NewModelScope(c, listed)
	c.ModelMap["x"], c.ExcludeModels[0] = "gone", "a" // 编好以后不受影响
	for in, want := range map[string]struct {
		up string
		ok bool
	}{
		"a": {"a", true}, "x": {"a", true}, "claude-1": {"b", true}, // claude-1 → b，不再接着换成 a
		"claude-opus-5": {"gone", false}, "claude-no1": {"b", false}, "a2": {"bad", false}, "bad": {"bad", false}, "zz": {"zz", false},
	} {
		if up, ok := s.Resolve(in); up != want.up || ok != want.ok || s.Accepts(in) != ok {
			t.Errorf("%s → %s %v，要 %+v", in, up, ok, want)
		}
	}
	got := s.List()
	if ids(got) != "a b x" || !got[2].Created.Equal(at) {
		t.Errorf("List：%v", got)
	}

	w := NewModelScope(&Common{Models: []string{"gpt-*", "solo"}, ModelMap: map[string]string{"m": "gpt-9", "n": "other"}}, []convert.Model{{ID: "gpt-1"}, {ID: "a"}})
	if !w.Accepts("gpt-77") || !w.Accepts("m") || w.Accepts("n") || w.Accepts("a") || ids(w.List()) != "gpt-1 m solo" {
		t.Errorf("白名单：%v", w.List())
	}
	if e := NewModelScope(&Common{}, nil); e.Accepts("a") || len(e.List()) != 0 {
		t.Error("没有清单也没有白名单时什么都不接")
	}
}

func ids(ms []convert.Model) string {
	s := ""
	for i, m := range ms {
		if i > 0 {
			s += " "
		}
		s += m.ID
	}
	return s
}

// 核心解析好的名字不再映射；直通时名字没变就不解析请求体。
func TestUpstreamModelOnce(t *testing.T) {
	c := &Common{ModelMap: map[string]string{"a": "b", "b": "c"}}
	body := []byte(`{"model":"a", "x":1}`)
	a := &convert.Attempt{Model: "b", Client: convert.ClientInfo{Model: "a"}}
	if UpstreamModel(a, c, "a") != "b" || PassModel(a, c, body) != "b" {
		t.Error("解析好的名字又映射了一次")
	}
	if got := PassModel(&convert.Attempt{Model: "a", Client: a.Client}, c, body); got != "" {
		t.Errorf("名字没变：%q", got)
	}
	un := &convert.Attempt{}
	if UpstreamModel(un, c, "a") != "b" || PassModel(un, c, body) != "b" || PassModel(un, c, []byte(`{"model":"z"}`)) != "" || PassModel(un, c, []byte(`x`)) != "" {
		t.Error("没解析好时按 model_map 换一次")
	}
	if got := string(SetBodyModel(body, "b")); got != `{"model":"b", "x":1}` {
		t.Error(got)
	}
	if got := SetBodyModel(body, "a"); &got[0] != &body[0] {
		t.Error("名字一样要原样返回")
	}
}

type tiered map[string]bool

func (tiered) RouteClient() string { return "cli" }
func (m tiered) RouteTarget(model, effort string) (string, bool) {
	k := model + "-" + effort
	return k, m[k]
}

func TestRouteKeys(t *testing.T) {
	opts := []RouteKeyExpander{tiered{"g-low": true, "g-high": true}, tiered{"g-high": true, "g-xhigh": true}}
	for _, x := range []struct {
		client, effort string
		want           []string
	}{
		{"cli", " Low ", []string{"g-low", "g", "g-xhigh", "g-high"}},
		{"cli", "", []string{"g", "g-xhigh", "g-high", "g-low"}},
		{"cli", "none", []string{"g", "g-low", "g-high", "g-xhigh"}},
		{"cli", "medium", []string{"g", "g-xhigh", "g-high", "g-low"}},
		{"other", "low", []string{"g"}},
		{"", "low", []string{"g"}},
	} {
		if got := RouteKeys(x.client, convert.ClientInfo{Model: "g", Effort: x.effort}, opts); !slices.Equal(got, x.want) {
			t.Errorf("%s %q：%v，要 %v", x.client, x.effort, got, x.want)
		}
	}
}

// 选中完整档位的候选键以后，上游名是这个键的映射结果，不是原名的；这个档位没有号接才退到原名、别的档位。
func TestTierKeyResolvesItself(t *testing.T) {
	c := &Common{ModelMap: map[string]string{"g": "g-low"}}
	x := []RouteKeyExpander{tiered{"g-low": true, "g-high": true}}
	pick := func(s *ModelScope, effort string) (key, up string) {
		for _, k := range RouteKeys("cli", convert.ClientInfo{Model: "g", Effort: effort}, x) {
			if up, ok := s.Resolve(k); ok {
				return k, up
			}
		}
		return "", ""
	}
	both := NewModelScope(c, []convert.Model{{ID: "g-low"}, {ID: "g-high"}})
	if k, up := pick(both, "high"); k != "g-high" || up != "g-high" {
		t.Errorf("有这个档位：%s → %s", k, up)
	}
	if k, up := pick(NewModelScope(c, []convert.Model{{ID: "g-low"}}), "high"); k != "g" || up != "g-low" {
		t.Errorf("缺这个档位，退到原名的映射：%s → %s", k, up)
	}
	if k, up := pick(NewModelScope(&Common{}, []convert.Model{{ID: "g-low"}}), "high"); k != "g-low" || up != "g-low" {
		t.Errorf("缺这个档位、没有映射，降级：%s → %s", k, up)
	}
	// 档位键自己写了映射时按它的
	c.ModelMap["g-high"] = "h2"
	if k, up := pick(NewModelScope(c, []convert.Model{{ID: "h2"}}), "high"); k != "g-high" || up != "h2" {
		t.Errorf("档位键的映射：%s → %s", k, up)
	}
}

func TestOtherAccountExpansion(t *testing.T) {
	s := NewModelScope(&Common{Models: []string{"*"}, ExcludeModels: []string{"g"}}, nil)
	if s.AcceptsExpanded(tiered{"g-high": true}, "g", "g-high") {
		t.Fatal("不能用别的号的档位绕过本号排除项")
	}
	s = NewModelScope(&Common{Models: []string{"*"}, ModelMap: map[string]string{"g": "other"}}, nil)
	if s.AcceptsExpanded(tiered{}, "g", "g-high") {
		t.Fatal("不能用别的号的档位绕过本号映射")
	}
}

func TestListForTieredClient(t *testing.T) {
	x := tiered{"g-low": true, "g-max": true}
	s := NewModelScope(&Common{}, []convert.Model{{ID: "g-low"}, {ID: "g-max"}})
	if got := ids(s.ListFor("cli", x)); got != "g g-low g-max" {
		t.Fatal(got)
	}
	if got := ids(s.ListFor("other", x)); got != "g-low g-max" {
		t.Fatal(got)
	}
	if b, e, ok := SplitEffort("g-max"); !ok || b != "g" || e != "max" {
		t.Fatal(b, e, ok)
	}
}
