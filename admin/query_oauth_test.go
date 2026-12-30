package admin

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"rosetta/sdk/llm"
)

func TestQueryOAuthFlow(t *testing.T) {
	var gotState, gotChallenge, gotFinish, gotCode, gotVerifier string
	u := newUnit(t, unitYAML, func(d *Deps) {
		d.QueryOAuthStart = func(_ context.Context, id, state, challenge, redirectURI string) (QueryOAuthStartResult, error) {
			gotState, gotChallenge = state, challenge
			if id != "a1" || redirectURI != queryOAuthRedirect || challenge == "" {
				t.Errorf("start 参数：%s %s %s", id, redirectURI, challenge)
			}
			return QueryOAuthStartResult{URL: "https://signin.aliyun.com/oauth2/v1/auth?state=" + state}, nil
		}
		failOnce := true
		d.QueryOAuthFinish = func(_ context.Context, id, code, verifier, redirectURI string) error {
			gotFinish, gotCode, gotVerifier = id, code, verifier
			if redirectURI != queryOAuthRedirect || verifier == "" {
				t.Errorf("finish 参数：%s %s", redirectURI, verifier)
			}
			if failOnce {
				failOnce = false
				return errors.New("临时失败")
			}
			return d.Store.SaveQueryOAuth(context.Background(), id, "rt1", "at1", time.Unix(2000000000, 0))
		}
		d.QueryOAuthClear = func(ctx context.Context, id string) error {
			return d.Store.SaveQueryOAuth(ctx, id, "", "", time.Time{})
		}
	})
	var started oauthStarted
	u.do(http.MethodPost, "/api/accounts/a1/query-oauth/start", "", http.StatusOK, &started)
	if started.URL == "" || started.State == "" || gotState != started.State || gotChallenge == "" {
		t.Fatalf("start：%+v %q %q", started, gotState, gotChallenge)
	}
	// 换 token 失败后同一个 state 还可以再试。
	callback := `{"callback":"http://127.0.0.1:12345/oauth/callback?code=c1&state=` + started.State + `"}`
	u.do(http.MethodPost, "/api/accounts/a2/query-oauth/finish", callback, http.StatusBadRequest, nil) // 提交到别的账号不消费 state
	u.do(http.MethodPost, "/api/accounts/a1/query-oauth/finish", callback, http.StatusBadRequest, nil)
	var finished map[string]string
	u.do(http.MethodPost, "/api/accounts/a1/query-oauth/finish", callback, http.StatusOK, &finished)
	if gotFinish != "a1" || gotCode != "c1" || gotVerifier == "" || finished["account"] != "a1" {
		t.Fatalf("finish：%s %s %s %v", gotFinish, gotCode, gotVerifier, finished)
	}
	// 成功后同一 state 不能再用。
	u.do(http.MethodPost, "/api/accounts/a1/query-oauth/finish", callback, http.StatusGone, nil)
	var list struct {
		Accounts []struct {
			ID         string `json:"id"`
			QueryOAuth bool   `json:"query_oauth"`
		}
	}
	u.do(http.MethodGet, "/api/accounts", "", http.StatusOK, &list)
	if len(list.Accounts) == 0 || list.Accounts[0].ID != "a1" || !list.Accounts[0].QueryOAuth {
		t.Fatalf("授权后的账号：%+v", list)
	}
	u.do(http.MethodDelete, "/api/accounts/a1/query-oauth", "", http.StatusNoContent, nil)
	u.do(http.MethodGet, "/api/accounts", "", http.StatusOK, &list)
	if list.Accounts[0].QueryOAuth {
		t.Fatalf("解除授权后：%+v", list)
	}
}

