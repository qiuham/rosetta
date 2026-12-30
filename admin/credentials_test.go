package admin

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"rosetta/account"
	"rosetta/sdk/cred"
	"rosetta/sdk/llm"
	"rosetta/store"
)

func TestCredentialAuthorizeFlow(t *testing.T) {
	var gotState, gotChallenge, gotSlot, gotFinish, gotCode, gotVerifier string
	u := newUnit(t, unitYAML, func(d *Deps) {
		d.CredentialAuthorizeStart = func(_ context.Context, id, slot, state, challenge, redirectURI string) (CredentialAuthorizeStartResult, error) {
			gotState, gotChallenge, gotSlot = state, challenge, slot
			if id != "a1" || slot != "aliyun_oauth" || redirectURI != credentialOAuthRedirect || challenge == "" {
				t.Errorf("start 参数：%s %s %s %s", id, slot, redirectURI, challenge)
			}
			return CredentialAuthorizeStartResult{URL: "https://signin.aliyun.com/oauth2/v1/auth?state=" + state, Flow: "redirect"}, nil
		}
		failOnce := true
		d.CredentialAuthorizeFinish = func(_ context.Context, id, slot, code, verifier, state, redirectURI string) (CredentialAuthorizeFinishResult, error) {
			gotFinish, gotCode, gotVerifier = id+"/"+slot, code, verifier
			if redirectURI != credentialOAuthRedirect || verifier == "" {
				t.Errorf("finish 参数：%s %s", redirectURI, verifier)
			}
			if failOnce {
				failOnce = false
				return CredentialAuthorizeFinishResult{}, errors.New("临时失败")
			}
			return CredentialAuthorizeFinishResult{}, d.Store.SaveSlotCredential(context.Background(), id, slot, "oauth", store.Credential{AccessToken: "at1", RefreshToken: "rt1",
				ExpiresAt: time.Unix(2000000000, 0), State: store.StateOK})
		}
		d.CredentialDelete = func(ctx context.Context, id, slot string) error {
			return d.Store.DeleteSlotCredential(ctx, id, slot)
		}
		d.DescribeAccount = func(_ account.Account, bindings []store.CredentialBinding) AccountCredentialView {
			view := AccountCredentialView{UsageCapability: "unsupported", Credentials: []CredentialDoc{{Slot: "aliyun_oauth", Title: "阿里云 OAuth", Kind: "oauth", Flow: "redirect", CanAuthorize: true}}}
			for _, b := range bindings {
				if b.Slot == "aliyun_oauth" {
					view.Credentials[0].Configured = true
					view.Credentials[0].Ready = true
					view.Credentials[0].CanRemove = true
					view.UsageCapability = "quota"
				}
			}
			return view
		}
	})
	var started oauthStarted
	u.do(http.MethodPost, "/api/accounts/a1/credentials/aliyun_oauth/authorize", "", http.StatusOK, &started)
	if started.URL == "" || started.State == "" || gotState != started.State || gotChallenge == "" || gotSlot != "aliyun_oauth" || started.Flow != "redirect" {
		t.Fatalf("start：%+v %q %q %q", started, gotState, gotChallenge, gotSlot)
	}
	// 换 token 失败后同一个 state 还可以再试。
	callback := `{"callback":"http://127.0.0.1:12345/oauth/callback?code=c1&state=` + started.State + `"}`
	u.do(http.MethodPost, "/api/oauth/finish", callback, http.StatusBadRequest, nil) // 附属槽位状态不能从主登录完成，也不消费
	badCallback := `{"callback":"https://evil.example/cb?code=c1&state=` + started.State + `"}`
	u.do(http.MethodPost, "/api/accounts/a1/credentials/aliyun_oauth/finish", badCallback, http.StatusBadRequest, nil) // 回调地址不对也不消费 state
	u.do(http.MethodPost, "/api/accounts/a2/credentials/aliyun_oauth/finish", callback, http.StatusBadRequest, nil)    // 别的账号不消费 state
	u.do(http.MethodPost, "/api/accounts/a1/credentials/minimax_oauth/finish", callback, http.StatusBadRequest, nil)   // 别的槽位不消费 state
	u.do(http.MethodPost, "/api/accounts/a1/credentials/aliyun_oauth/finish", callback, http.StatusBadRequest, nil)
	var finished map[string]string
	u.do(http.MethodPost, "/api/accounts/a1/credentials/aliyun_oauth/finish", callback, http.StatusOK, &finished)
	if gotFinish != "a1/aliyun_oauth" || gotCode != "c1" || gotVerifier == "" || finished["account"] != "a1" {
		t.Fatalf("finish：%s %s %s %v", gotFinish, gotCode, gotVerifier, finished)
	}
	// 成功后同一 state 不能再用。
	u.do(http.MethodPost, "/api/accounts/a1/credentials/aliyun_oauth/finish", callback, http.StatusGone, nil)
	var list struct {
		Accounts []struct {
			ID              string          `json:"id"`
			UsageCapability string          `json:"usage_capability"`
			Credentials     []CredentialDoc `json:"credentials"`
		}
	}
	u.do(http.MethodGet, "/api/accounts", "", http.StatusOK, &list)
	if len(list.Accounts) == 0 || list.Accounts[0].ID != "a1" || list.Accounts[0].UsageCapability != "quota" ||
		len(list.Accounts[0].Credentials) != 1 || !list.Accounts[0].Credentials[0].Configured || !list.Accounts[0].Credentials[0].CanRemove {
		t.Fatalf("授权后的账号：%+v", list)
	}
	if b, err := u.st.CredentialSlot(context.Background(), "a1", "aliyun_oauth"); err != nil || b.RefreshToken != "rt1" || b.Kind != "oauth" {
		t.Fatalf("槽位凭据：%+v %v", b, err)
	}
	u.do(http.MethodDelete, "/api/accounts/a1/credentials/aliyun_oauth", "", http.StatusNoContent, nil)
	if _, err := u.st.CredentialSlot(context.Background(), "a1", "aliyun_oauth"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("解除授权后槽位还在：%v", err)
	}
	var after struct {
		Accounts []struct {
			UsageCapability string          `json:"usage_capability"`
			Credentials     []CredentialDoc `json:"credentials"`
		}
	}
	u.do(http.MethodGet, "/api/accounts", "", http.StatusOK, &after)
	if after.Accounts[0].UsageCapability != "unsupported" || after.Accounts[0].Credentials[0].Configured || after.Accounts[0].Credentials[0].CanRemove {
		t.Fatalf("解除授权后：%+v", after)
	}
}

