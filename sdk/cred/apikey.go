package cred

import (
	"context"
	"errors"
	"fmt"
)

// APIKey 取 api key 号的 key（存在凭据的 AccessToken）。不发请求，只读数据库。
// 读不了返回 *AuthError（missing）；state 不是 ok（例如人工标了 relogin）返回 *AuthError（relogin）。
// 错误文字不带 key。
func APIKey(ctx context.Context, creds Store, acct Account) (string, error) {
	if acct.Auth != AuthAPIKey {
		return "", fmt.Errorf("账号 %s 的凭据类型是 %s，不是 apikey", acct.ID, acct.Auth)
	}
	c, err := creds.Credential(ctx, acct.ID, acct.Slot)
	if err != nil {
		return "", &AuthError{Account: acct.ID, Reason: AuthMissing, Err: err}
	}
	switch {
	case c.State != "" && c.State != StateOK:
		return "", &AuthError{Account: acct.ID, Reason: AuthRelogin, Err: fmt.Errorf("数据库里凭据的 state 是 %q", c.State)}
	case c.AccessToken == "":
		return "", &AuthError{Account: acct.ID, Reason: AuthMissing, Err: errors.New("数据库里的 api key 是空的")}
	}
	return c.AccessToken, nil
}

// ErrNoRefresh 是 api key 号被要求刷新令牌时的原因（auth 按它把结果归成 NoRefresh）。
var ErrNoRefresh = errors.New("api key 不会刷新；上游不认这个 key 了，要换一个：rosetta account del 再 rosetta account add")

// NoRefresh 是 api key 号的 Refresh：不能刷新，返回 *AuthError（relogin）。error 规则照 auth 失败处理（例如冷却、换号）。
func NoRefresh(acct Account) error {
	return &AuthError{Account: acct.ID, Reason: AuthRelogin, Err: ErrNoRefresh}
}
