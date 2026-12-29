package openai

import (
	"context"
	"net/http"
	"time"

	"rosetta/sdk/convert"
	"rosetta/sdk/cred"
)

// Credential 取账号能用的凭据，写成凭据槽的值：Authorization，知道才写 Chatgpt-Account-Id；属性带上令牌里的套餐（planAttrs）。快过期时先刷新。
// 不可用时返回 *cred.AuthError。
func (e *Executor) Credential(ctx context.Context, acct cred.Account, client *http.Client) (convert.Credential, error) {
	c, err := e.tokens.Token(ctx, acct, client)
	if err != nil {
		return convert.Credential{}, err
	}
	h := convert.Header{{Name: "Authorization", Value: "Bearer " + c.AccessToken}}
	if id := accountID(c); id != "" {
		h = append(h, convert.Field{Name: "Chatgpt-Account-Id", Value: id})
	}
	return convert.Credential{Version: cred.VersionOf(c.AccessToken), Header: h, Attrs: planAttrs(c)}, nil
}

// RefreshVersion 强制刷新：凭据还是 version 那一版才刷。见 cred.Tokens.RefreshVersion。
func (e *Executor) RefreshVersion(ctx context.Context, acct cred.Account, version uint64, client *http.Client) error {
	return e.tokens.RefreshVersion(ctx, acct, version, client)
}

// NextRefresh 是下次刷新令牌的时刻（后台主动刷新、网页用）。见 cred.Tokens.Next。
func (e *Executor) NextRefresh(ctx context.Context, acct cred.Account) (time.Time, bool) {
	return e.tokens.Next(ctx, acct)
}

// Refresh 刷新令牌：force 为假时到时候了才刷（后台），为真时马上刷（手动）。见 cred.Tokens.Refresh。
func (e *Executor) Refresh(ctx context.Context, acct cred.Account, client *http.Client, force bool) error {
	return e.tokens.Refresh(ctx, acct, client, force)
}
