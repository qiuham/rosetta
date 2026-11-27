package anthropic

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	conv "rosetta/conv/anthropic"
	"rosetta/sdk/cred"
)

// 网页登录（cred.Login）照 CPA internal/auth/claude/anthropic_auth.go：地址、回调地址、client_id、scope 是插件选项
// （auth_url、redirect_uri、client_id、auth_scope，默认值在 conv/anthropic/official.yaml）；地址参数照第 347 到 356 行。

var _ cred.Login = (*Executor)(nil)

// AuthURL 见 cred.Login。还没有号，值取插件设置（e.api 的空号）。参数和顺序照 CPA GenerateAuthURL
// （url.Values.Encode 按名字排序，同 CPA）。
func (e *Executor) AuthURL(state, challenge string) string {
	api := e.api(cred.Account{})
	q := url.Values{
		"code":                  {"true"},
		"client_id":             {api.ClientID},
		"response_type":         {"code"},
		"redirect_uri":          {api.RedirectURI},
		"scope":                 {api.AuthScope},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"state":                 {state},
	}
	return api.AuthURL + "?" + q.Encode()
}

// codeRequest 是换令牌的请求体。字段顺序照 CPA anthropic_auth.go 第 150 到 160 行（Claude Code 2.1.220 实测的键顺序），
// 所以用结构体不用 map。
type codeRequest struct {
	GrantType    string `json:"grant_type"`
	Code         string `json:"code"`
	RedirectURI  string `json:"redirect_uri"`
	ClientID     string `json:"client_id"`
	CodeVerifier string `json:"code_verifier"`
	State        string `json:"state"`
}

// codeReply 是换令牌的回复（CPA anthropic_auth.go 第 136 到 150 行 tokenResponse）：比刷新的回复多邮箱和组织。
type codeReply struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int64  `json:"expires_in"`
	Account      struct {
		UUID  string `json:"uuid"`
		Email string `json:"email_address"`
	} `json:"account"`
	Organization struct {
		UUID string `json:"uuid"`
		Name string `json:"name"`
	} `json:"organization"`
}

// Redeem 见 cred.Login。照 CPA ExchangeCodeForTokens（anthropic_auth.go 第 392 到 505 行）：
//   - code 后面可能跟着 "#state"（Claude 的回调页这样给），拆开，带的 state 优先（第 361 到 376、410 到 413 行）；
//   - 头和刷新一样（postToken；CPA 两处都用 applyClaudeOAuthAxiosHeaders）；
//   - 换完再取一次 /api/oauth/profile（identity.go 的 profile），有值就盖过换令牌回复里的账号编号、邮箱、组织
//     （CPA 第 476 到 491 行 inspectOAuthAccount）；取不到不报错。CPA 还取一次 claude_cli roles 但不用结果，这里不取。
//
// device_id 不在这里生成：第一次用时生成（identity.go）。
func (e *Executor) Redeem(ctx context.Context, client *http.Client, code, verifier, state string) (cred.Redeemed, error) {
	var acct cred.Account // 还没有号：值取插件设置
	api := e.api(acct)
	if c, s, ok := strings.Cut(code, "#"); ok {
		code = c
		if s != "" {
			state = s
		}
	}
	body, _, err := e.postToken(ctx, client, acct, codeRequest{GrantType: "authorization_code", Code: code,
		RedirectURI: api.RedirectURI, ClientID: api.ClientID, CodeVerifier: verifier, State: state})
	if err != nil {
		return cred.Redeemed{}, err
	}
	var t codeReply
	if err := json.Unmarshal(body, &t); err != nil || t.AccessToken == "" {
		return cred.Redeemed{}, errors.New("换令牌的回复里缺 access_token")
	}
	c := cred.Stored{AccessToken: t.AccessToken, RefreshToken: t.RefreshToken, AccountID: t.Account.UUID,
		Email: t.Account.Email, OrganizationUUID: t.Organization.UUID, OrganizationName: t.Organization.Name, State: cred.StateOK}
	if t.ExpiresIn > 0 {
		c.ExpiresAt = e.opt.Now().Add(time.Duration(t.ExpiresIn) * time.Second).UTC().Truncate(time.Second)
	}
	plan := ""
	if p, err := e.profile(ctx, client, acct, cred.Base(acct, e.opt.BaseURL), t.AccessToken); err == nil {
		c.AccountID = cmp.Or(p.Account.UUID, c.AccountID)
		c.Email = cmp.Or(p.Account.Email, c.Email)
		c.OrganizationUUID = cmp.Or(p.Organization.UUID, c.OrganizationUUID)
		c.OrganizationName = cmp.Or(p.Organization.Name, c.OrganizationName)
		plan = conv.PlanName(e.opt.Settings(acct).Plans, p.raw) // 同一个回复顺路认订阅套餐（插件选项 plans）
	}
	return cred.Redeemed{Credential: c, Plan: plan}, nil
}
