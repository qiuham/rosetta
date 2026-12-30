package aliyun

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

func TestQuotaSupportAndFetch(t *testing.T) {
	src := QuotaSource{}
	if sup := src.QuotaSupport(llm.QuotaTarget{BaseURL: "https://api.minimax.cn/anthropic"}); sup.Supported {
		t.Fatal("非百炼 Token Plan 地址不该支持")
	}
	base := llm.QuotaTarget{BaseURL: "https://token-plan.cn-beijing.maas.aliyuncs.com/apps/anthropic", Preset: "bailian_token_plan"}
	if sup := src.QuotaSupport(base); !sup.Supported || sup.Ready || sup.Missing == "" {
		t.Fatalf("没有 AK/SK：%+v", sup)
	}
	base.Credential = llm.QuotaCredential{AccessKeyID: "AKTEST1", SecretAccessKey: "SKTEST1"}
	if sup := src.QuotaSupport(base); !sup.Supported || !sup.Ready {
		t.Fatalf("有 AK/SK：%+v", sup)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/modelstudio/cli/generateAccessToken":
			if r.Header.Get("x-acs-action") != "GenerateCLIAccessToken" || r.Header.Get("Authorization") == "" {
				t.Errorf("签名头：%v", r.Header)
			}
			_, _ = w.Write([]byte(`{"cliAccessToken":"tok1"}`))
		case "/cli/api.json":
			if r.Header.Get("Authorization") != "Bearer tok1" {
				t.Errorf("console token：%s", r.Header.Get("Authorization"))
			}
			_ = r.ParseForm()
			if r.Form.Get("region") != "cn-beijing" {
				t.Errorf("region：%s", r.Form.Get("region"))
			}
			data := map[string]any{
				"per5HourPercentage": 0.1, "per5HourResetTime": 1798624900916,
				"per1WeekPercentage": 0.2, "per1WeekResetTime": 1798712153984,
				"per1MonthPercentage": 0.3, "per1MonthResetTime": 1800000000000,
				"planName": "Token Plan 个人版",
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"success": true, "DataV2": map[string]any{"data": map[string]any{"data": data}}}})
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
	got, err := src.FetchQuota(context.Background(), client, base)
	if err != nil {
		t.Fatal(err)
	}
	if got.Plan != "Token Plan 个人版" || len(got.Windows) != 3 || got.Windows[0].Minutes != 300 || got.Windows[1].UsedPercent < 19.9 || got.Windows[2].Minutes != llm.MinutesMonth {
		t.Fatalf("解析：%+v", got)
	}
	// 数值解析兜底
	if v := aliTime(float64(1)); v != 1 {
		t.Fatalf("秒时间戳：%d", v)
	}
}
