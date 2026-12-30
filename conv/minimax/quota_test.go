package minimax

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	_ "rosetta/sdk/netguard"
	"testing"

	"rosetta/sdk/llm"
)

type rtFunc func(*http.Request) (*http.Response, error)

func (f rtFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestQuotaSupportAndParse(t *testing.T) {
	src := QuotaSource{}
	if src.QuotaSupport(llm.QuotaTarget{BaseURL: "https://proxy.example/anthropic"}).Supported {
		t.Fatal("第三方地址不该支持")
	}
	if !src.QuotaSupport(llm.QuotaTarget{BaseURL: "https://api.minimax.cn/anthropic", Preset: "minimax_token_plan"}).Supported {
		t.Fatal("MiniMax 官方地址应支持")
	}
	if src.QuotaSupport(llm.QuotaTarget{BaseURL: "http://api.minimax.cn/anthropic", Preset: "minimax_token_plan"}).Supported {
		t.Fatal("HTTP 地址不该支持")
	}
	if got, err := src.FetchQuota(context.Background(), nil, llm.QuotaTarget{BaseURL: "https://api.minimax.cn/anthropic", Preset: "minimax_token_plan"}); err == nil || got.Windows != nil {
		t.Fatalf("没有 key 应报错：%+v %v", got, err)
	}
}

func TestQuotaFetchHTTP(t *testing.T) {
	src := QuotaSource{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/backend/account/token_plan/remains_percent" || r.Header.Get("Authorization") != "Bearer key1" {
			t.Errorf("请求：%s %s", r.URL.Path, r.Header.Get("Authorization"))
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"base_resp": map[string]any{"status_code": 0, "status_msg": "success"},
			"model_remains": []map[string]any{
				{"model_name": "other", "current_interval_used_percent": "90%", "current_interval_status": 1},
				{"model_name": "general", "current_interval_used_percent": "25%", "current_interval_status": 1, "end_time": int64(1798624900000),
					"current_weekly_used_percent": "40%", "current_weekly_status": 1, "weekly_end_time": int64(1798712150)},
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
	got, err := src.FetchQuota(context.Background(), client, llm.QuotaTarget{BaseURL: "https://api.minimax.cn/anthropic", Preset: "minimax_token_plan", APIKey: "key1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Windows) != 2 || got.Windows[0].Minutes != llm.MinutesFiveHour || got.Windows[0].UsedPercent != 25 || got.Windows[0].ResetAt != 1798624900 ||
		got.Windows[1].Minutes != llm.MinutesWeek || got.Windows[1].UsedPercent != 40 || got.Windows[1].ResetAt != 1798712150 {
		t.Fatalf("解析结果：%+v", got)
	}
}
