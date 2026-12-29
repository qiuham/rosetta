package google

import (
	"context"
	"net/http"
	"sort"
	"time"

	"rosetta/conv/antigravity"
	"rosetta/sdk/cred"
)

// Models 见 cred.ModelLister：POST {BaseURL}/v1internal:fetchAvailableModels，请求体 {"project": …}，
// 头和发对话一样（sub2api client.go 第 650 到 700 行）。必须用发对话的同一个地址：sub2api 说别的地址可能列出这个地址用不了的模型。
// 回复 {"models":{"<模型名>":{…}},"deprecatedModelIds":{…}}：每个键是一个模型，按名字排序；deprecatedModelIds 不进清单。
// 每个模型的 quotaInfo（剩余额度，例 {"remainingFraction":0.99994665,"resetTime":"2026-11-24T22:09:36Z"}）顺路交给
// Options.Usage 记下（v2-quota，11-26；sub2api antigravity_quota_fetcher.go 读的也是它）：一个模型一个窗口，Scope 是模型名，
// 窗口长度上游没说（0）。没有 remainingFraction 的模型不记（同 conv/antigravity quota.go）。
func (e *Executor) Models(ctx context.Context, acct cred.Account, client *http.Client) ([]cred.ModelEntry, error) {
	c, err := e.tokens.Token(ctx, acct, client)
	if err != nil {
		return nil, err
	}
	project, err := e.project(ctx, client, acct, c)
	if err == nil && c.ProjectID == "" {
		c, err = e.tokens.Token(ctx, acct, client) // 开通时可能刷新过令牌，重读一次
	}
	if err != nil {
		return nil, err
	}
	h := e.headers(acct, c)
	h.Set("Accept", "application/json")
	var r struct {
		Models map[string]modelInfo `json:"models"`
	}
	if err := e.post(ctx, client, acct, "fetchAvailableModels", e.api(acct).ModelsPath, h, `{"project":`+quote(project)+`}`, &r); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(r.Models))
	for name := range r.Models {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]cred.ModelEntry, len(names))
	for i, n := range names {
		out[i] = cred.ModelEntry{Slug: n, Visibility: "list", Priority: i}
	}
	if e.opt.Usage != nil {
		if us := modelUsage(acct, e.opt.Now(), names, r.Models); len(us) > 0 {
			e.opt.Usage(us)
		}
	}
	return out, nil
}

// modelInfo 是 fetchAvailableModels 回复里一个模型用到的字段。
type modelInfo struct {
	QuotaInfo *struct {
		RemainingFraction *float64 `json:"remainingFraction"`
		ResetTime         string   `json:"resetTime"`
	} `json:"quotaInfo"`
}

// modelUsage 是每个模型的 quotaInfo 写成的用量，按模型名的顺序（names）。seen 是看到的时刻。
func modelUsage(account cred.Account, seen time.Time, names []string, ms map[string]modelInfo) []cred.Usage {
	var out []cred.Usage
	for _, n := range names {
		q := ms[n].QuotaInfo
		if q == nil || q.RemainingFraction == nil {
			continue
		}
		u := cred.Usage{Account: account.ID, Gen: account.Gen, SeenAt: seen, UsageWindow: cred.UsageWindow{Scope: n, UsedPercent: antigravity.UsedPercent(*q.RemainingFraction)}}
		if at := antigravity.ResetUnix(q.ResetTime); at > 0 {
			u.ResetAt = time.Unix(at, 0)
		}
		out = append(out, u)
	}
	return out
}
