package fakecodex

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func post(ctx context.Context, t *testing.T, url, body string) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer test-access-1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func readAll(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestQueueAndRecord(t *testing.T) {
	fc := New(t)
	fc.Push(Text("resp_1", "你好"), UsageLimit(429, time.Unix(1763600000, 0), 18000))
	ctx := context.Background()

	r1 := post(ctx, t, fc.URL+"/backend-api/codex/responses", `{"model":"gpt-5.5"}`)
	if r1.StatusCode != 200 || r1.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("第 1 个回复：%d %s", r1.StatusCode, r1.Header.Get("Content-Type"))
	}
	body := readAll(t, r1)
	for _, name := range []string{"response.created", "response.output_text.delta", "response.completed"} {
		if !strings.Contains(body, "event: "+name+"\n") {
			t.Errorf("流里没有 %s", name)
		}
	}

	r2 := post(ctx, t, fc.URL+"/responses", `{}`)
	if b := readAll(t, r2); r2.StatusCode != 429 ||
		b != `{"error":{"message":"The usage limit has been reached","plan_type":"plus","resets_at":1763600000,"resets_in_seconds":18000,"type":"usage_limit_reached"}}` {
		t.Fatalf("第 2 个回复：%d %s", r2.StatusCode, b)
	}

	r3 := post(ctx, t, fc.URL+"/responses", `{}`)
	if readAll(t, r3); r3.StatusCode != 500 {
		t.Fatalf("排空后应该回 500：%d", r3.StatusCode)
	}

	reqs := fc.Requests()
	if len(reqs) != 3 || reqs[0].Path != "/backend-api/codex/responses" || string(reqs[0].Body) != `{"model":"gpt-5.5"}` ||
		reqs[0].Header.Get("Authorization") != "Bearer test-access-1" {
		t.Fatalf("记录：%d 个，第 1 个 %s", len(reqs), reqs[0].Path)
	}
}

func TestTokenEndpoint(t *testing.T) {
	fc := New(t)
	fc.PushToken(Token("test-access-2", "test-refresh-2", "acct-1", time.Hour), TokenReused())
	ctx := context.Background()

	var tok struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		IDToken      string `json:"id_token"`
		ExpiresIn    int64  `json:"expires_in"`
	}
	r1 := post(ctx, t, fc.URL+"/oauth/token", "grant_type=refresh_token")
	if err := json.Unmarshal([]byte(readAll(t, r1)), &tok); err != nil {
		t.Fatal(err)
	}
	if tok.AccessToken != "test-access-2" || tok.RefreshToken != "test-refresh-2" || tok.ExpiresIn != 3600 {
		t.Fatal("刷新回复的字段不对")
	}
	parts := strings.Split(tok.IDToken, ".")
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || !strings.Contains(string(payload), `"chatgpt_account_id":"acct-1"`) {
		t.Fatalf("id_token 载荷：%s %v", payload, err)
	}

	r2 := post(ctx, t, fc.URL+"/oauth/token", "grant_type=refresh_token")
	if b := readAll(t, r2); r2.StatusCode != 401 || !strings.Contains(b, `"code":"refresh_token_reused"`) {
		t.Fatalf("refresh_token_reused：%d %s", r2.StatusCode, b)
	}
}

func TestHangUntilCanceled(t *testing.T) {
	fc := New(t)
	rep := Text("resp_h", "等着")
	rep.Events = rep.Events[:3]
	rep.Hang = true
	fc.Push(rep)
	ctx, cancel := context.WithCancel(context.Background())
	resp := post(ctx, t, fc.URL+"/responses", `{}`)
	buf := make([]byte, 64)
	if _, err := resp.Body.Read(buf); err != nil {
		t.Fatal(err)
	}
	cancel()
	_ = resp.Body.Close()
	deadline := time.Now().Add(5 * time.Second)
	for fc.Canceled() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("假服务没看到客户端断开")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestUnknownPath(t *testing.T) {
	fc := New(t)
	r := post(context.Background(), t, fc.URL+"/v1/other", `{}`)
	if readAll(t, r); r.StatusCode != 404 {
		t.Fatalf("状态码 %d", r.StatusCode)
	}
}

func TestFailedAndErrorEvent(t *testing.T) {
	for _, rep := range []Reply{Overloaded(true), ErrorEvent("resp_e", "rate_limit_exceeded", "慢")} {
		last := rep.Events[len(rep.Events)-1]
		var v map[string]any
		if err := json.Unmarshal([]byte(last.Data), &v); err != nil || v["type"] != last.Name {
			t.Fatalf("事件 %s 的 type 字段：%v", last.Name, v["type"])
		}
	}
	if Overloaded(false).Status != 503 {
		t.Fatal("Overloaded(false) 应该回 503")
	}
}

func get(t *testing.T, url string) (int, string) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, readAll(t, resp)
}

// /models 按 client_version 过滤；/responses 收到最低版本更高的模型回 400 model_not_found；
// 合成流的 message 带 phase，有 response.metadata 和 x-codex-* 头。
func TestCatalogEndpoints(t *testing.T) {
	fc := New(t)
	st, body := get(t, fc.URL+"/backend-api/codex/models?client_version=0.146.0")
	var ms struct{ Models []CatalogModel }
	if err := json.Unmarshal([]byte(body), &ms); err != nil || st != 200 || len(ms.Models) != 4 || ms.Models[0].Slug != "gpt-5.6-sol" {
		t.Fatalf("/models：%d %s", st, body)
	}

	req, _ := http.NewRequest(http.MethodPost, fc.URL+"/responses", strings.NewReader(`{"model":"gpt-6.1-sol"}`))
	req.Header.Set("Version", "0.146.0")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if b := readAll(t, resp); resp.StatusCode != 400 ||
		b != `{"error":{"code":"model_not_found","message":"The 'gpt-6.1-sol' model is not supported when using Codex with a ChatGPT account.","type":"invalid_request_error"}}` {
		t.Fatalf("版本太低：%d %s", resp.StatusCode, b)
	}

	fc.Push(Text("resp_1", "你好"))
	req, _ = http.NewRequest(http.MethodPost, fc.URL+"/responses", strings.NewReader(`{"model":"gpt-6.1-sol"}`))
	req.Header.Set("Version", "0.171.0")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b := readAll(t, resp)
	if resp.StatusCode != 200 || resp.Header.Get("X-Codex-Plan-Type") == "" || resp.Header.Get("X-Codex-Primary-Used-Percent") == "" ||
		!strings.Contains(b, `"phase":"final_answer"`) || !strings.Contains(b, "event: response.metadata\n") ||
		strings.Index(b, "response.metadata") > strings.Index(b, "response.output_text.done") {
		t.Fatalf("流：%d %v\n%s", resp.StatusCode, resp.Header, b)
	}
}