// 设备码 OAuth 授权（MiniMax）：start 回 flow、用户码和地址；finish 带 state 轮询，pending 时保留状态，成功才消费。
func TestCredentialAuthorizeDeviceFlow(t *testing.T) {
	polls := 0
	var gotPending, gotVerifier, gotSlot string
	u := newUnit(t, unitYAML, func(d *Deps) {
		d.CredentialAuthorizeStart = func(_ context.Context, id, slot, state, challenge, redirectURI string) (CredentialAuthorizeStartResult, error) {
			gotSlot = slot
			if id != "a1" || slot != "minimax_oauth" || challenge == "" {
				t.Errorf("start 参数：%s %s %s", id, slot, challenge)
			}
			return CredentialAuthorizeStartResult{URL: "https://account.minimax.cn/oauth2/device/verify?code=ABCD", Flow: "device",
				UserCode: "ABCD", Pending: "pd1"}, nil
		}
		d.CredentialAuthorizePoll = func(_ context.Context, id, slot, pending, verifier string) (bool, error) {
			gotPending, gotVerifier = pending, verifier
			polls++
			if id != "a1" || slot != "minimax_oauth" || pending != "pd1" || verifier == "" {
				t.Errorf("poll 参数：%s %s %s %q", id, slot, pending, verifier)
			}
			if polls == 1 {
				return false, nil
			}
			return true, d.Store.SaveSlotCredential(context.Background(), id, slot, "oauth", store.Credential{AccessToken: "at1", RefreshToken: "rt1",
				ExpiresAt: time.Unix(2000000000, 0), State: store.StateOK})
		}
		d.CredentialDelete = func(ctx context.Context, id, slot string) error {
			return d.Store.DeleteSlotCredential(ctx, id, slot)
		}
	})
	var started oauthStarted
	u.do(http.MethodPost, "/api/accounts/a1/credentials/minimax_oauth/authorize", "", http.StatusOK, &started)
	if started.URL == "" || started.Flow != "device" || started.UserCode != "ABCD" || started.State == "" || gotSlot != "minimax_oauth" {
		t.Fatalf("start：%+v", started)
	}
	pollBody := `{"state":"` + started.State + `"}`
	u.do(http.MethodPost, "/api/accounts/a2/credentials/minimax_oauth/finish", pollBody, http.StatusBadRequest, nil) // 别的账号不消费状态
	u.do(http.MethodPost, "/api/accounts/a1/credentials/aliyun_oauth/finish", pollBody, http.StatusBadRequest, nil)  // 别的槽位不消费状态
	var fin oauthFinished
	u.do(http.MethodPost, "/api/accounts/a1/credentials/minimax_oauth/finish", pollBody, http.StatusOK, &fin)
	if !fin.Pending || fin.Account != "a1" || polls != 1 || gotPending != "pd1" || gotVerifier == "" {
		t.Fatalf("pending：%+v polls=%d %q %q", fin, polls, gotPending, gotVerifier)
	}
	fin = oauthFinished{}
	u.do(http.MethodPost, "/api/accounts/a1/credentials/minimax_oauth/finish", pollBody, http.StatusOK, &fin)
	if fin.Pending || polls != 2 || fin.Account != "a1" {
		t.Fatalf("完成：%+v polls=%d", fin, polls)
	}
	u.do(http.MethodPost, "/api/accounts/a1/credentials/minimax_oauth/finish", pollBody, http.StatusGone, nil)
	if b, err := u.st.CredentialSlot(context.Background(), "a1", "minimax_oauth"); err != nil || b.RefreshToken != "rt1" {
		t.Fatalf("槽位凭据：%+v %v", b, err)
	}
}

