package anthropic

import (
	"context"
	"fmt"
	"net/http"
	"net/url"

	"rosetta/sdk/cred"
)

// Models 见 cred.ModelLister：GET {base_url}/v1/models，头和发对话一样（按号的凭据类型）。
// oauth 号也能拉（sub2api upstream_models.go 第 1093 到 1148 行用 Bearer 和 Claude Code 的头拉）。
func (e *Executor) Models(ctx context.Context, acct cred.Account, client *http.Client) ([]cred.ModelEntry, error) {
	h, err := e.headers(ctx, client, acct)
	if err != nil {
		return nil, err
	}
	api := e.api(acct)
	return ListModels(ctx, client, cred.Base(acct, e.opt.BaseURL)+api.ModelsPath, api.ModelsPages, h)
}

// ListModels 拉 claude 格式的模型清单：GET {list}?limit=1000（list 例：https://api.anthropic.com/v1/models），
// has_more 为真就带 after_id=last_id 接着拉，最多 pages 页（https://platform.claude.com/docs/en/api/models/list）。
// 顺序照上游的，Priority 按先后从 0 数。compatible 执行器的 claude 格式也用它。
func ListModels(ctx context.Context, client *http.Client, list string, pages int, h http.Header) ([]cred.ModelEntry, error) {
	var out []cred.ModelEntry
	after := ""
	for range pages {
		u := list + "?limit=1000"
		if after != "" {
			u += "&after_id=" + url.QueryEscape(after)
		}
		var page struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
			HasMore bool   `json:"has_more"`
			LastID  string `json:"last_id"`
		}
		if err := cred.GetJSON(ctx, client, u, h, &page); err != nil {
			return nil, err
		}
		for _, m := range page.Data {
			if m.ID != "" {
				out = append(out, cred.ModelEntry{Slug: m.ID, Visibility: "list", Priority: len(out)})
			}
		}
		if !page.HasMore || page.LastID == "" {
			return out, nil
		}
		after = page.LastID
	}
	return nil, fmt.Errorf("模型清单超过 %d 页，不再往下拉", pages)
}
