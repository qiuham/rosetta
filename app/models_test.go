package app_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"rosetta/account"
	"rosetta/store"
	"rosetta/testsupport/fakeapi"

	"rosetta/testsupport/pluginids"
)

// POST /v1/messages/count_tokens 和 GET /v1/models 的端到端测试（假服务）。

// postCount 发一个 count_tokens 请求，返回状态和回复体。
func postCount(t *testing.T, url, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url+"/v1/messages/count_tokens?beta=true", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Api-Key", testKey)
	req.Header.Set("Anthropic-Version", "2023-06-01")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

// TestCountTokensLocal：号是 Codex 订阅号（不写 count_tokens，默认本地估）：不发上游请求，回本地数的 token；记一行请求记录。
func TestCountTokensLocal(t *testing.T) {
	e := newEnv(t, []string{"cx01"}, conf{})
	status, body := postCount(t, e.srv.URL, `{"model":"gpt-6.1-sol","system":"You are Claude Code.","messages":[{"role":"user","content":"列出当前目录"}]}`)
	var v struct {
		InputTokens int `json:"input_tokens"`
	}
	if err := json.Unmarshal([]byte(body), &v); err != nil || status != 200 || v.InputTokens < 5 || v.InputTokens > 30 {
		t.Fatalf("%d：%s", status, body)
	}
	if n := len(e.responses()); n != 0 {
		t.Fatalf("本地估还发了 %d 个上游请求", n)
	}
	e.eventually("请求记录", func() bool {
		rs, _ := e.gw.Store.Requests(context.Background(), store.RequestQuery{Limit: 10})
		return len(rs) == 1 && rs[0].Status == 200 && rs[0].Account == "" && rs[0].Model == "gpt-6.1-sol"
	})
	if status, body := postCount(t, e.srv.URL, `{"model":"no-such-model","messages":[]}`); status != 400 || !strings.Contains(body, "没有号接模型") {
		t.Fatalf("没有号接：%d %s", status, body)
	}
}

// TestCountTokensUpstream：插件设置写 count_tokens: upstream（Anthropic 官方 key）：转给 {base}/v1/messages/count_tokens?beta=true，
// 回复原样回；上游的错误也原样回，不重试。
func TestCountTokensUpstream(t *testing.T) {
	e := newAPIEnv(t, `anthropic: {base_url: "{base}", count_tokens: upstream, models: ["claude-*"]}`, "",
		apiAccount{id: "an01", auth: account.AuthAPIKey})
	in := `{"model":"claude-opus-4-6","messages":[{"role":"user","content":"hi"}]}`
	if status, body := postCount(t, e.srv.URL, in); status != 200 || body != `{"input_tokens":42}` {
		t.Fatalf("%d：%s", status, body)
	}
	reqs := e.fa.Requests()
	last := reqs[len(reqs)-1]
	if last.Path != "/v1/messages/count_tokens?beta=true" || string(last.Body) != in || last.Header.Get("X-Api-Key") != "test-api-key" ||
		last.Header.Get("Anthropic-Version") != "2023-06-01" {
		t.Fatalf("上游收到 %s：%s", last.Path, last.Body)
	}
	e.fa.Push(fakeapi.ClaudeError(429, "rate_limit_error", "slow down"))
	if status, body := postCount(t, e.srv.URL, in); status != 429 || !strings.Contains(body, "rate_limit_error") {
		t.Fatalf("错误：%d %s", status, body)
	}
	if n := len(e.fa.Requests()); n != len(reqs)+1 {
		t.Fatalf("错误时重试了：%d", n-len(reqs))
	}
}

// getModels 发 GET /v1/models，h 是另加的请求头。
func getModels(t *testing.T, url string, h map[string]string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, url+"/v1/models?limit=1000", nil)
	req.Header.Set("Authorization", "Bearer "+testKey)
	for k, v := range h {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

// TestModels：带 anthropic-version 回 Anthropic 格式，不带回 OpenAI 格式；没写模型白名单的号列它的清单（各号的并集），
// 写了白名单的只列不带通配符的名字；清单还空时不列；key 不对回 401。
func TestModels(t *testing.T) {
	e := newAPIEnv(t, `anthropic: {base_url: "{base}"}`, "", apiAccount{id: "an01", auth: account.AuthAPIKey})
	if _, body := getModels(t, e.srv.URL, nil); body != `{"object":"list","data":[]}` {
		t.Fatalf("清单还空：%s", body)
	}
	if _, err := e.gw.Catalog.Sync(context.Background(), pluginids.Anthropic); err != nil {
		t.Fatal(err)
	}
	status, body := getModels(t, e.srv.URL, map[string]string{"Anthropic-Version": "2023-06-01"})
	var a struct {
		Data []struct {
			ID   string `json:"id"`
			Type string `json:"type"`
		} `json:"data"`
		LastID string `json:"last_id"`
	}
	if err := json.Unmarshal([]byte(body), &a); err != nil || status != 200 || len(a.Data) != 3 || a.Data[0].ID != "claude-haiku-4-5" ||
		a.Data[0].Type != "model" || a.LastID != "claude-sonnet-4-5" {
		t.Fatalf("Anthropic 格式 %d：%s", status, body)
	}
	_, body = getModels(t, e.srv.URL, map[string]string{"User-Agent": "pi/1.0"})
	if !strings.HasPrefix(body, `{"object":"list","data":[{"id":"claude-haiku-4-5","object":"model","created":`) {
		t.Fatalf("OpenAI 格式：%s", body)
	}
	req, _ := http.NewRequest(http.MethodGet, e.srv.URL+"/v1/models", nil)
	req.Header.Set("Anthropic-Version", "2023-06-01")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if res.StatusCode != 401 || !strings.Contains(string(b), "authentication_error") {
		t.Fatalf("没带 key：%d %s", res.StatusCode, b)
	}

	w := newAPIEnv(t, `anthropic: {base_url: "{base}", models: ["claude-*", "claude-opus-4-6"]}`, "", apiAccount{id: "an01", auth: account.AuthAPIKey})
	if _, body := getModels(t, w.srv.URL, nil); !strings.Contains(body, `"id":"claude-opus-4-6"`) || strings.Contains(body, "claude-*") {
		t.Fatalf("通配列表：%s", body)
	}
}
