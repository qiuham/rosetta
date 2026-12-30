// Package apikey 是只收 API key、统一用 Authorization: Bearer 的兼容上游执行器：
// MiniMax、智谱 Z.ai、Moonshot（Kimi）、阿里云。凭据都是固定 key，不刷新；请求头一律 Bearer（claude 格式也一样，
// 所以这些平台的 claude 转换器用 claude.Bearer）。模型清单按平台调各自地址，解析 OpenAI 的 data[].id
// 和智谱 Responses 的 models[].slug 两种写法。
package apikey

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	"rosetta/sdk/convert"
	"rosetta/sdk/cred"
	"rosetta/sdk/llm"
)

// Options 是执行器的选项。Platform 决定模型清单地址的拼法。
type Options struct {
	Creds    cred.Store // 必须给
	Platform string     // 平台名：minimax、zai、moonshot、aliyun
}

// Executor 是 API key 执行器。并发安全。
type Executor struct{ opt Options }

var (
	_ cred.Executor    = (*Executor)(nil)
	_ cred.ModelLister = (*Executor)(nil)
)

// New 建一个执行器。
func New(opt Options) *Executor { return &Executor{opt: opt} }

// Check 见 cred.Executor。
func (e *Executor) Check(acct cred.Account) error {
	_, err := cred.APIKey(context.Background(), e.opt.Creds, acct)
	return err
}

// Credential 取 api key，写成 Authorization: Bearer。所有格式都用这一种。
func (e *Executor) Credential(ctx context.Context, acct cred.Account, _ *http.Client) (convert.Credential, error) {
	key, err := cred.APIKey(ctx, e.opt.Creds, acct)
	if err != nil {
		return convert.Credential{}, err
	}
	return convert.Credential{Version: cred.VersionOf(key), Header: convert.Header{{Name: "Authorization", Value: "Bearer " + key}}}, nil
}

// RefreshVersion：api key 不会刷新，返回 *cred.AuthError（relogin）。
func (*Executor) RefreshVersion(_ context.Context, acct cred.Account, _ uint64, _ *http.Client) error {
	return cred.NoRefresh(acct)
}

// Models 见 cred.ModelLister。拉平台模型清单，认 OpenAI 的 data[].id 和智谱 Responses 的 models[].slug。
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
		Models []struct {
			Slug string `json:"slug"`
			ID   string `json:"id"`
		} `json:"models"`
	}
	if err := cred.GetJSON(ctx, client, modelsURL(e.opt.Platform, acct), h, &list); err != nil {
		return nil, err
	}
	out := make([]cred.ModelEntry, 0, len(list.Data)+len(list.Models))
	seen := map[string]bool{}
	add := func(id string) {
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		out = append(out, cred.ModelEntry{Slug: id, Visibility: "list", Priority: len(out)})
	}
	for _, m := range list.Data {
		add(m.ID)
	}
	for _, m := range list.Models {
		if m.Slug != "" {
			add(m.Slug)
		} else {
			add(m.ID)
		}
	}
	return out, nil
}

// modelsURL 拼拉模型清单的地址：按平台和号选的格式（基地址按平台默认或号/平台设置给）。
func modelsURL(platform string, acct cred.Account) string {
	base := cred.Base(acct, "")
	isClaude := llm.Format(acct.Format) == llm.FormatClaude
	switch platform {
	case "minimax":
		// claude 格式的基地址是 https://api.minimax.cn/anthropic，清单在 /v1/models。
		if isClaude {
			if strings.HasSuffix(base, "/anthropic") {
				return strings.TrimSuffix(base, "/anthropic") + "/v1/models"
			}
			return base + "/v1/models"
		}
	case "zai":
		// 智谱的三个清单入口：/api/anthropic/v1/models（data[].id，claude）、/api/coding/paas/v4/models（data[].id，chat）、
		// /api/v1/models（models[].slug，responses）；和默认地址一一对应。
		if isClaude {
			return base + "/v1/models"
		}
	case "moonshot":
		// Kimi Code 的 claude 基地址是 /coding，清单 /coding/v1/models；Moonshot 开放平台是 /anthropic，清单 /v1/models。
		if isClaude {
			if strings.HasSuffix(base, "/anthropic") {
				return strings.TrimSuffix(base, "/anthropic") + "/v1/models"
			}
			return base + "/v1/models"
		}
	case "aliyun":
		// claude 格式的基地址以 /apps/anthropic 结尾；Token Plan / 按量的 OpenAI 兼容地址是 compatible-mode/v1。
		if isClaude {
			if strings.HasSuffix(base, "/apps/anthropic") {
				prefix := strings.TrimSuffix(base, "/apps/anthropic")
				if u, err := url.Parse(prefix); err == nil && (strings.HasPrefix(u.Hostname(), "coding.") || strings.HasPrefix(u.Hostname(), "coding-")) {
					return prefix + "/v1/models"
				}
				return prefix + "/compatible-mode/v1/models"
			}
			return base + "/v1/models"
		}
	}
	return base + "/models"
}
