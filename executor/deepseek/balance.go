package deepseek

import (
	"context"
	"net/http"

	"rosetta/sdk/cred"
	"rosetta/sdk/llm"
)

// Balance 查号的账户余额（v4-billing）：GET q 的余额接口（地址按号的地址算，llm.BalanceQuery.URL），读出余额和币种。
// q 是插件选项 balance（默认值在 conv/deepseek 的 official.yaml）。头照 DeepSeek 官方文档
// （api-docs.deepseek.com/api/get-user-balance）：Authorization: Bearer {key}、Accept: application/json，
// 号的请求头叠在前面（同 sub2api cn_provider_balance_service.go 第 156 到 158 行）。claude 格式的号对话用 x-api-key，
// 查余额照样用 Bearer：余额接口不在 Anthropic 地址下。acct.BaseURL 是补好的地址（号、插件设置或插件的默认地址）。
// 例：DeepSeek 回 {"balance_infos":[{"currency":"CNY","total_balance":"110.00"}]} → 110、CNY。
func (e *Executor) Balance(ctx context.Context, acct cred.Account, client *http.Client, q llm.BalanceQuery) (float64, string, error) {
	key, err := cred.APIKey(ctx, e.opt.Creds, acct)
	if err != nil {
		return 0, "", err
	}
	u, err := q.URL(acct.BaseURL)
	if err != nil {
		return 0, "", err
	}
	h := cred.MergeHeaders(nil, acct.Headers, "")
	h.Set("Authorization", "Bearer "+key)
	h.Set("Accept", "application/json")
	b, err := cred.GetBody(ctx, client, u, h)
	if err != nil {
		return 0, "", err
	}
	return q.Parse(b)
}
