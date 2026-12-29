package errtab

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"rosetta/sdk/convert"
)

var presets = map[string]Preset{
	"usage_limit": func(f Facts) convert.Signal {
		until := f.ResetAt
		if until.IsZero() {
			until = f.Now.Add(time.Hour)
		}
		return convert.Signal{Then: convert.RetryOther, EjectUntil: until}
	},
	"retry_after": func(f Facts) convert.Signal { return convert.Signal{Then: convert.RetrySame, Times: 1, Wait: f.Wait} },
	"credential_invalid": func(Facts) convert.Signal {
		return convert.Signal{Then: convert.RetrySame, Times: 1, CredentialInvalid: true}
	},
	"return": func(Facts) convert.Signal { return convert.Signal{Then: convert.Return} },
}

// 设计稿 6.3 的例子表：优先级和行的先后无关。
func TestLookup(t *testing.T) {
	tab, err := Load([]Row{
		{Status: 401, Signal: "credential_invalid"},
		{Code: "context_length_exceeded", Signal: "return"},
		{Status: 429, Code: "usage_limit_reached", Signal: "usage_limit"},
		{Status: 429, Signal: "retry_after"},
	}, presets)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		status int
		code   string
		want   string
	}{
		{429, "usage_limit_reached", "usage_limit"},
		{429, "rate_limit_exceeded", "retry_after"},
		{401, "", "credential_invalid"},
		{413, "context_length_exceeded", "return"},
		{429, "context_length_exceeded", "return"}, // 只写错误码的排在只写状态码的前面
		{500, "x", ""},
	} {
		if got := tab.Lookup(c.status, c.code).Signal; got != c.want {
			t.Errorf("%d %q：查到 %q，要 %q", c.status, c.code, got, c.want)
		}
	}
	now := time.Unix(1763600000, 0)
	s, ok := tab.Signal(429, "usage_limit_reached", presets, Facts{Now: now})
	if !ok || s.Then != convert.RetryOther || !s.EjectUntil.Equal(now.Add(time.Hour)) || s.Reason != "usage_limit" {
		t.Fatalf("信号不对：%+v", s)
	}
}

// 加载时拒绝：两个键都空、同一组键重复、预设名没登记。
func TestLoadRejects(t *testing.T) {
	_, err := Load([]Row{
		{Signal: "return"},
		{Status: 401, Signal: "credential_invalid"},
		{Status: 401, Signal: "return"},
		{Status: 400, Code: "x", Signal: "strip_thinking"},
	}, presets)
	if err == nil {
		t.Fatal("要拒绝")
	}
	for _, want := range []string{"errors[0]：status、code 至少写一个", "errors[2]：status 401", `errors[3]：信号预设 "strip_thinking" 没登记`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("错误里没有 %q：%v", want, err)
		}
	}
}

// 分层按行合并：同一组键被代替，新键加在后面，别的行留着；原来的切片不被改动。
func TestRowsMerge(t *testing.T) {
	base := Rows{
		{Status: 401, Signal: "credential_invalid"},
		{Status: 429, Code: "usage_limit_reached", Signal: "usage_limit"},
		{Status: 429, Signal: "retry_after"},
	}
	keep := append(Rows(nil), base...)
	rs := base
	if err := yaml.Unmarshal([]byte(`
- {status: 429, signal: return}
- {status: 529, signal: retry_after, cooldown: 60}
`), &rs); err != nil {
		t.Fatal(err)
	}
	want := Rows{
		{Status: 401, Signal: "credential_invalid"},
		{Status: 429, Code: "usage_limit_reached", Signal: "usage_limit"},
		{Status: 429, Signal: "return"},
		{Status: 529, Signal: "retry_after", Cooldown: 60},
	}
	if !reflect.DeepEqual(rs, want) {
		t.Fatalf("合并结果 %+v，要 %+v", rs, want)
	}
	if !reflect.DeepEqual(base, keep) {
		t.Fatalf("原来的行被改了：%+v", base)
	}
	tab, err := Load(rs, presets)
	if err != nil {
		t.Fatal(err)
	}
	if got := tab.Lookup(429, "").Signal; got != "return" {
		t.Fatalf("429 查到 %q，要 return（signal: return 让默认行失效）", got)
	}
	if got := tab.Lookup(401, "").Signal; got != "credential_invalid" {
		t.Fatalf("401 查到 %q，默认行应该留着", got)
	}
}

// 删除标记（v5-detail）：delete: true 删掉上一层同一组键的行；改键 = 删旧键 + 加新键；没删到东西的标记不进表。
// 删掉 429+usage_limit_reached 以后，429 带这个错误码落到只写状态码的那一行（signal: return 做不到这一点）。
func TestRowsDelete(t *testing.T) {
	base := Rows{
		{Status: 401, Signal: "credential_invalid"},
		{Status: 429, Code: "usage_limit_reached", Signal: "usage_limit"},
		{Status: 429, Signal: "retry_after"},
	}
	rs := base
	if err := yaml.Unmarshal([]byte(`
- {status: 429, code: usage_limit_reached, delete: true}
- {status: 401, delete: true}
- {status: 403, signal: credential_invalid}
- {status: 999, delete: true}
`), &rs); err != nil {
		t.Fatal(err)
	}
	want := Rows{{Status: 429, Signal: "retry_after"}, {Status: 403, Signal: "credential_invalid"}}
	if !reflect.DeepEqual(rs, want) {
		t.Fatalf("合并结果 %+v，要 %+v", rs, want)
	}
	tab, err := Load(append(rs, Row{Status: 1, Delete: true}), presets)
	if err != nil {
		t.Fatal(err)
	}
	if got := tab.Lookup(429, "usage_limit_reached").Signal; got != "retry_after" {
		t.Fatalf("删掉的行不该再查到：%q", got)
	}
	if got := tab.Lookup(401, "").Signal; got != "" {
		t.Fatalf("401 删掉了：%q", got)
	}
}

// 合并不放过写错的行：不认识的字段、同一层里同一组键写两次都报错，行号是原文里的。
func TestRowsMergeReject(t *testing.T) {
	for _, c := range []struct{ yaml, want string }{
		{"- {status: 429, signal: return}\n- {status: 429, sigal: return}\n", "第 2 行：错误表的行没有字段 \"sigal\""},
		{"- {status: 429, signal: return}\n- {status: 429, signal: retry_after}\n", "第 2 行：status 429、code \"\" 这一组写了两次"},
	} {
		rs := Rows{{Status: 401, Signal: "credential_invalid"}}
		err := yaml.Unmarshal([]byte(c.yaml), &rs)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q：错误 %v，要含 %q", c.yaml, err, c.want)
		}
	}
}
