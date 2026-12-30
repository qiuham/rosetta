package minimax

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	_ "rosetta/sdk/netguard"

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

func minimaxClient(srv *httptest.Server) *http.Client {
	u, _ := url.Parse(srv.URL)
	return &http.Client{Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
		cp := r.Clone(r.Context())
		cp.URL.Scheme, cp.URL.Host = u.Scheme, u.Host
		return http.DefaultTransport.RoundTrip(cp)
	})}
}

func TestDeviceOAuthFlow(t *testing.T) {
	src := QuotaSource{}
	now := time.Unix(1798627200, 0)
	polls := 0
	var lastForm url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/device/code":
			_ = r.ParseForm()
			f := r.PostForm
			if f.Get("client_id") != "mcode-public" || f.Get("scope") != "agent.default" || f.Get("audience") != "agent-backend" ||
				f.Get("code_challenge") != "ch1" || f.Get("code_challenge_method") != "S256" {
				t.Errorf("设备授权表单：%v", f)
			}
			_, _ = w.Write([]byte(`{"device_code":"dc1","user_code":"UC-1","verification_uri":"https://account.minimax.cn/oauth2/device/verify","verification_uri_complete":"https://account.minimax.cn/oauth2/device/verify?code=UC-1","expires_in":600,"interval":5}`))
		case "/oauth2/token":
			_ = r.ParseForm()
			lastForm = r.PostForm
			polls++
			if polls == 1 {
				_, _ = w.Write([]byte(`{"status":"pending"}`))
				return
			}
			if r.PostForm.Get("device_code") != "dc1" || r.PostForm.Get("code_verifier") != "ver1" || r.PostForm.Get("client_id") != "mcode-public" {
				t.Errorf("轮询表单：%v", r.PostForm)
			}
			_, _ = w.Write([]byte(`{"access_token":"at1","refresh_token":"rt1","token_type":"Bearer","expires_in":3600,"scope":"agent.default"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cl := minimaxClient(srv)
	target := llm.QuotaTarget{BaseURL: "https://api.minimax.cn/anthropic", Preset: "minimax_token_plan", Now: now}
	auth, err := src.DeviceOAuthStart(context.Background(), cl, target, "ch1")
	if err != nil {
		t.Fatal(err)
	}
	if auth.URL != "https://account.minimax.cn/oauth2/device/verify?code=UC-1" || auth.UserCode != "UC-1" || !auth.ExpiresAt.Equal(now.Add(10*time.Minute)) || auth.Pending == "" {
		t.Fatalf("设备授权：%+v", auth)
	}
	if cred, done, err := src.DeviceOAuthPoll(context.Background(), cl, target, auth.Pending, "ver1"); err != nil || done || cred.OAuthAccessToken != "" {
		t.Fatalf("还没授权：%+v %v %v", cred, done, err)
	}
	cred, done, err := src.DeviceOAuthPoll(context.Background(), cl, target, auth.Pending, "ver1")
	if err != nil || !done || cred.OAuthAccessToken != "at1" || cred.OAuthRefreshToken != "rt1" || !cred.OAuthExpiresAt.Equal(now.Add(time.Hour)) {
		t.Fatalf("授权完成：%+v %v %v", cred, done, err)
	}
	if lastForm.Get("grant_type") != "urn:ietf:params:oauth:grant-type:device_code" {
		t.Fatalf("grant_type：%v", lastForm)
	}
}

// 设备授权兼容自定义字段：没有 device_code、用 user_code 轮询，expired_in 是毫秒时刻。
func TestDeviceOAuthUserCodeVariant(t *testing.T) {
	src := QuotaSource{}
	now := time.UnixMilli(1798627200000)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/device/code":
			_, _ = w.Write([]byte(`{"user_code":"USER-1","verification_uri":"https://account.minimax.cn/oauth2/device/verify","expired_in":1798627500000,"interval":5000}`))
		case "/oauth2/token":
			_ = r.ParseForm()
			if r.PostForm.Get("user_code") != "USER-1" || r.PostForm.Get("device_code") != "" {
				t.Errorf("轮询表单：%v", r.PostForm)
			}
			_, _ = w.Write([]byte(`{"access_token":"at1","refresh_token":"rt1","token_type":"Bearer","expires_in":3600,"scope":"agent.default"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cl := minimaxClient(srv)
	target := llm.QuotaTarget{BaseURL: "https://api.minimax.cn/anthropic", Preset: "minimax_token_plan", Now: now}
	auth, err := src.DeviceOAuthStart(context.Background(), cl, target, "ch1")
	if err != nil {
		t.Fatal(err)
	}
	if auth.UserCode != "USER-1" || !auth.ExpiresAt.Equal(now.Add(5*time.Minute)) {
		t.Fatalf("设备授权：%+v", auth)
	}
	if cred, done, err := src.DeviceOAuthPoll(context.Background(), cl, target, auth.Pending, "ver1"); err != nil || !done || cred.OAuthAccessToken != "at1" {
		t.Fatalf("轮询：%+v %v %v", cred, done, err)
	}
}

func TestFetchQuotaWithOAuthMembership(t *testing.T) {
	src := QuotaSource{}
	now := time.Unix(1798627200, 0)
	var extraBody, membershipBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer at1" && r.URL.Path != "/backend/account/token_plan/remains_percent" {
			t.Errorf("鉴权：%s %s", r.URL.Path, r.Header.Get("Authorization"))
		}
		switch r.URL.Path {
		case "/backend/account/token_plan/remains_percent":
			_, _ = w.Write([]byte(`{"base_resp":{"status_code":0},"model_remains":[{"model_name":"general","current_interval_used_percent":"25%","current_interval_status":1}]}`))
		case "/v1/api/user/info":
			if r.Method != http.MethodGet || r.URL.Query().Get("user_id") != "0" || r.Header.Get("yy") == "" ||
				r.Header.Get("x-timestamp") != "1798627200" || r.Header.Get("x-signature") != minimaxMD5("1798627200"+minimaxMatrixSalt) {
				t.Errorf("user/info 请求：%s %v sig=%s", r.Method, r.URL.Query(), r.Header.Get("x-signature"))
			}
			_, _ = w.Write([]byte(`{"statusInfo":{"code":0},"data":{"userInfo":{"realUserID":"u123"}}}`))
		case "/matrix/api/v1/user/get_user_extra_info":
			b, _ := io.ReadAll(r.Body)
			extraBody = string(b)
			if r.Method != http.MethodPost || r.URL.Query().Get("user_id") != "u123" || r.Header.Get("x-signature") != minimaxMD5("1798627200"+minimaxMatrixSalt+"{}") {
				t.Errorf("extra_info 请求：%s %s %v", r.Method, r.URL.Query().Get("user_id"), r.Header)
			}
			_, _ = w.Write([]byte(`{"statusInfo":{"code":0},"workspaces":[{"workspace_type":0,"workspace_id":1001,"has_token_plan":true,"token_plan_tier":"Go","token_plan_expires_at":1800000000000}]}`))
		case "/matrix/api/v1/commerce/get_membership_info":
			b, _ := io.ReadAll(r.Body)
			membershipBody = string(b)
			_, _ = w.Write([]byte(`{"statusInfo":{"code":0},"has_token_plan":true,"token_plan_tier":"Explore","token_plan_expires_at":1800000000000}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cl := minimaxClient(srv)
	got, err := src.FetchQuota(context.Background(), cl, llm.QuotaTarget{BaseURL: "https://api.minimax.cn/anthropic", Preset: "minimax_token_plan",
		APIKey: "key1", Now: now, Credential: llm.QuotaCredential{OAuthRefreshToken: "rt1", OAuthAccessToken: "at1", OAuthExpiresAt: now.Add(time.Hour)}})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Windows) != 1 || got.Plan != "Explore" || !got.SubscriptionUntilKnown || got.SubscriptionUntil.UnixMilli() != 1800000000000 || got.Credential != nil {
		t.Fatalf("额度+套餐：%+v", got)
	}
	if extraBody != "{}" || membershipBody != `{"workspace_id":1001}` {
		t.Fatalf("请求体：extra=%q membership=%q", extraBody, membershipBody)
	}
}

// OAuth access token 过期先刷新并写回刷新后的凭据；membership 返回 401 时刷新一次重试。
// 套餐接口（matrix）失败时，API Key 查到的额度窗口照样返回；套餐名置空、到期标记未知，不拖垮额度查询。
func TestFetchQuotaMembershipFailureKeepsWindows(t *testing.T) {
	src := QuotaSource{}
	now := time.Unix(1798627200, 0)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/backend/account/token_plan/remains_percent":
			_, _ = w.Write([]byte(`{"base_resp":{"status_code":0},"model_remains":[{"model_name":"general","current_interval_used_percent":"5%","current_interval_status":1}]}`))
		case "/v1/api/user/info":
			http.Error(w, "boom", http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cl := minimaxClient(srv)
	got, err := src.FetchQuota(context.Background(), cl, llm.QuotaTarget{BaseURL: "https://api.minimax.cn/anthropic", Preset: "minimax_token_plan",
		APIKey: "key1", Now: now, Credential: llm.QuotaCredential{OAuthRefreshToken: "rt1", OAuthAccessToken: "at1", OAuthExpiresAt: now.Add(time.Hour)}})
	if err != nil || len(got.Windows) != 1 || got.Windows[0].UsedPercent != 5 || got.Plan != "" || got.SubscriptionUntilKnown || !got.SubscriptionUntil.IsZero() {
		t.Fatalf("套餐失败不影响额度：%+v %v", got, err)
	}
}

func TestFetchQuotaRefreshesOAuth(t *testing.T) {
	src := QuotaSource{}
	now := time.Unix(1798627200, 0)
	refreshes := 0
	userInfoCalls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/backend/account/token_plan/remains_percent":
			_, _ = w.Write([]byte(`{"base_resp":{"status_code":0},"model_remains":[{"model_name":"general","current_interval_used_percent":"1%","current_interval_status":1}]}`))
		case "/oauth2/token":
			refreshes++
			_ = r.ParseForm()
			if r.PostForm.Get("grant_type") != "refresh_token" || r.PostForm.Get("refresh_token") != "rt1" || r.PostForm.Get("client_id") != "mcode-public" {
				t.Errorf("刷新表单：%v", r.PostForm)
			}
			_, _ = w.Write([]byte(`{"access_token":"at2","refresh_token":"rt2","token_type":"Bearer","expires_in":3600,"scope":"agent.default"}`))
		case "/v1/api/user/info":
			userInfoCalls++
			if r.Header.Get("Authorization") != "Bearer at2" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"statusInfo":{"code":0},"data":{"userInfo":{"realUserID":"u123"}}}`))
		case "/matrix/api/v1/user/get_user_extra_info":
			_, _ = w.Write([]byte(`{"statusInfo":{"code":0},"workspaces":[{"workspace_type":0,"workspace_id":"ws-1","token_plan_tier":"Go","token_plan_expires_at":1800000000000}]}`))
		case "/matrix/api/v1/commerce/get_membership_info":
			_, _ = w.Write([]byte(`{"statusInfo":{"code":0}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cl := minimaxClient(srv)
	got, err := src.FetchQuota(context.Background(), cl, llm.QuotaTarget{BaseURL: "https://api.minimax.cn/anthropic", Preset: "minimax_token_plan",
		APIKey: "key1", Now: now, Credential: llm.QuotaCredential{OAuthRefreshToken: "rt1", OAuthAccessToken: "at1", OAuthExpiresAt: now.Add(10 * time.Second)}})
	if err != nil {
		t.Fatal(err)
	}
	if refreshes != 1 || userInfoCalls != 1 || got.Plan != "Go" || got.Credential == nil ||
		got.Credential.OAuthAccessToken != "at2" || got.Credential.OAuthRefreshToken != "rt2" {
		t.Fatalf("刷新：refreshes=%d calls=%d %+v cred=%+v", refreshes, userInfoCalls, got, got.Credential)
	}
}
