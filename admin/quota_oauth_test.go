package admin

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"rosetta/sdk/llm"
	"rosetta/store"
)

func TestQuotaOAuthFlow(t *testing.T) {
	var gotState, gotChallenge, gotFinish, gotCode, gotVerifier string
	u := newUnit(t, unitYAML, func(d *Deps) {
		d.QuotaOAuthStart = func(_ context.Context, id, state, challenge, redirectURI string) (QuotaOAuthStartResult, error) {
			gotState, gotChallenge = state, challenge
			if id != "a1" || redirectURI != quotaOAuthRedirect || challenge == "" {
				t.Errorf("start 参数：%s %s %s", id, redirectURI, challenge)
			}
			return QuotaOAuthStartResult{URL: "https://signin.aliyun.com/oauth2/v1/auth?state=" + state}, nil
		}
		failOnce := true
		d.QuotaOAuthFinish = func(_ context.Context, id, code, verifier, redirectURI string) error {
			gotFinish, gotCode, gotVerifier = id, code, verifier
			if redirectURI != quotaOAuthRedirect || verifier == "" {
				t.Errorf("finish 参数：%s %s", redirectURI, verifier)
			}
			if failOnce {
				failOnce = false
				return errors.New("临时失败")
			}
			return d.Store.SaveQuotaOAuth(context.Background(), id, store.QuotaOAuth{RefreshToken: "rt1", AccessToken: "at1", ExpiresAt: time.Unix(2000000000, 0)}, false)
		}
		d.QuotaOAuthClear = func(ctx context.Context, id string) error {
			return d.Store.DeleteQuotaOAuth(ctx, id, false)
		}
	})
	var started oauthStarted
	u.do(http.MethodPost, "/api/accounts/a1/quota-oauth/start", "", http.StatusOK, &started)
	if started.URL == "" || started.State == "" || gotState != started.State || gotChallenge == "" {
		t.Fatalf("start：%+v %q %q", started, gotState, gotChallenge)
	}
	// 换 token 失败后同一个 state 还可以再试。
	callback := `{"callback":"http://127.0.0.1:12345/oauth/callback?code=c1&state=` + started.State + `"}`
	badCallback := `{"callback":"https://evil.example/cb?code=c1&state=` + started.State + `"}`
	u.do(http.MethodPost, "/api/accounts/a1/quota-oauth/finish", badCallback, http.StatusBadRequest, nil) // 回调地址不对也不消费 state
	u.do(http.MethodPost, "/api/accounts/a2/quota-oauth/finish", callback, http.StatusBadRequest, nil)    // 提交到别的账号不消费 state
	u.do(http.MethodPost, "/api/accounts/a1/quota-oauth/finish", callback, http.StatusBadRequest, nil)
	var finished map[string]string
	u.do(http.MethodPost, "/api/accounts/a1/quota-oauth/finish", callback, http.StatusOK, &finished)
	if gotFinish != "a1" || gotCode != "c1" || gotVerifier == "" || finished["account"] != "a1" {
		t.Fatalf("finish：%s %s %s %v", gotFinish, gotCode, gotVerifier, finished)
	}
	// 成功后同一 state 不能再用。
	u.do(http.MethodPost, "/api/accounts/a1/quota-oauth/finish", callback, http.StatusGone, nil)
	var list struct {
		Accounts []struct {
			ID         string `json:"id"`
			QuotaOAuth bool   `json:"quota_oauth"`
		}
	}
	u.do(http.MethodGet, "/api/accounts", "", http.StatusOK, &list)
	if len(list.Accounts) == 0 || list.Accounts[0].ID != "a1" || !list.Accounts[0].QuotaOAuth {
		t.Fatalf("授权后的账号：%+v", list)
	}
	u.do(http.MethodDelete, "/api/accounts/a1/quota-oauth", "", http.StatusNoContent, nil)
	u.do(http.MethodGet, "/api/accounts", "", http.StatusOK, &list)
	if list.Accounts[0].QuotaOAuth {
		t.Fatalf("解除授权后：%+v", list)
	}
}

