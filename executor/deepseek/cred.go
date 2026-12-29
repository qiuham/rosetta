package deepseek

import (
	"context"
	"net/http"

	"rosetta/sdk/convert"
	"rosetta/sdk/cred"
	"rosetta/sdk/llm"
)

// Credential 取 api key，写成凭据槽的值：claude 格式是 X-Api-Key，responses、chat 格式是 Authorization: Bearer。
func (e *Executor) Credential(ctx context.Context, acct cred.Account, _ *http.Client) (convert.Credential, error) {
	key, err := cred.APIKey(ctx, e.opt.Creds, acct)
	if err != nil {
		return convert.Credential{}, err
	}
	f := convert.Field{Name: "Authorization", Value: "Bearer " + key}
	if llm.Format(acct.Format) == llm.FormatClaude {
		f = convert.Field{Name: "X-Api-Key", Value: key}
	}
	return convert.Credential{Version: cred.VersionOf(key), Header: convert.Header{f}}, nil
}

// RefreshVersion：api key 不会刷新，返回 *cred.AuthError（relogin）。
func (*Executor) RefreshVersion(_ context.Context, acct cred.Account, _ uint64, _ *http.Client) error {
	return cred.NoRefresh(acct)
}
