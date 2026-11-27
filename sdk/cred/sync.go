package cred

import (
	"context"
	"net/http"
	"strings"
)

// VersionPlaceholder 是请求头值里的客户端版本号占位。执行器写请求头时换成当前生效的版本号。
// 例子：User-Agent: codex_cli_rs/{version} (Ubuntu 22.4.0; x86_64) xterm-256color。
const VersionPlaceholder = "{version}"

// 拉模型清单是执行器可选实现的能力：什么时候拉、存哪由 catalog 包管；执行器只管怎么拉。

// ModelLister 拉一个账号能用的模型清单。
type ModelLister interface {
	// Models 用账号 acct 的凭据（OAuth 令牌快过期就先刷新）拉这个账号能用的模型清单。
	// 要带客户端版本号的（例：Codex 的 client_version）用执行器当前生效的版本号，和发对话一样。
	// 请求头是执行器的身份档案叠上号的头（MergeHeaders）。
	// client 同 Executor 的：这个号所在节点自己的客户端，拉清单、顺带的刷新都用它。
	Models(ctx context.Context, acct Account, client *http.Client) ([]ModelEntry, error)
}

// ModelEntry 是模型清单里的一项。例子：{gpt-6.1-sol, list, 5, 0.153.0}。
type ModelEntry struct {
	Slug       string `json:"slug"`        // 模型名，发请求时写它
	Visibility string `json:"visibility"`  // list 或 hide；hide 的也能调用
	Priority   int    `json:"priority"`    // 上游给的排序，小的在前
	MinVersion string `json:"min_version"` // 能用它的最低客户端版本号
}

// FillVersion 把 v 里的 {version} 换成 version。
func FillVersion(v, version string) string {
	if !strings.Contains(v, VersionPlaceholder) {
		return v
	}
	return strings.ReplaceAll(v, VersionPlaceholder, version)
}
