package google

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"rosetta/sdk/cred"
)

// 网页登录（cred.Login）照 CPA internal/auth/antigravity：授权地址、取邮箱的地址、scope、回调地址是插件选项
// （auth_url、userinfo_url、auth_scope、redirect_uri，默认值和出处在 conv/antigravity/official.yaml）。
// 登录换完令牌以后取邮箱、开通项目的上限同开通（选项 provision_timeout）。

var _ cred.Login = (*Executor)(nil)

// AuthURL 见 cred.Login。参数照 CPA antigravity/auth.go 第 217 到 229 行 BuildAuthURL：access_type=offline、
// prompt=consent（每次都发 refresh token）。CPA 不用 PKCE，这里也不用：challenge 不写进地址（sub2api 用，差别写进报告）。
func (e *Executor) AuthURL(state, _ string) string {
	api := e.api(cred.Account{}) // 还没有号：值取插件设置
	q := url.Values{
		"access_type":   {"offline"},
		"client_id":     {api.ClientID},
		"prompt":        {"consent"},
		"redirect_uri":  {api.RedirectURI},
		"response_type": {"code"},
		"scope":         {api.AuthScope},
		"state":         {state},
	}
	return api.AuthURL + "?" + q.Encode()
}

// Redeem 见 cred.Login。照 CPA 的登录（management/auth_files_provider_oauth.go 第 813 到 870 行）：
//  1. 换令牌：表单 code、client_id、client_secret、redirect_uri、grant_type（CPA antigravity/auth.go 第 233 到 245 行），
//     头和连接同刷新（postToken：refreshHeader、选项 tls 的档案）；
//  2. 取邮箱：GET {UserInfoURL}（CPA FetchUserInfo，第 278 到 321 行；User-Agent 用默认身份的）；
//  3. 取项目编号：同第一次用时的开通（project.go 的 discover：loadCodeAssist，必要时 onboardUser）。
//
// CPA 第 2、3 步失败时整个登录失败；这里第 2 步（取邮箱）失败也报错（邮箱是认号的依据，不能留空）；
// 第 3 步项目拿不到先留空（项目第一次用时再开通）。
func (e *Executor) Redeem(ctx context.Context, client *http.Client, code, _, _ string) (cred.Redeemed, error) {
	var acct cred.Account // 还没有号：值取插件设置
	api := e.api(acct)
	body, _, err := e.postToken(ctx, client, acct, url.Values{
		"code":          {code},
		"client_id":     {api.ClientID},
		"client_secret": {api.ClientSecret},
		"redirect_uri":  {api.RedirectURI},
		"grant_type":    {"authorization_code"},
	})
	if err != nil {
		return cred.Redeemed{}, err
	}
	var t tokenReply
	if err := json.Unmarshal(body, &t); err != nil || t.AccessToken == "" || t.RefreshToken == "" {
		return cred.Redeemed{}, errors.New("换令牌的回复里缺 access_token 或 refresh_token")
	}
	c := cred.Stored{AccessToken: t.AccessToken, RefreshToken: t.RefreshToken,
		ExpiresAt: e.opt.Now().Add(e.lifetime(acct, t.ExpiresIn)).UTC().Truncate(time.Second), State: cred.StateOK}
	ctx, cancel := context.WithTimeout(ctx, seconds(api.ProvisionTimeout))
	defer cancel()
	email, err := e.userEmail(ctx, client, c.AccessToken)
	if err != nil {
		return cred.Redeemed{}, err
	}
	c.Email = email
	plan := ""
	if p, err := e.discover(ctx, client, acct, c, &plan); err == nil {
		c.ProjectID = p
	}
	return cred.Redeemed{Credential: c, Plan: plan}, nil
}

// userEmail 取登录的邮箱；取不到或空着时报错（照 CPA FetchUserInfo：登录失败，不留一个认不出身份的号）。
func (e *Executor) userEmail(ctx context.Context, client *http.Client, token string) (string, error) {
	h := http.Header{}
	h.Set("Authorization", "Bearer "+token)
	h.Set("User-Agent", cred.FillVersion(e.api(cred.Account{}).APIHeaders["User-Agent"], e.version(cred.Account{})))
	var info struct {
		Email string `json:"email"`
	}
	if err := cred.GetJSON(ctx, client, e.api(cred.Account{}).UserInfoURL, h, &info); err != nil {
		return "", errors.New("取登录的邮箱失败：" + err.Error())
	}
	email := strings.TrimSpace(info.Email)
	if email == "" {
		return "", errors.New("取登录的邮箱失败：回复里没有邮箱")
	}
	return email, nil
}