// 设备码终态错误（过期/被拒绝）后状态要消费掉，下一次轮询直接 410，不再反复请求上游。
func TestCredentialAuthorizeDeviceTerminalErrorConsumesState(t *testing.T) {
	polls := 0
	u := newUnit(t, unitYAML, func(d *Deps) {
		d.CredentialAuthorizeStart = func(_ context.Context, id, slot, state, challenge, redirectURI string) (CredentialAuthorizeStartResult, error) {
			return CredentialAuthorizeStartResult{URL: "https://account.minimax.cn/oauth2/device/verify?code=ABCD", Flow: "device", UserCode: "ABCD", Pending: "pd1"}, nil
		}
		d.CredentialAuthorizePoll = func(_ context.Context, id, slot, pending, verifier string) (bool, error) {
			polls++
			return false, fmt.Errorf("MiniMax %w", llm.ErrQuotaOAuthExpired)
		}
	})
	var started oauthStarted
	u.do(http.MethodPost, "/api/accounts/a1/credentials/minimax_oauth/authorize", "", http.StatusOK, &started)
	body := `{"state":"` + started.State + `"}`
	u.do(http.MethodPost, "/api/accounts/a1/credentials/minimax_oauth/finish", body, http.StatusGone, nil)
	u.do(http.MethodPost, "/api/accounts/a1/credentials/minimax_oauth/finish", body, http.StatusGone, nil)
	if polls != 1 {
		t.Fatalf("终态后不该再轮询：polls=%d", polls)
	}
}

// 换 token 后保存凭据遇到存储错误：登录 state 不能已经被吃掉，同一个回调重试还能完成（不是 410）。
func TestCredentialAuthorizeStoreErrorRestoresState(t *testing.T) {
	fails := 1
	u := newUnit(t, unitYAML, func(d *Deps) {
		d.CredentialAuthorizeStart = func(_ context.Context, id, slot, state, challenge, redirectURI string) (CredentialAuthorizeStartResult, error) {
			return CredentialAuthorizeStartResult{URL: "https://signin.aliyun.com/oauth2/v1/auth?state=" + state, Flow: "redirect"}, nil
		}
		d.CredentialAuthorizeFinish = func(ctx context.Context, id, slot, code, verifier, state, redirectURI string) (CredentialAuthorizeFinishResult, error) {
			if fails > 0 {
				fails--
				return CredentialAuthorizeFinishResult{}, fmt.Errorf("保存凭据: %w", store.ErrExists)
			}
			return CredentialAuthorizeFinishResult{}, d.Store.SaveSlotCredential(ctx, id, slot, "oauth", store.Credential{AccessToken: "at", RefreshToken: "rt", State: store.StateOK})
		}
	})
	var started oauthStarted
	u.do(http.MethodPost, "/api/accounts/a1/credentials/aliyun_oauth/authorize", "", http.StatusOK, &started)
	callback := `{"callback":"http://127.0.0.1:12345/oauth/callback?code=c1&state=` + started.State + `"}`
	u.do(http.MethodPost, "/api/accounts/a1/credentials/aliyun_oauth/finish", callback, http.StatusConflict, nil)
	u.do(http.MethodPost, "/api/accounts/a1/credentials/aliyun_oauth/finish", callback, http.StatusOK, nil)
	if b, err := u.st.CredentialSlot(context.Background(), "a1", "aliyun_oauth"); err != nil || b.RefreshToken != "rt" {
		t.Fatalf("重试后槽位凭据：%+v %v", b, err)
	}
}

