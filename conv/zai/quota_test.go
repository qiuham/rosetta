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
		if r.URL.Path != "/api/monitor/usage/quota/limit" || r.Header.Get("Authorization") != "Bearer key1" {
			t.Errorf("请求：%s %s %s", r.URL.Path, r.Header.Get("Authorization"), r.URL.RawQuery)
		}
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
}