// 设备码 OAuth 授权（MiniMax）：start 回 flow、用户码和地址；finish 带 state 轮询，pending 时保留状态，成功才消费。
func TestQueryOAuthDeviceFlow(t *testing.T) {
	polls := 0
	var gotPending, gotVerifier string
	u := newUnit(t, unitYAML, func(d *Deps) {
		d.QueryOAuthStart = func(_ context.Context, id, state, challenge, redirectURI string) (QueryOAuthStartResult, error) {
			if id != "a1" || challenge == "" {
				t.Errorf("start 参数：%s %s", id, challenge)
			}
			return QueryOAuthStartResult{URL: "https://account.minimax.cn/oauth2/device/verify?code=ABCD", Flow: "device",
				UserCode: "ABCD", Pending: "pd1"}, nil
		}
		d.QueryOAuthDevicePoll = func(_ context.Context, id, pending, verifier string) (bool, error) {
			gotPending, gotVerifier = pending, verifier
			polls++
			if id != "a1" || pending != "pd1" || verifier == "" {
				t.Errorf("poll 参数：%s %s %q", id, pending, verifier)
			}
			if polls == 1 {
				return false, nil
			}
			return true, d.Store.SaveQueryOAuth(context.Background(), id, "rt1", "at1", time.Unix(2000000000, 0))
		}
		d.QueryOAuthClear = func(ctx context.Context, id string) error {
			return d.Store.SaveQueryOAuth(ctx, id, "", "", time.Time{})
		}
	})
	var started oauthStarted
	u.do(http.MethodPost, "/api/accounts/a1/query-oauth/start", "", http.StatusOK, &started)
	if started.URL == "" || started.Flow != "device" || started.UserCode != "ABCD" || started.State == "" {
		t.Fatalf("start：%+v", started)
	}
	pollBody := `{"state":"` + started.State + `"}`
	u.do(http.MethodPost, "/api/accounts/a2/query-oauth/finish", pollBody, http.StatusBadRequest, nil) // 别的账号不消费状态
	var fin oauthFinished
	u.do(http.MethodPost, "/api/accounts/a1/query-oauth/finish", pollBody, http.StatusOK, &fin)
	if !fin.Pending || fin.Account != "a1" || polls != 1 || gotPending != "pd1" || gotVerifier == "" {
		t.Fatalf("pending：%+v polls=%d %q %q", fin, polls, gotPending, gotVerifier)
	}
	fin = oauthFinished{}
	u.do(http.MethodPost, "/api/accounts/a1/query-oauth/finish", pollBody, http.StatusOK, &fin)
	if fin.Pending || polls != 2 || fin.Account != "a1" {
		t.Fatalf("完成：%+v polls=%d", fin, polls)
	}
	u.do(http.MethodPost, "/api/accounts/a1/query-oauth/finish", pollBody, http.StatusGone, nil)
	var list struct {
		Accounts []struct {
			QueryOAuth bool `json:"query_oauth"`
		}
	}
	u.do(http.MethodGet, "/api/accounts", "", http.StatusOK, &list)
	if len(list.Accounts) == 0 || !list.Accounts[0].QueryOAuth {
		t.Fatalf("授权后的账号：%+v", list)
	}
}

// 设备码终态错误（过期/被拒绝）后状态要消费掉，下一次轮询直接 410，不再反复请求上游。
func TestQueryOAuthDeviceTerminalErrorConsumesState(t *testing.T) {
	polls := 0
	u := newUnit(t, unitYAML, func(d *Deps) {
		d.QueryOAuthStart = func(_ context.Context, id, state, challenge, redirectURI string) (QueryOAuthStartResult, error) {
			return QueryOAuthStartResult{URL: "https://account.minimax.cn/oauth2/device/verify?code=ABCD", Flow: "device", UserCode: "ABCD", Pending: "pd1"}, nil
		}
		d.QueryOAuthDevicePoll = func(_ context.Context, id, pending, verifier string) (bool, error) {
			polls++
			return false, fmt.Errorf("MiniMax %w", llm.ErrQuotaOAuthExpired)
		}
	})
	var started oauthStarted
	u.do(http.MethodPost, "/api/accounts/a1/query-oauth/start", "", http.StatusOK, &started)
	body := `{"state":"` + started.State + `"}`
	u.do(http.MethodPost, "/api/accounts/a1/query-oauth/finish", body, http.StatusGone, nil)
	u.do(http.MethodPost, "/api/accounts/a1/query-oauth/finish", body, http.StatusGone, nil)
	if polls != 1 {
		t.Fatalf("终态后不该再轮询：polls=%d", polls)
	}
}
