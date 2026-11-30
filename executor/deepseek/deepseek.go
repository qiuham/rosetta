// Package deepseek 是插件 deepseek 的执行器（v5-deepseek，用户 11-27 定：插件写明适用哪个平台，不再有“兼容接口”）：
// 只有 API key 的 DeepSeek 号，号上选格式（claude、responses 或 chat）：一个 key 一个号。以前的 executor/compatible 挪来。
//
//	format: claude     POST {base_url}/v1/messages，鉴权头 x-api-key，默认身份 anthropic-version: 2023-06-01；
//	                   模型清单 GET {base_url 去掉结尾的 /anthropic}/models，鉴权头 Authorization: Bearer
//	                   （DeepSeek 的 Anthropic 接口没有 /v1/models，11-29 实测回 404；清单只有 OpenAI 那一份）
//	format: responses  POST {base_url}/responses，鉴权头 Authorization: Bearer；模型清单 GET {base_url}/models
//	format: chat       POST {base_url}/chat/completions，鉴权头 Authorization: Bearer；模型清单 GET {base_url}/models
//
// 默认地址归插件（conv/deepseek）：claude 格式 https://api.deepseek.com/anthropic，另两种 https://api.deepseek.com。
// 路径拼法和 OpenAI、Anthropic 官方 SDK 一致（11-25 核实）。余额查询见 balance.go。本包从不打印 key。
//
// 上传的插件现在还不能带自己的执行器：只有 API key 的号用这个执行器（reg.Upstream.Executor 写 "deepseek"，docs/plugin-dev.md）。
package deepseek

import (
	"context"
	"net/http"
	"strings"

	"rosetta/sdk/cred"
	"rosetta/sdk/llm"
)

// Options 是执行器的选项。地址和格式在号上（cred.Account 的 BaseURL、Format）。
type Options struct {
	Creds cred.Store // 必须给
}

// Executor 是 DeepSeek 执行器。并发安全。
type Executor struct{ opt Options }

var (
	_ cred.Executor    = (*Executor)(nil)
	_ cred.ModelLister = (*Executor)(nil)
)

// New 建一个执行器。
func New(opt Options) *Executor {
	return &Executor{opt: opt}
}

// Check 见 cred.Executor。
func (e *Executor) Check(acct cred.Account) error {
	_, err := cred.APIKey(context.Background(), e.opt.Creds, acct)
	return err
}

// Models 见 cred.ModelLister。没有客户端版本号。
func (e *Executor) Models(ctx context.Context, acct cred.Account, client *http.Client) ([]cred.ModelEntry, error) {
	key, err := cred.APIKey(ctx, e.opt.Creds, acct)
	if err != nil {
		return nil, err
	}
	h := cred.MergeHeaders(nil, acct.Headers, "")
	h.Set("Authorization", "Bearer "+key)
	h.Set("Accept", "application/json")
	var list struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := cred.GetJSON(ctx, client, modelsURL(acct), h, &list); err != nil {
		return nil, err
	}
	out := make([]cred.ModelEntry, 0, len(list.Data))
	for _, m := range list.Data {
		if m.ID != "" {
			out = append(out, cred.ModelEntry{Slug: m.ID, Visibility: "list", Priority: len(out)})
		}
	}
	return out, nil
}

// modelsURL 是拉模型清单的地址：三种格式都拉 DeepSeek 的 OpenAI 那一份清单（GET /models）。
// claude 格式的地址去掉结尾的 /anthropic。例：https://api.deepseek.com/anthropic → https://api.deepseek.com/models。
func modelsURL(acct cred.Account) string {
	base := cred.Base(acct, "")
	if llm.Format(acct.Format) == llm.FormatClaude {
		base = strings.TrimSuffix(base, "/anthropic")
	}
	return base + "/models"
}
