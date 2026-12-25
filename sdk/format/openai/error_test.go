package openai

import "testing"

func TestIsContextLengthError(t *testing.T) {
	cases := []struct {
		name, code, typ, msg string
		want                 bool
	}{
		{"code-exceeded", "context_length_exceeded", "", "", true},
		{"type-too-large", "", "context_too_large", "", true},
		{"code-window", "context_window_exceeded", "", "", true},
		{"窗口英文", "", "", "Your input exceeds the context window of this model. Please adjust your input and try again.", true},
		{"maximum context", "", "", "maximum context length exceeded", true},
		{"claude-too-long", "", "", "prompt is too long: 210000 tokens > 200000 maximum", true},
		{"token-limit", "", "", "context token limit exceeded", true},
		{"grok-input-too-large", "", "", "Failed to start sampling: [input_too_large] The prompt is too long for this model’s context window (612345 tokens > 500000 tokens)", true},
		{"context-canceled", "", "", "context canceled", false},
		{"context-deadline", "", "", "context deadline exceeded", false},
		{"too-many-per-minute", "", "", "too many tokens per minute", false},
		{"billing-too-many", "billing_config_error", "server_error", "documentation mentions too many tokens, but this is a billing configuration failure", false},
		{"billing-describes-context", "billing_config_error", "server_error", "Billing configuration for maximum context length is unavailable", false},
		{"描述性maximum", "server_error", "", "maximum context length is configured for this model", false},
		{"account-deactivated-context-text", "account_deactivated", "invalid_request_error", "account deactivated; context window exceeded", false},
		{"单独input过大", "", "", "input_too_large: image is too large", false},
		{"普通413", "", "", "payload too large", false},
		{"空", "", "", "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := IsContextLengthError(c.code, c.typ, c.msg); got != c.want {
				t.Fatalf("得到 %v，要 %v", got, c.want)
			}
		})
	}
}