// 设备码 OAuth 授权（MiniMax）：start 回 flow、用户码和地址；finish 带 state 轮询，pending 时保留状态，成功才消费。
func TestQuotaOAuthDeviceFlow(t *testing.T) {
	polls := 0
	var gotPending, gotVerifier string
	u := newUnit(t, unitYAML, func(d *Deps) {
		d.QuotaOAuthStart = func(_ context.Context, id, state, challenge, redirectURI string) (QuotaOAuthStartResult, error) {
			if id != "a1" || challenge == "" {
				t.Errorf("start 参数：%s %s", id, challenge)
			}
			return QuotaOAuthStartResult{URL: "https://account.minimax.cn/oauth2/device/verify?code=ABCD", Flow: "device",
				UserCode: "ABCD", Pending: "pd1"}, nil
		}
		d.QuotaOAuthDevicePoll = func(_ context.Context, id, pending, verifier string) (bool, error) {
			gotPending, gotVerifier = pending, verifier
			polls++
			if id != "a1" || pending != "pd1" || verifier == "" {
				t.Errorf("poll 参数：%s %s %q", id, pending, verifier)
			}
			if polls == 1 {
				return false, nil
			}
			return true, d.Store.SaveQuotaOAuth(context.Background(), id, store.QuotaOAuth{RefreshToken: "rt1", AccessToken: "at1", ExpiresAt: time.Unix(2000000000, 0)}, false)
		}
		d.QuotaOAuthClear = func(ctx context.Context, id string) error {
			return d.Store.DeleteQuotaOAuth(ctx, id, false)
		}
	})
	var started oauthStarted
	u.do(http.MethodPost, "/api/accounts/a1/quota-oauth/start", "", http.StatusOK, &started)
	if started.URL == "" || started.Flow != "device" || started.UserCode != "ABCD" || started.State == "" {
		t.Fatalf("start：%+v", started)
	}
	pollBody := `{"state":"` + started.State + `"}`
	u.do(http.MethodPost, "/api/accounts/a2/quota-oauth/finish", pollBody, http.StatusBadRequest, nil) // 别的账号不消费状态
	var fin oauthFinished
	u.do(http.MethodPost, "/api/accounts/a1/quota-oauth/finish", pollBody, http.StatusOK, &fin)
	if !fin.Pending || fin.Account != "a1" || polls != 1 || gotPending != "pd1" || gotVerifier == "" {
		t.Fatalf("pending：%+v polls=%d %q %q", fin, polls, gotPending, gotVerifier)
	}
	fin = oauthFinished{}
	u.do(http.MethodPost, "/api/accounts/a1/quota-oauth/finish", pollBody, http.StatusOK, &fin)
	if fin.Pending || polls != 2 || fin.Account != "a1" {
		t.Fatalf("完成：%+v polls=%d", fin, polls)
	}
	u.do(http.MethodPost, "/api/accounts/a1/quota-oauth/finish", pollBody, http.StatusGone, nil)
	var list struct {
		Accounts []struct {
			QuotaOAuth bool `json:"quota_oauth"`
		}
	}
	u.do(http.MethodGet, "/api/accounts", "", http.StatusOK, &list)
	if len(list.Accounts) == 0 || !list.Accounts[0].QuotaOAuth {
		t.Fatalf("授权后的账号：%+v", list)
	}
}

// 设备码终态错误（过期/被拒绝）后状态要消费掉，下一次轮询直接 410，不再反复请求上游。
func TestQuotaOAuthDeviceTerminalErrorConsumesState(t *testing.T) {
	polls := 0
	u := newUnit(t, unitYAML, func(d *Deps) {
		d.QuotaOAuthStart = func(_ context.Context, id, state, challenge, redirectURI string) (QuotaOAuthStartResult, error) {
			return QuotaOAuthStartResult{URL: "https://account.minimax.cn/oauth2/device/verify?code=ABCD", Flow: "device", UserCode: "ABCD", Pending: "pd1"}, nil
		}
		d.QuotaOAuthDevicePoll = func(_ context.Context, id, pending, verifier string) (bool, error) {
			polls++
			return false, fmt.Errorf("MiniMax %w", llm.ErrQuotaOAuthExpired)
		}
	})
	var started oauthStarted
	u.do(http.MethodPost, "/api/accounts/a1/quota-oauth/start", "", http.StatusOK, &started)
	body := `{"state":"` + started.State + `"}`
	u.do(http.MethodPost, "/api/accounts/a1/quota-oauth/finish", body, http.StatusGone, nil)
	u.do(http.MethodPost, "/api/accounts/a1/quota-oauth/finish", body, http.StatusGone, nil)
	if polls != 1 {
		t.Fatalf("终态后不该再轮询：polls=%d", polls)
	}
}

// 主网页登录接口拿到额度查询 OAuth 的 state 要拒绝且不消费，额度查询接口还能接着完成。
func TestMainOAuthRejectsQuotaOAuthState(t *testing.T) {
	finished := false
	u := newUnit(t, unitYAML, func(d *Deps) {
		d.QuotaOAuthStart = func(_ context.Context, id, state, challenge, redirectURI string) (QuotaOAuthStartResult, error) {
			return QuotaOAuthStartResult{URL: "https://signin.aliyun.com/oauth2/v1/auth?state=" + state}, nil
		}
		d.QuotaOAuthFinish = func(_ context.Context, id, code, verifier, redirectURI string) error {
			finished = id == "a1" && code == "c1" && verifier != ""
			return nil
		}
	})
	var started oauthStarted
	u.do(http.MethodPost, "/api/accounts/a1/quota-oauth/start", "", http.StatusOK, &started)
	callback := `{"callback":"http://127.0.0.1:12345/oauth/callback?code=c1&state=` + started.State + `"}`
	u.do(http.MethodPost, "/api/oauth/finish", callback, http.StatusBadRequest, nil)
	u.do(http.MethodPost, "/api/accounts/a1/quota-oauth/finish", callback, http.StatusOK, nil)
	if !finished {
		t.Fatal("主登录拒绝后 state 应该还在，额度查询授权还能完成")
	}
}
