package openai

import (
	"context"
	"net/http"
	"net/url"

	"rosetta/sdk/cred"
)

// Models 见 cred.ModelLister。GET {BaseURL}/models?client_version=<version>，version 是当前生效的版本号（同发对话），头和发对话一样。
func (e *Executor) Models(ctx context.Context, acct cred.Account, client *http.Client) ([]cred.ModelEntry, error) {
	version := e.version(acct)
	api := e.api(acct)
	c, err := e.tokens.Token(ctx, acct, client)
	if err != nil {
		return nil, err
	}
	h := cred.MergeHeaders(api.APIHeaders, acct.Headers, version)
	setAuth(h, c)
	h.Set("Accept", "application/json")
	var body struct {
		Models []struct {
			Slug       string `json:"slug"`
			Visibility string `json:"visibility"`
			Priority   int    `json:"priority"`
			MinVersion string `json:"minimal_client_version"`
		} `json:"models"`
	}
	if err := cred.GetJSON(ctx, client, cred.Base(acct, e.opt.BaseURL)+api.ModelsPath+"?client_version="+url.QueryEscape(version), h, &body); err != nil {
		return nil, err
	}
	out := make([]cred.ModelEntry, 0, len(body.Models))
	for _, m := range body.Models {
		if m.Slug != "" {
			out = append(out, cred.ModelEntry{Slug: m.Slug, Visibility: m.Visibility, Priority: m.Priority, MinVersion: m.MinVersion})
		}
	}
	return out, nil
}
