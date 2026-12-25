package codex

import "testing"

func TestOfficialOAuthHost(t *testing.T) {
	cases := map[string]bool{
		"https://chatgpt.com/backend-api/codex":              true,
		"https://foo.chatgpt.com/x":                          true,
		"https://chatgpt-staging.com/backend-api/codex":      true,
		"https://api.chatgpt-staging.com/x":                  true,
		"https://chatgpt.com./backend-api/codex":             true,
		"https://api.openai.com/v1":                          true,
		"https://gov.api.openai.com/v1":                      true,
		"https://eu.api.openai.com/v1":                       true,
		"https://mtls.api.openai.com/v1":                     true,
		"https://api.openai.org/v1":                          true,
		"https://api.openai-staging.com/v1":                  true,
		"https://chatgpt.com:443/backend-api/codex":          true,
		"https://chatgpt.com:8443/backend-api/codex":         false,
		"https://user@chatgpt.com/backend-api/codex":         false,
		"https://chatgpt.com/backend-api/codex#frag":         false,
		"http://chatgpt.com/backend-api/codex":               false,
		"https://chatgpt.com.evil.example/backend-api/codex": false,
		"https://evilchatgpt.com/backend-api/codex":          false,
		"https://relay.example.com/backend-api/codex":        false,
		"https://unknown.api.openai.com/v1":                  false,
		"https://chat.openai.com/backend-api/codex":          true,
	}
	for u, want := range cases {
		if got := officialOAuthHost(u); got != want {
			t.Errorf("officialOAuthHost(%q)=%v，要 %v", u, got, want)
		}
	}
}
