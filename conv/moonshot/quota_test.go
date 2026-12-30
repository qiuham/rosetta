package moonshot

import (
	"context"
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
	if src.QuotaSupport(llm.QuotaTarget{BaseURL: "https://api.moonshot.cn/v1"}).Supported {
		t.Fatal("Moonshot 开放平台不该按 Kimi Code 查额度")
	}
	if !src.QuotaSupport(llm.QuotaTarget{BaseURL: "https://api.kimi.com/coding", Preset: "kimi_code"}).Supported {
		t.Fatal("Kimi Code 应支持")
	}
	if src.QuotaSupport(llm.QuotaTarget{BaseURL: "http://api.kimi.com/coding", Preset: "kimi_code"}).Supported {
		t.Fatal("HTTP 地址不该支持")
	}
	// 新格式：5 小时 + 月度，不能把旧顶层 usage 拼成周窗口。
	ws, err := parseMoonshotQuota([]byte(`{
		"usage":{"limit":"100","remaining":"100","resetTime":"2026-12-31T18:07:50.546025Z"},
		"limits":[{"window":{"duration":300,"timeUnit":"TIME_UNIT_MINUTE"},"detail":{"limit":"100","remaining":"100","resetTime":"2026-12-30T06:07:50.546025Z"}}],
		"usages":{"limit_5h":{"used_ratio":0.1,"reset_time":"2026-12-30T06:07:50Z"},"limit_month_total":{"used_ratio":0.3672,"reset_time":"2027-01-16T18:07:50Z"}}
	}`))
	if err != nil || len(ws) != 2 || ws[0].Minutes != 300 || ws[0].UsedPercent < 9.9 || ws[1].Minutes != llm.MinutesMonth || ws[1].UsedPercent < 36.7 {
		t.Fatalf("新格式：%+v %v", ws, err)
	}
	ws, err = parseMoonshotQuota([]byte(`{"limits":[{"window":{"duration":300,"timeUnit":"TIME_UNIT_MINUTE"},"detail":{"limit":"100","remaining":"80","resetTime":"2026-12-30T06:07:50Z"}}],"usage":{"limit":"100","remaining":"60","resetTime":"2026-12-31T18:07:50Z"}}`))
	if err != nil || len(ws) != 2 || ws[0].UsedPercent != 20 || ws[1].Minutes != llm.MinutesWeek || ws[1].UsedPercent != 40 {
		t.Fatalf("旧格式：%+v %v", ws, err)
	}
	// FetchQuota 走一遍 HTTP（路径是 /coding/v1/usages）。
	failMe := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer k" {
			t.Errorf("请求：%s %s", r.URL.Path, r.Header.Get("Authorization"))
		}
		switch r.URL.Path {
		case "/coding/v1/usages":
			_, _ = w.Write([]byte(`{"usages":{"limit_5h":{"used_ratio":0,"reset_time":"2026-12-30T06:07:50Z"}}}`))
		case "/coding/v1/me":
			if failMe {
				http.Error(w, "boom", http.StatusInternalServerError)
				return
			}
			_, _ = w.Write([]byte(`{"nickname":"n","user_level_name":"Allegro"}`))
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
	got, err := src.FetchQuota(context.Background(), client, llm.QuotaTarget{BaseURL: "https://api.kimi.com/coding", Preset: "kimi_code", APIKey: "k"})
	if err != nil || len(got.Windows) != 1 || got.Windows[0].Minutes != 300 || got.Plan != "Allegro" || !got.PlanKnown {
		t.Fatalf("Fetch：%+v %v", got, err)
	}
	// /me 临时失败：窗口照常返回，套餐名这次不算已知（保留旧值）。
	failMe = true
	got, err = src.FetchQuota(context.Background(), client, llm.QuotaTarget{BaseURL: "https://api.kimi.com/coding", Preset: "kimi_code", APIKey: "k"})
	if err != nil || len(got.Windows) != 1 || got.PlanKnown || got.Plan != "" {
		t.Fatalf("套餐接口失败：%+v %v", got, err)
	}
}