// 平台登录槽位走通用授权接口时，回调用执行器自己的地址（不是百炼的本地回调），并且把 state 传给换令牌。
func TestCredentialAuthorizeLoginFlowCallback(t *testing.T) {
	var gotSlot, gotCode, gotState string
	u := newUnit(t, unitYAML, func(d *Deps) {
		d.CredentialAuthorizeStart = func(_ context.Context, id, slot, state, challenge, redirectURI string) (CredentialAuthorizeStartResult, error) {
			if id != "a1" || slot != "oauth" || state == "" || challenge == "" {
				t.Errorf("start 参数：%s %s %s %s", id, slot, state, challenge)
			}
			return CredentialAuthorizeStartResult{URL: "https://auth.example/oauth?state=" + state, Flow: "login"}, nil
		}
		d.CredentialAuthorizeFinish = func(_ context.Context, id, slot, code, verifier, state, redirectURI string) (CredentialAuthorizeFinishResult, error) {
			gotSlot, gotCode, gotState = slot, code, state
			if id != "a1" || slot != "oauth" || verifier == "" {
				t.Errorf("finish 参数：%s %s %s", id, slot, verifier)
			}
			return CredentialAuthorizeFinishResult{Email: "test@example.com", Plan: "Max 20x"}, nil
		}
	})
	var started oauthStarted
	u.do(http.MethodPost, "/api/accounts/a1/credentials/oauth/authorize", "", http.StatusOK, &started)
	if started.Flow != "login" || started.URL == "" || started.State == "" {
		t.Fatalf("start：%+v", started)
	}
	callback := `{"callback":"https://console.example/oauth/code/callback?code=c1&state=` + started.State + `"}`
	var finished oauthFinished
	u.do(http.MethodPost, "/api/accounts/a1/credentials/oauth/finish", callback, http.StatusOK, &finished)
	if gotSlot != "oauth" || gotCode != "c1" || gotState != started.State || finished.Email != "test@example.com" || finished.Plan != "Max 20x" {
		t.Fatalf("finish：slot=%q code=%q state=%q %+v", gotSlot, gotCode, gotState, finished)
	}
}

// 平台登录槽位登录成了别的号：回 409，授权码已消费，不放回 state；别的管理员/别的账号的不先用回调校验泄露状态。
func TestCredentialAuthorizeLoginConflictAndPeek(t *testing.T) {
	u := newUnit(t, unitYAML, func(d *Deps) {
		d.CredentialAuthorizeStart = func(_ context.Context, id, slot, state, challenge, redirectURI string) (CredentialAuthorizeStartResult, error) {
			return CredentialAuthorizeStartResult{URL: "https://auth.example/oauth?state=" + state, Flow: "login"}, nil
		}
		d.CredentialAuthorizeFinish = func(_ context.Context, id, slot, code, verifier, state, redirectURI string) (CredentialAuthorizeFinishResult, error) {
			return CredentialAuthorizeFinishResult{}, cred.ErrOtherAccount
		}
	})
	var started oauthStarted
	u.do(http.MethodPost, "/api/accounts/a1/credentials/oauth/authorize", "", http.StatusOK, &started)
	callback := `{"callback":"https://console.example/oauth/code/callback?code=c1&state=` + started.State + `"}`
	u.do(http.MethodPost, "/api/accounts/a1/credentials/oauth/finish", callback, http.StatusConflict, nil)
	u.do(http.MethodPost, "/api/accounts/a1/credentials/oauth/finish", callback, http.StatusGone, nil)

	// 别人的待授权状态带非法回调地址：先 403，不因回调地址检查泄露状态存在或 flow 类型。
	now := time.Now()
	u.st.SaveOAuthLogin(context.Background(), store.OAuthLogin{State: "other-state", Platform: credentialOAuthPlatform,
		Slot: "oauth", Account: "a1", User: "someone-else", Verifier: "v", CreatedAt: now, ExpiresAt: now.Add(time.Hour)}, now)
	bad := `{"callback":"https://evil.example/cb?code=c1&state=other-state"}`
	u.do(http.MethodPost, "/api/accounts/a1/credentials/oauth/finish", bad, http.StatusForbidden, nil)
}
