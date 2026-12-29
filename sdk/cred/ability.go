package cred

import (
	"context"
	"net/http"

	"rosetta/sdk/llm"
)

// 执行器、选项可选实现的能力，宿主按接口认，不按平台名写分支。拉模型清单（ModelLister）、网页登录（Login）也是。

// BalanceReader 由能查账户余额的执行器实现（例 executor/deepseek）。
type BalanceReader interface {
	// Balance 照 q（选项 balance，见 llm.BalanceOptions）查号 acct 的余额，返回余额和币种。client 同 Executor 的。
	Balance(ctx context.Context, acct Account, client *http.Client, q llm.BalanceQuery) (float64, string, error)
}

// AccountOptions 由带“替号发请求的值”（令牌地址、client_id、模型清单路径……）的选项结构实现：各转换器包的 AccountAPI 带这个方法，
// 选项嵌了它就有。各家的字段不同，执行器用自己那家的类型读；宿主只看有没有，没有的（例 anthropic 的 key 号）改用平台 oauth 号的选项。
type AccountOptions interface{ HasAccountAPI() }
