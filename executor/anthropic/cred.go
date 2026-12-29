package anthropic

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"rosetta/sdk/convert"
	"rosetta/sdk/cred"
)

// Credential 取账号能用的凭据，写成凭据槽的值：api key 号是 X-Api-Key，oauth 号是 Authorization（快过期时先刷新），
// oauth 号还带号的身份（Attrs 的 device_id、account_uuid，identity.go）。
// 不可用时返回 *cred.AuthError。
func (e *Executor) Credential(ctx context.Context, acct cred.Account, client *http.Client) (convert.Credential, error) {
	switch acct.Auth {
	case cred.AuthAPIKey:
		key, err := cred.APIKey(ctx, e.opt.Creds, acct)
		if err != nil {
			return convert.Credential{}, err
		}
		return convert.Credential{Version: cred.VersionOf(key), Header: convert.Header{{Name: "X-Api-Key", Value: key}}}, nil
	case cred.AuthOAuth:
		c, err := e.tokens.Token(ctx, acct, client)
		if err != nil {
			return convert.Credential{}, err
		}
		attrs, c, err := e.identityAttrs(ctx, client, acct, c)
		if err != nil {
			return convert.Credential{}, err
		}
		return convert.Credential{Version: cred.VersionOf(c.AccessToken),
			Header: convert.Header{{Name: "Authorization", Value: "Bearer " + c.AccessToken}}, Attrs: attrs}, nil
	}
	return convert.Credential{}, fmt.Errorf("anthropic 不接凭据类型 %q（账号 %s）", acct.Auth, acct.ID)
}

// RefreshVersion 强制刷新：oauth 号凭据还是 version 那一版才刷；api key 不会刷新，返回 *cred.AuthError（relogin）。
func (e *Executor) RefreshVersion(ctx context.Context, acct cred.Account, version uint64, client *http.Client) error {
	if acct.Auth == cred.AuthAPIKey {
		return cred.NoRefresh(acct)
	}
	return e.tokens.RefreshVersion(ctx, acct, version, client)
}

// NextRefresh 是下次刷新令牌的时刻（后台主动刷新、网页用）；api key 号不刷新。见 cred.Tokens.Next。
func (e *Executor) NextRefresh(ctx context.Context, acct cred.Account) (time.Time, bool) {
	if acct.Auth != cred.AuthOAuth {
		return time.Time{}, false
	}
	return e.tokens.Next(ctx, acct)
}

// Refresh 刷新令牌：force 为假时到时候了才刷（后台），为真时马上刷（手动）；api key 号返回 *cred.AuthError。
// 见 cred.Tokens.Refresh。
func (e *Executor) Refresh(ctx context.Context, acct cred.Account, client *http.Client, force bool) error {
	if acct.Auth != cred.AuthOAuth {
		return cred.NoRefresh(acct)
	}
	return e.tokens.Refresh(ctx, acct, client, force)
}
