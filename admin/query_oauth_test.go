package admin

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"
)

func TestQueryOAuthFlow(t *testing.T) {
	var gotState, gotChallenge, gotFinish, gotCode, gotVerifier string
	u := newUnit(t, unitYAML, func(d *Deps) {
		d.QueryOAuthStart = func(_ context.Context, id, state, challenge, redirectURI string) (string, error) {
			gotState, gotChallenge = state, challenge
			if id != "a1" || redirectURI != queryOAuthRedirect || challenge == "" {
				t.Errorf("start 参数：%s %s %s", id, redirectURI, challenge)
			}
			return "https://signin.aliyun.com/oauth2/v1/auth?state=" + state, nil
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
