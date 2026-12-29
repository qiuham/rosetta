package antigravity

import (
	"strings"
	"testing"
	"time"

	"rosetta/sdk/convert"
	"rosetta/sdk/errtab"
	"rosetta/sdk/llm"
	"rosetta/sdk/opt"
)

func TestClassify(t *testing.T) {
	now := time.Unix(1763600000, 0)
	o, err := opt.Load(Defaults(), []byte(`errors:
  - {status: 401, signal: credential_invalid}
  - {status: 429, code: RATE_LIMIT_EXCEEDED, signal: retry_after}
  - {code: UNAVAILABLE, signal: retry_other}
`))
	if err != nil {
		t.Fatal(err)
	}
	ge := func(status, details string) string {
		b := `{"error":{"code":429,"message":"m","status":"` + status + `"`
		if details != "" {
			b += `,"details":` + details
		}
		return b + `}}`
	}
	cases := []struct {
		name   string
		status int
		body   string
		want   convert.Signal
	}{
		{"没有 details 的 429", 429, ge("RESOURCE_EXHAUSTED", ""), convert.Signal{Then: convert.Return, Reason: reasonBare429}},
		{"details 是空数组", 429, ge("RESOURCE_EXHAUSTED", `[]`), convert.Signal{Then: convert.Return, Reason: reasonBare429}},
		{"details 是空对象", 429, ge("RESOURCE_EXHAUSTED", `{}`), convert.Signal{Then: convert.Return, Reason: reasonBare429}},
		{"details 是 null", 429, ge("RESOURCE_EXHAUSTED", `null`), convert.Signal{Then: convert.Return, Reason: reasonBare429}},
		{"不是 JSON 的 429", 429, `<html>`, convert.Signal{Then: convert.Return, Reason: reasonBare429}},
		{"带 details 的 429 查表", 429, ge("RESOURCE_EXHAUSTED", `[{"reason":"RATE_LIMIT_EXCEEDED"}]`),
			convert.Signal{Then: convert.RetrySame, Times: 1, Wait: time.Second, Reason: llm.PresetRetryAfter}},
		{"带 details、表里没有：按 429 退避", 429, ge("RESOURCE_EXHAUSTED", `[{"reason":"SOME_NEW_REASON"}]`),
			convert.Signal{Then: convert.RetryOther, Reason: llm.PresetCooldownBackoff}},
		{"外面套数组的 429 也查表", 429, "[" + ge("RESOURCE_EXHAUSTED", `[{"reason":"RATE_LIMIT_EXCEEDED"}]`) + "]",
			convert.Signal{Then: convert.RetrySame, Times: 1, Wait: time.Second, Reason: llm.PresetRetryAfter}},
		{"429 模型容量满：按 RetryInfo 等", 429, ge("RESOURCE_EXHAUSTED", `[{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"1s"},{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"MODEL_CAPACITY_EXHAUSTED"}]`),
			convert.Signal{Then: convert.RetrySame, Times: 1, Wait: time.Second, Reason: llm.PresetRetryAfter}},
		{"401 刷新", 401, `{"error":{"code":401,"status":"UNAUTHENTICATED"}}`,
			convert.Signal{Then: convert.RetrySame, Times: 1, CredentialInvalid: true, Reason: llm.PresetCredentialInvalid}},
		{"按 error.status 查", 503, `{"error":{"code":503,"status":"UNAVAILABLE"}}`, convert.Signal{Then: convert.RetryOther, Reason: llm.PresetRetryOther}},
		{"别的 5xx 回错", 500, `{"error":{"code":500,"status":"INTERNAL"}}`, convert.Signal{Then: convert.Return}},
	}
	for _, c := range cases {
		got := classify(c.status, nil, []byte(c.body), o, now, nil)
		zeroEject := c.want.Reason != llm.PresetCooldownBackoff
		if got.Then != c.want.Then || got.Times != c.want.Times || got.Wait != c.want.Wait || got.Reason != c.want.Reason ||
			got.CredentialInvalid != c.want.CredentialInvalid ||
			(zeroEject && !got.EjectUntil.IsZero()) || (!zeroEject && !got.EjectUntil.Equal(now.Add(time.Second))) {
			t.Errorf("%s：%+v", c.name, got)
		}
	}
	// 默认选项：401 刷新。
	if s := classify(401, nil, nil, testOpts(t), now, nil); !s.CredentialInvalid || s.Reason != llm.PresetCredentialInvalid {
		t.Errorf("默认的 401：%+v", s)
	}
}

func TestOptionsValidate(t *testing.T) {
	for _, c := range []struct{ yaml, want string }{
		{`headers: [{name: authorization, value: x}]`, "Authorization 由转换器写"},
		{`headers: [{name: Content-Type, value: x}]`, "Content-Type 由转换器写"},
		{`agy: {models: {x: {name: y}}}`, "要写 enum"},
		{`agy: {models: {x: {enum: E, thinking_level: HUGE}}}`, "thinking_level"},
		{`errors: [{status: 400, signal: strip_thinking}]`, "strip_thinking"},
		{`thinking_level: LOW`, "thinking_level"},
	} {
		if _, err := opt.Load(Defaults(), []byte(c.yaml)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s：%v", c.yaml, err)
		}
	}
	d := Defaults()
	if err := d.Validate(); err != nil {
		t.Fatal(err)
	}
	if len(d.Errors) != 12 || d.Errors[0] != (errtab.Row{Status: 401, Signal: llm.PresetCredentialInvalid, Cooldown: 1800}) ||
		len(d.SystemPrompt.Remove) != 1 || d.ClientVersion != "1.5.18" || d.MapModel("claude-opus-5-5") != "claude-opus-5-5" /* 默认值不放映射（11-26） */ ||
		d.Agy.Prompt != "agy/1.5.18/prompt.json" {
		t.Errorf("默认值：%+v", d)
	}
}

// 请求头照 agy 1.5.18 的顺序（Accept-Encoding: gzip 是 Go 标准库自己加的，agy 是 Go 写的）；转来的头、headers 选项加的排在后面。
func TestHeader(t *testing.T) {
	o, err := opt.Load(Defaults(), []byte(`client_version: 2.40.0
pass_headers: ["x-trace-*"]
headers: [{name: X-Extra, value: "1"}]
`))
	if err != nil {
		t.Fatal(err)
	}
	client := convert.Header{{Name: "X-Trace-Id", Value: "t1"}, {Name: "Accept", Value: "*/*"}}
	got := header(o, client)
	want := "Host=<槽>|User-Agent=antigravity/cli/2.40.0 (aidev_client; os_type=linux; arch=amd64; cl=1030252320; auth_method=consumer)|" +
		"Content-Length=<槽>|Authorization=<槽>|Content-Type=application/json|Accept-Encoding=gzip|X-Trace-Id=t1|X-Extra=1"
	if s := headerString(got); s != want {
		t.Errorf("请求头：\n%s\n想要\n%s", s, want)
	}
	o.ReplaceHeaders = true
	if s := headerString(header(o, nil)); strings.Contains(s, "User-Agent") {
		t.Errorf("replace_headers 时不写默认身份：%s", s)
	}
}

func headerString(h convert.Header) string {
	var s []string
	for _, f := range h {
		v := f.Value
		if f.Slot != convert.NoSlot {
			v = "<槽>"
		}
		s = append(s, f.Name+"="+v)
	}
	return strings.Join(s, "|")
}
