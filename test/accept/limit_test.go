package accept_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"rosetta/testsupport/fakecodex"
)

// 验收第 2 条：429 usage_limit_reached 换账号，原账号冷却到 resets_at；只剩一个账号时回真实的错误。

// synthBody 是合成的请求（不依赖私有抓包）。
func synthBody(t testing.TB, model string) []byte {
	t.Helper()
	return mustJSON(t, map[string]any{
		"model": model, "max_tokens": 1000, "stream": true,
		"system":   []any{map[string]any{"type": "text", "text": "你是写代码的助手。"}},
		"metadata": map[string]any{"user_id": `{"device_id":"d0","account_uuid":"","session_id":"11111111-2222-3333-4444-555555555555"}`},
		"messages": []any{map[string]any{"role": "user", "content": "读一下 main.go"}},
	})
}

func TestUsageLimitSwitch(t *testing.T) {
	for _, c := range []struct {
		name      string
		resetsAt  time.Time
		inSeconds int
	}{
		{"resets_at", time.Now().Add(5 * time.Hour).Truncate(time.Second), 0},
		{"resets_in_seconds", time.Time{}, 7200},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t, envOpt{accounts: []string{"cx01", "cx02"}})
			e.fc.Push(fakecodex.UsageLimit(http.StatusTooManyRequests, c.resetsAt, c.inSeconds), fakecodex.Text("resp_1", "好的。"))
			t0 := time.Now()
			m := stream(t, e.post(synthBody(t, "claude-sonnet-4-5")))
			if len(m.Content) != 1 || m.Content[0].Text != "好的。" {
				t.Fatalf("回复：%+v", m)
			}
			reqs := e.responses()
			// 同一个会话粘在哪个号上由散列定：先挑到的叫 first，换到的叫 other。
			if len(reqs) != 2 || reqs[0].Header.Get("Chatgpt-Account-Id") == reqs[1].Header.Get("Chatgpt-Account-Id") {
				t.Fatalf("上游请求 %d 个，应该换了号", len(reqs))
			}
			first := strings.TrimPrefix(reqs[0].Header.Get("Chatgpt-Account-Id"), "acct-")
			other := reqs[1].Header.Get("Chatgpt-Account-Id")
			want := c.resetsAt
			if want.IsZero() {
				want = t0.Add(time.Duration(c.inSeconds) * time.Second)
			}
			cools := e.gw.Pool.Active()
			if len(cools) != 1 || cools[0].Account != first || cools[0].Rule != "codex.429-usage-limit" ||
				cools[0].Until.Sub(want).Abs() > 2*time.Second {
				t.Fatalf("冷却：%+v，想要 %s 到 %s", cools, first, want.UTC().Format(time.RFC3339))
			}
			t.Logf("%s 冷却到 %s（想要 %s），换号成功", first, cools[0].Until.UTC().Format(time.RFC3339), want.UTC().Format(time.RFC3339))

			// 冷却中的号不再被挑：同一个会话的下一个请求直接用另一个号。
			e.fc.Push(fakecodex.Text("resp_2", "又好了。"))
			stream(t, e.post(synthBody(t, "claude-sonnet-4-5")))
			if r := e.responses(); len(r) != 3 || r[2].Header.Get("Chatgpt-Account-Id") != other {
				t.Fatalf("冷却中还挑了 %s", first)
			}
		})
	}
}

func TestSingleAccountRealError(t *testing.T) {
	e := newEnv(t, envOpt{accounts: []string{"cx01"}})
	rep := fakecodex.UsageLimit(http.StatusTooManyRequests, time.Now().Add(time.Hour), 0)
	e.fc.Push(rep)
	r := e.post(synthBody(t, "claude-sonnet-4-5"))
	var body struct {
		Type  string
		Error struct{ Type, Message string }
	}
	if err := json.Unmarshal(r.Body, &body); err != nil {
		t.Fatalf("回复不是 JSON：%s", short(r.Body))
	}
	if r.Status != http.StatusTooManyRequests || body.Type != "error" || body.Error.Type != "rate_limit_error" ||
		!strings.Contains(rep.Body, body.Error.Message) || body.Error.Message == "" {
		t.Fatalf("回复：%d %s", r.Status, r.Body)
	}
	if n := len(e.responses()); n != 1 {
		t.Fatalf("上游应该只收到 1 个请求，收到 %d 个", n)
	}
	t.Logf("客户端收到 %d %s", r.Status, r.Body)
}
