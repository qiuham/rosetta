package zai

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	_ "rosetta/sdk/netguard"
	"testing"
	"time"

	"rosetta/sdk/llm"
)

type rtFunc func(*http.Request) (*http.Response, error)

func (f rtFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestQuotaSupportAndFetch(t *testing.T) {
	src := QuotaSource{}
	if sup := src.QuotaSupport(llm.QuotaTarget{BaseURL: "https://open.bigmodel.cn/api/anthropic"}); sup.Supported {
		t.Fatalf("没有明确 Coding Plan 预设不该支持：%+v", sup)
	}
	if sup := src.QuotaSupport(llm.QuotaTarget{BaseURL: "https://proxy.example/api"}); sup.Supported {
		t.Fatalf("第三方地址不该支持：%+v", sup)
	}
	if sup := src.QuotaSupport(llm.QuotaTarget{BaseURL: "https://open.bigmodel.cn", Preset: "glm_coding_plan"}); sup.Supported {
		t.Fatalf("根路径不该支持：%+v", sup)
	}
	if sup := src.QuotaSupport(llm.QuotaTarget{BaseURL: "http://open.bigmodel.cn/api/anthropic", Preset: "glm_coding_plan"}); sup.Supported {
		t.Fatalf("HTTP 地址不该支持：%+v", sup)
	}
	if sup := src.QuotaSupport(llm.QuotaTarget{BaseURL: "https://open.bigmodel.cn/api/anthropic", Preset: "glm_coding_plan"}); !sup.Supported || !sup.Ready {
		t.Fatalf("智谱官方地址应支持：%+v", sup)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer key1" {
			t.Errorf("请求头：%s %s", r.URL.Path, r.Header.Get("Authorization"))
		}
		switch r.URL.Path {
		case "/api/monitor/usage/quota/limit":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 200, "success": true,
				"data": map[string]any{
					"level": "pro",
					"limits": []map[string]any{
						{"type": "TOKENS_LIMIT", "unit": 3, "number": 5, "percentage": 10, "nextResetTime": int64(1798624900916)},
						{"type": "CREDIT_LIMIT", "unit": 3, "number": 5, "percentage": 25, "nextResetTime": int64(1798624900916)},
						{"type": "CREDIT_LIMIT", "unit": 6, "number": 1, "usage": 60000, "currentValue": 30000, "nextResetTime": int64(1798712153984)},
						{"type": "TIME_LIMIT", "unit": 5, "number": 1, "percentage": 90},
					},
				},
			})
		case "/api/biz/subscription/list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 200, "success": true,
				"data": []map[string]any{
					{"status": "EXPIRED", "valid": "2025-01-01", "inCurrentPeriod": false},
					{"status": "VALID", "valid": "2026-02-12 16:55:13-2026-03-12 16:55:13", "nextRenewTime": "2026-02-12", "inCurrentPeriod": true},
				},
			})
		default:
			t.Errorf("意外路径 %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	client := &http.Client{Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
		cp := r.Clone(r.Context())
		cp.URL.Scheme, cp.URL.Host = u.Scheme, u.Host
		return http.DefaultTransport.RoundTrip(cp)
	})}
	got, err := src.FetchQuota(context.Background(), client, llm.QuotaTarget{BaseURL: "https://open.bigmodel.cn/api/anthropic", Preset: "glm_coding_plan", APIKey: "key1", Now: time.Unix(1000, 0)})
	if err != nil {
		t.Fatal(err)
	}
	if got.Plan != "Pro" || len(got.Windows) != 2 || got.Windows[0].Minutes != 300 || got.Windows[0].UsedPercent != 25 || got.Windows[1].Minutes != 10080 || got.Windows[1].UsedPercent != 50 {
		t.Fatalf("解析结果：%+v", got)
	}
	if got.Windows[0].ResetAt != 1798624900 || got.Windows[1].ResetAt != 1798712153 {
		t.Fatalf("重置时间：%+v", got.Windows)
	}
	wantUntil := time.Date(2026, 3, 12, 16, 55, 13, 0, time.FixedZone("CST", 8*3600))
	if !got.SubscriptionUntilKnown || !got.SubscriptionUntil.Equal(wantUntil) {
		t.Fatalf("订阅到期：%+v %v", got.SubscriptionUntil, got.SubscriptionUntilKnown)
	}
}

// 订阅接口失败不影响额度；valid 只有单日期时用它，没有时用 nextRenewTime。
func TestSubscriptionUntilOptional(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/monitor/usage/quota/limit":
			_, _ = w.Write([]byte(`{"code":200,"success":true,"data":{"level":"lite","limits":[{"type":"TOKENS_LIMIT","unit":3,"number":5,"percentage":1,"nextResetTime":1798624900916}]}}`))
		case "/api/biz/subscription/list":
			http.Error(w, "boom", http.StatusInternalServerError)
		}
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	client := &http.Client{Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
		cp := r.Clone(r.Context())
		cp.URL.Scheme, cp.URL.Host = u.Scheme, u.Host
		return http.DefaultTransport.RoundTrip(cp)
	})}
	src := QuotaSource{}
	got, err := src.FetchQuota(context.Background(), client, llm.QuotaTarget{BaseURL: "https://api.z.ai/api/anthropic", Preset: "glm_coding_plan", APIKey: "key1"})
	if err != nil || got.Plan != "Lite" || got.SubscriptionUntilKnown || !got.SubscriptionUntil.IsZero() {
		t.Fatalf("订阅接口失败：%+v %v", got, err)
	}
	if d := zaiParseDate("2026-12-17"); d.Format("2006-01-02") != "2026-12-17" {
		t.Fatalf("单日期：%v", d)
	}
	if d := zaiParseDate("2026-02-12 16:55:13-2026-03-12 16:55:13"); d.Format("2006-01-02 15:04:05") != "2026-03-12 16:55:13" {
		t.Fatalf("区间取结束：%v", d)
	}
	// 只有过期/无效订阅时不能拿第一条的日期当当前到期。
	expired := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/monitor/usage/quota/limit":
			_, _ = w.Write([]byte(`{"code":200,"success":true,"data":{"level":"lite","limits":[{"type":"TOKENS_LIMIT","unit":3,"number":5,"percentage":1}]}}`))
		case "/api/biz/subscription/list":
			_, _ = w.Write([]byte(`{"code":200,"success":true,"data":[{"status":"EXPIRED","valid":"2025-01-01","nextRenewTime":"2025-01-01","inCurrentPeriod":true}]}`))
		}
	}))
	defer expired.Close()
	eu, _ := url.Parse(expired.URL)
	eclient := &http.Client{Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
		cp := r.Clone(r.Context())
		cp.URL.Scheme, cp.URL.Host = eu.Scheme, eu.Host
		return http.DefaultTransport.RoundTrip(cp)
	})}
	egot, err := src.FetchQuota(context.Background(), eclient, llm.QuotaTarget{BaseURL: "https://api.z.ai/api/anthropic", Preset: "glm_coding_plan", APIKey: "key1"})
	if err != nil || egot.SubscriptionUntilKnown || !egot.SubscriptionUntil.IsZero() {
		t.Fatalf("没有有效订阅：%+v %v", egot, err)
	}
}
