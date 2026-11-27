package codex

import (
	"reflect"
	"testing"

	"rosetta/sdk/opt"
)

// 用户只写一行时，默认表（official.yaml）别的行都还在；加载两次结果一样，说明默认表没被改。
func TestErrorsMergeWithDefaults(t *testing.T) {
	n := len(Defaults().Errors)
	load := func() *Options {
		o, err := opt.Load(Defaults(), []byte(`errors: [{status: 503, signal: return}, {status: 418, signal: retry_other}]`))
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	a, b := load(), load()
	if !reflect.DeepEqual(a.Errors, b.Errors) {
		t.Fatal("加载两次结果不同：默认表被改了")
	}
	if got, want := len(a.Errors), n+1; got != want {
		t.Fatalf("合并后 %d 行，要 %d 行（默认行 + 1 个新键）", got, want)
	}
	for _, c := range []struct {
		status int
		code   string
		want   string
	}{
		{429, "usage_limit_reached", "usage_limit"}, // 默认行留着
		{500, "", "retry_other"},                    // 默认行留着
		{503, "", "return"},                         // 同一组键被代替
		{418, "", "retry_other"},                    // 新键
	} {
		if got := a.Lookup(c.status, c.code).Signal; got != c.want {
			t.Errorf("%d %q：查到 %q，要 %q", c.status, c.code, got, c.want)
		}
	}
	for _, r := range Defaults().Errors {
		if r.Status == 503 && r.Code == "" && r.Signal != "retry_other" {
			t.Fatalf("默认表的 503 被改成了 %q", r.Signal)
		}
	}
}
