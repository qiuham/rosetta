package codex

import (
	"testing"
	"time"

	"rosetta/sdk/convert"
	"rosetta/sdk/llm"
)

// 默认错误表（official.yaml）：号停用、402/403 冷却 30 分钟、5xx 换号不冷却、带说明的 429、
// 401 刷新过还失效冷却 30 分钟、Retry-After 超过上限交给核心；不带说明的 429 指数退避、只冷却 1 秒起。错误体是合成的。
func TestDefaultErrorsStep3(t *testing.T) {
	now := time.Unix(1763600000, 0)
	c := &defaultOptions.Common
	cases := []struct {
		name   string
		status int
		hdr    convert.Header
		body   string
		marks  []string
		then   convert.Then
		eject  time.Duration
		wait   time.Duration
		reason string
	}{
		{"账号停用", 401, nil, `{"error":{"message":"Your OpenAI account has been deactivated","type":"invalid_request_error","code":"account_deactivated"}}`,
			nil, convert.RetryOther, convert.MaxEject, 0, "disable: account_deactivated"},
		{"工作区停用", 402, nil, `{"detail":{"code":"deactivated_workspace"}}`, nil, convert.RetryOther, convert.MaxEject, 0, "disable: deactivated_workspace"},
		{"402", 402, nil, `{"detail":{"code":"payment_required"}}`, nil, convert.RetryOther, 30 * time.Minute, 0, llm.PresetCooldown},
		{"403 按 Retry-After", 403, convert.Header{{Name: "Retry-After", Value: "120"}}, `<html>cloudflare</html>`, nil, convert.RetryOther, 2 * time.Minute, 0, llm.PresetCooldown},
		{"403", 403, nil, `<html>cloudflare</html>`, nil, convert.RetryOther, 30 * time.Minute, 0, llm.PresetCooldown},
		{"500", 500, nil, `{"error":{"type":"server_error","message":"boom"}}`, nil, convert.RetryOther, 0, 0, "codex.overloaded"},
		{"502", 502, nil, ``, nil, convert.RetryOther, 0, 0, "codex.overloaded"},
		{"504", 504, nil, ``, nil, convert.RetryOther, 0, 0, "codex.overloaded"},
		{"模型满载", 429, convert.Header{{Name: "Retry-After", Value: "3"}}, `{"error":{"code":"model_is_at_capacity","message":"x"}}`,
			nil, convert.RetrySame, 0, 3 * time.Second, "codex.429-transient"},
		{"401 第一次刷新", 401, nil, `{"error":{"code":"token_expired"}}`, nil, convert.RetrySame, 0, 0, "codex.401"},
		{"401 刷新过还失效", 401, nil, `{"error":{"code":"token_expired"}}`, []string{llm.MarkRefreshed}, convert.RetryOther, 30 * time.Minute, 0, "codex.401"},
		{"不带说明的 429", 429, nil, `{"error":{"message":"Too Many Requests"}}`, nil, convert.RetryOther, time.Second, 0, llm.PresetCooldownBackoff},
	}
	for _, x := range cases {
		s := classify(c, x.status, x.hdr, []byte(x.body), now, x.marks)
		var eject time.Duration
		if !s.EjectUntil.IsZero() {
			eject = s.EjectUntil.Sub(now)
		}
		if s.Then != x.then || eject != x.eject || s.Wait != x.wait || s.Reason != x.reason {
			t.Errorf("%s：%+v（摘除 %v）", x.name, s, eject)
		}
	}
}
