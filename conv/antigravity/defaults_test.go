package antigravity

import (
	"testing"
	"time"

	"rosetta/sdk/convert"
	"rosetta/sdk/llm"
	"rosetta/sdk/opt"
)

// 默认错误表（official.yaml）：封号停用、额度用完按 RetryInfo 冷却、限流按 RetryInfo 等、容量满、401 刷新过再失效冷却 30 分钟；
// 没有 details 的 429 照旧回错、不换号。错误体是合成的（形状照 CPA 的测试和 Google 的 google.rpc 文档）。
func TestDefaultErrors(t *testing.T) {
	now := time.Unix(1763600000, 0)
	info := func(reason string) string {
		return `{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"` + reason + `","domain":"cloudcode-pa.googleapis.com"}`
	}
	retry := `{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"42.5s"}`
	body := func(code int, status, details string) []byte {
		return []byte(`{"error":{"code":` + itoa(code) + `,"message":"m","status":"` + status + `","details":[` + details + `]}}`)
	}
	cases := []struct {
		name   string
		status int
		body   []byte
		marks  []string
		then   convert.Then
		eject  time.Duration // 0 表示不摘除
		wait   time.Duration
		reason string
	}{
		{"TOS_VIOLATION", 403, body(403, "PERMISSION_DENIED", info("TOS_VIOLATION")), nil, convert.RetryOther, convert.MaxEject, 0, "disable: TOS_VIOLATION"},
		{"VALIDATION_REQUIRED", 403, body(403, "PERMISSION_DENIED", info("VALIDATION_REQUIRED")), nil, convert.RetryOther, convert.MaxEject, 0, "disable: VALIDATION_REQUIRED"},
		{"UNSUPPORTED_CLIENT", 400, body(400, "FAILED_PRECONDITION", info("UNSUPPORTED_CLIENT")), nil, convert.RetryOther, convert.MaxEject, 0, "disable: UNSUPPORTED_CLIENT"},
		{"额度用完按 RetryInfo", 429, body(429, "RESOURCE_EXHAUSTED", info("QUOTA_EXHAUSTED")+","+retry), nil, convert.RetryOther, 42500 * time.Millisecond, 0, llm.PresetUsageLimit},
		{"额度用完按 quotaResetDelay", 429, body(429, "RESOURCE_EXHAUSTED",
			`{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"QUOTA_EXHAUSTED","metadata":{"quotaResetDelay":"2h3m"}}`),
			nil, convert.RetryOther, 2*time.Hour + 3*time.Minute, 0, llm.PresetUsageLimit},
		{"额度用完没给时长", 429, body(429, "RESOURCE_EXHAUSTED", info("QUOTA_EXHAUSTED")), nil, convert.RetryOther, time.Hour, 0, llm.PresetUsageLimit},
		{"限流按 RetryInfo 等", 429, body(429, "RESOURCE_EXHAUSTED", info("RATE_LIMIT_EXCEEDED")+","+retry), nil, convert.RetrySame, 0, 42500 * time.Millisecond, llm.PresetRetryAfter},
		{"容量满", 503, body(503, "UNAVAILABLE", info("MODEL_CAPACITY_EXHAUSTED")), nil, convert.RetrySame, 0, time.Second, llm.PresetRetryAfter},
		{"没有 details 的 429", 429, []byte(`{"error":{"code":429,"status":"RESOURCE_EXHAUSTED"}}`), nil, convert.Return, 0, 0, reasonBare429},
		{"401 刷新过还失效", 401, []byte(`{"error":{"code":401,"status":"UNAUTHENTICATED"}}`), []string{llm.MarkRefreshed}, convert.RetryOther, 30 * time.Minute, 0, llm.PresetCredentialInvalid},
	}
	for _, c := range cases {
		s := classify(c.status, nil, c.body, testOpts(t), now, c.marks)
		var eject time.Duration
		if !s.EjectUntil.IsZero() {
			eject = s.EjectUntil.Sub(now)
		}
		if s.Then != c.then || eject != c.eject || s.Wait != c.wait || s.Reason != c.reason {
			t.Errorf("%s：%+v（摘除 %v）", c.name, s, eject)
		}
	}
	// Retry-After 头（没有 RetryInfo 时）
	h := convert.Header{{Name: "Retry-After", Value: "7"}}
	if s := classify(429, h, body(429, "RESOURCE_EXHAUSTED", info("RATE_LIMIT_EXCEEDED")), testOpts(t), now, nil); s.Wait != 7*time.Second {
		t.Errorf("Retry-After：%+v", s)
	}
}

// VALIDATION_REQUIRED 停用还是冷却能在 YAML 里改（上游的 options；errors 是整张换）：改成冷却 30 分钟换号。
func TestValidationRequiredConfigurable(t *testing.T) {
	now := time.Unix(1763600000, 0)
	o, err := opt.Load(Defaults(), []byte(`errors:
  - {code: VALIDATION_REQUIRED, signal: cooldown, cooldown: 1800}
`))
	if err != nil {
		t.Fatal(err)
	}
	b := []byte(`{"error":{"code":403,"status":"PERMISSION_DENIED","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"VALIDATION_REQUIRED"}]}}`)
	if s := classify(403, nil, b, o, now, nil); s.Then != convert.RetryOther || !s.EjectUntil.Equal(now.Add(30*time.Minute)) || s.Reason != llm.PresetCooldown {
		t.Errorf("%+v", s)
	}
}
