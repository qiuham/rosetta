package core

import "testing"

// 消息种类：WebSocket 取 JSON 的 type；SSE 先看 event: 行，没有时看 data: 的 JSON；一次回完的正文看 JSON；取不到写 -。不带内容。
func TestEventType(t *testing.T) {
	for _, c := range []struct {
		frame string
		ws    bool
		want  string
	}{
		{`{"type":"response.created","response":{"text":"secret"}}`, true, "response.created"},
		{`not json`, true, "-"},
		{"event: message_start\ndata: {\"type\":\"message_start\"}\n\n", false, "message_start"},
		{"data: {\"type\":\"response.output_text.delta\",\"delta\":\"secret\"}\n\n", false, "response.output_text.delta"},
		{"data: [DONE]\n\n", false, "-"},
		{`{"type":"message","content":[]}`, false, "message"},
		{": ping\n\n", false, "-"},
	} {
		if got := eventType([]byte(c.frame), c.ws); got != c.want {
			t.Errorf("%q：%q，要 %q", c.frame, got, c.want)
		}
	}
}
