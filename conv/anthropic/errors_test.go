package anthropic

import (
	"strconv"
	"testing"
	"time"

	"rosetta/sdk/convert"
	"rosetta/sdk/llm"
	"rosetta/sdk/opt"
)

// 报告“要用户定的事”里属于 Anthropic 的两件能在 YAML 里改（上游的 options，第 2 层；errors 是整张换）：
// 不带头的 429 改成同号等一次，529 改成冷却 60 秒。
func TestErrorsConfigurable(t *testing.T) {
	now := time.Unix(1763600000, 0)
	o, err := opt.Load(SubDefaults(), []byte(`errors:
  - {status: 429, code: window_rejected, signal: usage_limit}
  - {status: 429, code: has_retry_after, signal: retry_after}
  - {status: 429, signal: retry_after}
  - {status: 529, signal: cooldown, cooldown: 60}
`))
	if err != nil {
		t.Fatal(err)
	}
	rate := []byte(`{"type":"error","error":{"type":"rate_limit_error","message":"Error"}}`)
	if s := signal(&o.Common, &convert.Attempt{Now: now})(429, nil, rate); s.Then != convert.RetrySame || s.Wait != time.Second {
		t.Errorf("不带头的 429：%+v", s)
	}
	if s := signal(&o.Common, &convert.Attempt{Now: now})(529, nil, nil); s.Then != convert.RetryOther || !s.EjectUntil.Equal(now.Add(time.Minute)) {
		t.Errorf("529：%+v", s)
	}
}

// 默认错误表（official.yaml，anthropic-sub、anthropic-key 共用）：401 刷新、刷新过冷却 30 分钟；403 冷却 30 分钟；
// 额度窗口被拒的 429 冷却到重置时刻（取被拒窗口里最晚的）；只有 Retry-After 的 429 同号等；什么都没有的 429 指数退避；
// 529、5xx 换号不冷却；组织被停用的文字算停用。错误体、头是合成的。
func TestDefaultErrors(t *testing.T) {
	now := time.Unix(1763600000, 0)
	unix := func(d time.Duration) string { return strconv.FormatInt(now.Add(d).Unix(), 10) }
	rate := `{"type":"error","error":{"type":"rate_limit_error","message":"Error"}}`
	for _, o := range []*llm.Common{&subDefaults.Common, func() *llm.Common { k := KeyDefaults(); _ = k.Validate(); return &k.Common }()} {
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
			{"401", 401, nil, `{"type":"error","error":{"type":"authentication_error","message":"x"}}`, nil, convert.RetrySame, 0, 0, llm.PresetCredentialInvalid},
			{"401 刷新过", 401, nil, `{"type":"error","error":{"type":"authentication_error","message":"x"}}`, []string{llm.MarkRefreshed},
				convert.RetryOther, 30 * time.Minute, 0, llm.PresetCredentialInvalid},
			{"403", 403, nil, `{"type":"error","error":{"type":"permission_error","message":"x"}}`, nil, convert.RetryOther, 30 * time.Minute, 0, llm.PresetCooldown},
			{"5 小时窗口被拒", 429, convert.Header{{Name: "anthropic-ratelimit-unified-status", Value: "rejected"},
				{Name: "anthropic-ratelimit-unified-5h-status", Value: "rejected"}, {Name: "anthropic-ratelimit-unified-5h-reset", Value: unix(2 * time.Hour)},
				{Name: "anthropic-ratelimit-unified-7d-status", Value: "allowed"}, {Name: "anthropic-ratelimit-unified-7d-reset", Value: unix(90 * time.Hour)},
				{Name: "anthropic-ratelimit-unified-reset", Value: unix(2 * time.Hour)}}, rate, nil, convert.RetryOther, 2 * time.Hour, 0, llm.PresetUsageLimit},
			{"两个窗口都被拒取晚的", 429, convert.Header{{Name: "anthropic-ratelimit-unified-5h-status", Value: "rejected"},
				{Name: "anthropic-ratelimit-unified-5h-reset", Value: unix(2 * time.Hour)},
				{Name: "anthropic-ratelimit-unified-7d-status", Value: "rejected"}, {Name: "anthropic-ratelimit-unified-7d-reset", Value: unix(50 * time.Hour)}},
				rate, nil, convert.RetryOther, 50 * time.Hour, 0, llm.PresetUsageLimit},
			{"超额计费周期的边界不用", 429, convert.Header{{Name: "anthropic-ratelimit-unified-status", Value: "rejected"},
				{Name: "anthropic-ratelimit-unified-reset", Value: unix(200 * time.Hour)}, {Name: "anthropic-ratelimit-unified-overage-reset", Value: unix(200 * time.Hour)},
				{Name: "anthropic-ratelimit-unified-representative-claim", Value: "overage"}, {Name: "Retry-After", Value: "5"}},
				rate, nil, convert.RetrySame, 0, 5 * time.Second, llm.PresetRetryAfter},
			{"只有 Retry-After", 429, convert.Header{{Name: "Retry-After", Value: "12"}}, rate, nil, convert.RetrySame, 0, 12 * time.Second, llm.PresetRetryAfter},
			{"什么都没给的 429", 429, convert.Header{{Name: "x-should-retry", Value: "true"}}, rate, nil, convert.RetryOther, time.Second, 0, llm.PresetCooldownBackoff},
			{"529", 529, nil, `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`, nil, convert.RetryOther, 0, 0, llm.PresetRetryOther},
			{"500", 500, nil, `{"type":"error","error":{"type":"api_error","message":"x"}}`, nil, convert.RetryOther, 0, 0, llm.PresetRetryOther},
			{"组织停用", 400, nil, `{"type":"error","error":{"type":"invalid_request_error","message":"This organization has been disabled."}}`, nil,
				convert.RetryOther, convert.MaxEject, 0, "disable: This organization has been disabled"},
			{"别的 400 回错", 400, nil, `{"type":"error","error":{"type":"invalid_request_error","message":"bad"}}`, nil, convert.Return, 0, 0, ""},
		}
		for _, x := range cases {
			s := signal(o, &convert.Attempt{Now: now, Marks: x.marks})(x.status, x.hdr, []byte(x.body))
			var eject time.Duration
			if !s.EjectUntil.IsZero() {
				eject = s.EjectUntil.Sub(now)
			}
			if s.Then != x.then || eject != x.eject || s.Wait != x.wait || s.Reason != x.reason {
				t.Errorf("%s：%+v（摘除 %v）", x.name, s, eject)
			}
		}
	}
}
