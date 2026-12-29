package google

import (
	"context"
	"net/http"
	"time"

	"rosetta/sdk/convert"
	"rosetta/sdk/cred"
)

// Credential 取账号能用的凭据：Authorization（快过期时先刷新），和随凭据来的项目编号 Attrs["project"]（没有就开通，写回数据库）。
// 不可用时返回 *cred.AuthError；开通失败返回别的错误。
func (e *Executor) Credential(ctx context.Context, acct cred.Account, client *http.Client) (convert.Credential, error) {
	c, err := e.tokens.Token(ctx, acct, client)
	if err != nil {
		return convert.Credential{}, err
	}
	project, err := e.project(ctx, client, acct, c)
	if err == nil && c.ProjectID == "" {
		c, err = e.tokens.Token(ctx, acct, client) // 开通时可能刷新过令牌，重读一次
	}
	if err != nil {
		return convert.Credential{}, err
	}
	return convert.Credential{Version: cred.VersionOf(c.AccessToken),
		Header: convert.Header{{Name: "Authorization", Value: "Bearer " + c.AccessToken}}, Attrs: convert.Attrs{"project": project}}, nil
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
