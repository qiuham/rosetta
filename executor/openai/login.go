package openai

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"time"

	"rosetta/sdk/cred"
)

// 网页登录（cred.Login）照 CPA internal/auth/codex/openai_auth.go：授权地址第 27 行，回调地址第 30 行，
// 地址参数第 84 到 95 行，换令牌第 118 到 134 行。
var _ cred.Login = (*Executor)(nil)

// AuthURL 见 cred.Login。
func (e *Executor) AuthURL(state, challenge string) string {
	api := e.api(cred.Account{}) // 还没有号：值取插件设置
	q := url.Values{
		"client_id":                  {api.ClientID},
		"response_type":              {"code"},
		"redirect_uri":               {api.RedirectURI},
		"scope":                      {api.AuthScope},
		"state":                      {state},
		"code_challenge":             {challenge},
		"code_challenge_method":      {"S256"},
		"prompt":                     {"login"},
		"id_token_add_organizations": {"true"},
		"codex_cli_simplified_flow":  {"true"},
	}
	return api.AuthURL + "?" + q.Encode()
}

// Redeem 见 cred.Login。表单 grant_type、client_id、code、redirect_uri、code_verifier（CPA 第 120 到 126 行；
// sub2api openai_oauth_service.go 第 39 到 44 行一样）；头同刷新（postToken）。
// 账号编号、邮箱、套餐从 id_token 读（CPA 第 165 到 177 行）。回复缺 access_token 或 refresh_token 时报错。
func (e *Executor) Redeem(ctx context.Context, client *http.Client, code, verifier, _ string) (cred.Redeemed, error) {
	var acct cred.Account // 还没有号：值取插件设置
	api := e.api(acct)
	body, _, err := e.postToken(ctx, client, acct, url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {api.ClientID},
		"code":          {code},
		"redirect_uri":  {api.RedirectURI},
		"code_verifier": {verifier},
	})
	if err != nil {
		return cred.Redeemed{}, err
	}
	var t tokenReply
	if err := json.Unmarshal(body, &t); err != nil || t.AccessToken == "" || t.RefreshToken == "" {
		return cred.Redeemed{}, errors.New("换令牌的回复里缺 access_token 或 refresh_token")
	}
	c := cred.Stored{AccessToken: t.AccessToken, RefreshToken: t.RefreshToken, IDToken: t.IDToken, State: cred.StateOK}
	if t.ExpiresIn > 0 {
		c.ExpiresAt = e.opt.Now().Add(time.Duration(t.ExpiresIn) * time.Second).UTC().Truncate(time.Second)
	}
	c = FillCredential(c)
	cl, _ := parseJWT(t.IDToken)
	c.Email = cl.Email
	return cred.Redeemed{Credential: c, Plan: e.plan(acct, c)}, nil
}
