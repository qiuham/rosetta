package app_test

import (
	"testing"

	"rosetta/account"
)

// 四个新平台（MiniMax、Z.ai、Moonshot、阿里云）三种上游格式：都走 Authorization: Bearer，不发 X-Api-Key；
// 请求路径是各自格式的默认路径（claude /v1/messages、chat /chat/completions、responses /responses）。
func TestAPIKeyPlatforms(t *testing.T) {
	for _, platform := range []string{"minimax", "zai", "moonshot", "aliyun"} {
		t.Run(platform, func(t *testing.T) {
			for _, c := range []struct {
				format, path string
				send         func(e *apiEnv) (int, string)
			}{
				{"claude", "/v1/messages", func(e *apiEnv) (int, string) {
					status, _, body := e.post(claudeCodeBody("test-model", true))
					return status, body
				}},
				{"chat", "/chat/completions", func(e *apiEnv) (int, string) {
					status, _, body := postChat(t, e.srv.URL, testKey, chatBody("test-model", true, false))
					return status, body
				}},
				{"responses", "/responses", func(e *apiEnv) (int, string) {
					status, _, body := postResponses(t, e.srv.URL, piBody("test-model", true))
					return status, body
				}},
			} {
				t.Run(c.format, func(t *testing.T) {
					e := newAPIEnv(t, platform+`: {base_url: "{base}", models: ["test-*"]}`, "",
						apiAccount{id: "a01", auth: account.AuthAPIKey, format: c.format})
					status, body := c.send(e)
					if status != 200 {
						t.Fatalf("%s/%s：%d %s", platform, c.format, status, body)
					}
					reqs := e.models(c.path)
					if len(reqs) != 1 {
						t.Fatalf("%s/%s：上游收到 %d 个请求", platform, c.format, len(reqs))
					}
					r := reqs[0]
					if r.Header.Get("Authorization") != "Bearer test-api-key" || r.Header.Get("X-Api-Key") != "" {
						t.Fatalf("%s/%s：鉴权头 %v", platform, c.format, r.Header)
					}
				})
			}
		})
	}
}
