package aliyun

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	_ "rosetta/sdk/netguard"
	"strings"
	"testing"
	"time"

	"rosetta/sdk/llm"
)

type rtFunc func(*http.Request) (*http.Response, error)

func (f rtFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func testClient(t *testing.T, srv *httptest.Server) *http.Client {
	t.Helper()
	u, _ := url.Parse(srv.URL)
	return &http.Client{Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
		cp := r.Clone(r.Context())
		cp.URL.Scheme, cp.URL.Host = u.Scheme, u.Host
		return http.DefaultTransport.RoundTrip(cp)
	})}
}

func TestQuotaSupportAndAuthorizeURL(t *testing.T) {
	src := QuotaSource{}
	if sup := src.QuotaSupport(llm.QuotaTarget{BaseURL: "https://api.minimax.cn/anthropic"}); sup.Supported {
		t.Fatal("非百炼 Token Plan 地址不该支持")
	}
	base := llm.QuotaTarget{BaseURL: "https://token-plan.cn-beijing.maas.aliyuncs.com/apps/anthropic", Preset: "bailian_token_plan"}
	if sup := src.QuotaSupport(base); !sup.Supported || sup.Ready || sup.Missing != "阿里云 OAuth 授权" {
		t.Fatalf("没有 OAuth：%+v", sup)
	}
	if sup := src.QuotaSupport(llm.QuotaTarget{BaseURL: base.BaseURL, Preset: base.Preset, Credential: llm.QuotaCredential{Configured: true}}); !sup.Supported || !sup.Ready {
		t.Fatalf("Configured：%+v", sup)
	}
	base.Credential = llm.QuotaCredential{OAuthRefreshToken: "rt"}
	if sup := src.QuotaSupport(base); !sup.Supported || !sup.Ready {
		t.Fatalf("有 OAuth：%+v", sup)
	}
	raw, ok := src.OAuthAuthorizeURL(base, "st1", "ch1", "http://127.0.0.1:12345/oauth/callback")
	if !ok {
		t.Fatal("应支持授权")
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if u.Host != "signin.aliyun.com" || u.Path != "/oauth2/v1/auth" || q.Get("client_id") != "4001958595402383681" ||
		q.Get("scope") != "openid /internal/bailian/cli" || q.Get("redirect_uri") != "http://127.0.0.1:12345/oauth/callback" ||
		q.Get("state") != "st1" || q.Get("code_challenge") != "ch1" || q.Get("code_challenge_method") != "S256" || q.Get("response_type") != "code" {
		t.Fatalf("授权地址：%s", raw)
	}
	if _, ok := (QuotaSource{}).OAuthAuthorizeURL(llm.QuotaTarget{BaseURL: base.BaseURL, Preset: "bailian_api"}, "s", "c", "r"); ok {
		t.Fatal("按量预设不应支持授权")
	}
}

func TestOAuthExchangeAndFetch(t *testing.T) {
	src := QuotaSource{}
	now := time.Unix(1000, 0)
	tokenCalls := 0
	failSub := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/token":
			tokenCalls++
			_ = r.ParseForm()
			if r.Form.Get("client_id") != "4001958595402383681" {
				t.Errorf("client_id：%s", r.Form.Get("client_id"))
			}
			switch r.Form.Get("grant_type") {
			case "authorization_code":
				if r.Form.Get("code") != "code1" || r.Form.Get("code_verifier") != "ver1" || r.Form.Get("redirect_uri") != "http://127.0.0.1:12345/oauth/callback" {
					t.Errorf("授权码换 token 表单：%v", r.Form)
				}
				_, _ = w.Write([]byte(`{"access_token":"at1","refresh_token":"rt1","expires_in":3600,"scope":"openid /internal/bailian/cli"}`))
			case "refresh_token":
				if r.Form.Get("refresh_token") != "rt1" {
					t.Errorf("refresh 表单：%v", r.Form)
				}
				_, _ = w.Write([]byte(`{"access_token":"at2","refresh_token":"rt2","expires_in":"3600"}`))
			default:
				t.Errorf("grant_type：%s", r.Form.Get("grant_type"))
			}
		case "/v1/exchange":
			if r.Header.Get("Authorization") != "Bearer at2" {
				t.Errorf("换 STS 的 token：%s", r.Header.Get("Authorization"))
			}
			_, _ = w.Write([]byte(`{"accessKeyId":"AK1","accessKeySecret":"SK1","securityToken":"ST1","expiration":"2026-12-30T12:00:00Z"}`))
		case "/modelstudio/cli/generateAccessToken":
			if r.Header.Get("x-acs-security-token") != "ST1" || r.Header.Get("x-acs-action") != "GenerateCLIAccessToken" ||
				!strings.Contains(r.Header.Get("Authorization"), "Credential=AK1,") {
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
			api := r.URL.Query().Get("api")
			var data map[string]any
			switch api {
			case aliUsageAPI:
				data = map[string]any{
					"per5HourPercentage": 0.1, "per5HourResetTime": 1798624900916,
					"per1WeekPercentage": 0.2, "per1WeekResetTime": 1798712153984,
					"per1MonthPercentage": 0.3, "per1MonthResetTime": 1800000000000,
					"planName": "Token Plan",
				}
			case aliSubscriptionAPI:
				if !strings.Contains(r.Form.Get("params"), "sfm_tokenplansolo_public_cn") {
					t.Errorf("订阅查询参数：%s", r.Form.Get("params"))
				}
				if failSub {
					_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"success": false, "errorCode": "TemporaryFailure"}})
					return
				}
				data = map[string]any{"status": "VALID", "specCode": "pro", "endTime": 1800000000000}
			default:
				t.Errorf("api：%s", api)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"success": true, "DataV2": map[string]any{"data": map[string]any{"data": data}}}})
		default:
			t.Errorf("意外路径 %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cl := testClient(t, srv)
	base := llm.QuotaTarget{BaseURL: "https://token-plan.cn-beijing.maas.aliyuncs.com/apps/anthropic", Preset: "bailian_token_plan", Now: now}
	cred, err := src.ExchangeOAuthCode(context.Background(), cl, base, "code1", "ver1", "http://127.0.0.1:12345/oauth/callback")
	if err != nil || cred.OAuthRefreshToken != "rt1" || cred.OAuthAccessToken != "at1" || cred.OAuthExpiresAt.Unix() != 4600 {
		t.Fatalf("换授权码：%+v %v", cred, err)
	}
	base.Credential = llm.QuotaCredential{OAuthRefreshToken: "rt1", OAuthAccessToken: "", OAuthExpiresAt: time.Time{}}
	got, err := src.FetchQuota(context.Background(), cl, base)
	if err != nil {
		t.Fatal(err)
	}
	if got.Plan != "Pro" || got.SubscriptionUntil.Unix() != 1800000000 || len(got.Windows) != 3 || got.Windows[0].Minutes != 300 || got.Windows[1].UsedPercent < 19.9 || got.Windows[2].Minutes != llm.MinutesMonth {
		t.Fatalf("解析：%+v", got)
	}
	if got.Credential == nil || got.Credential.OAuthRefreshToken != "rt2" || got.Credential.OAuthAccessToken != "at2" || got.Credential.OAuthExpiresAt.Unix() != 4600 {
		t.Fatalf("刷新后的 OAuth 凭据：%+v", got.Credential)
	}
	if tokenCalls != 2 {
		t.Fatalf("token 调用次数：%d", tokenCalls)
	}
	// 订阅接口临时失败：仍返回额度窗口，但套餐/到期这次不算已知（不能清掉库里旧值）。
	failSub = true
	base.Credential = llm.QuotaCredential{OAuthRefreshToken: "rt2", OAuthAccessToken: "at2", OAuthExpiresAt: time.Unix(4600, 0)}
	got, err = src.FetchQuota(context.Background(), cl, base)
	if err != nil || len(got.Windows) != 3 || got.PlanKnown || got.SubscriptionUntilKnown || got.Plan != "" || !got.SubscriptionUntil.IsZero() {
		t.Fatalf("订阅失败降级：%+v %v", got, err)
	}
	// 数值解析兜底
	if v := aliTime(float64(1)); v != 1 {
		t.Fatalf("秒时间戳：%d", v)
	}
}
