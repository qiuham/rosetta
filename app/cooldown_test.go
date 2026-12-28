package app_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"rosetta/store"
	"rosetta/testsupport/fakecodex"
)

// 冷却开关：全局、插件、账号任一层关了，失败照常换号/回错，但不记冷却。
func TestDisableCoolingSwitches(t *testing.T) {
	yes := true
	cases := []struct {
		name  string
		setup func(t *testing.T)
	}{
		{"全局", func(t *testing.T) {
			e := newEnv(t, []string{"cx01"}, conf{limits: "limits: {first_byte_timeout: 5s, idle_timeout: 5s, max_retry_wait: 1s, disable_cooling: true}\n"})
			assertNoCooldownAfter429(t, e)
		}},
		{"插件", func(t *testing.T) {
			e := newEnv(t, []string{"cx01"}, conf{options: "      disable_cooling: true\n"})
			assertNoCooldownAfter429(t, e)
		}},
		{"账号", func(t *testing.T) {
			e := newEnv(t, []string{"cx01"}, conf{})
			ctx := context.Background()
			if err := e.gw.Store.UpdateAccount(ctx, "cx01", store.AccountChange{DisableCooling: &yes}); err != nil {
				t.Fatal(err)
			}
			if err := e.gw.Refresh(); err != nil {
				t.Fatal(err)
			}
			assertNoCooldownAfter429(t, e)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) { tc.setup(t) })
	}
}

func assertNoCooldownAfter429(t *testing.T, e *env) {
	t.Helper()
	e.fc.Push(fakecodex.UsageLimit(http.StatusTooManyRequests, time.Now().Add(time.Hour), 0))
	res := e.post(context.Background(), round1Body())
	if res.StatusCode == http.StatusOK {
		t.Fatalf("只有 cx01 的号，额度用完不该成功")
	}
	if cools := e.gw.Pool.Active(); len(cools) != 0 {
		t.Fatalf("冷却开关关了，不该记冷却：%+v", cools)
	}
}

// 关冷却不能吞掉上游封号：预设 KindDisabled 照常停用账号。
func TestDisableCoolingDoesNotSwallowAccountDisable(t *testing.T) {
	e := newEnv(t, []string{"cx01", "cx02"}, conf{limits: "limits: {first_byte_timeout: 5s, idle_timeout: 5s, max_retry_wait: 1s, disable_cooling: true}\n"})
	e.fc.Push(fakecodex.Reply{Status: http.StatusUnauthorized,
		Body: `{"error":{"message":"Your OpenAI account has been deactivated.","type":"invalid_request_error","code":"account_deactivated"}}`},
		fakecodex.Text("resp_2", "另一个号答的。"))
	res := e.post(context.Background(), round1Body())
	content, _ := assemble(t, sseEvents(t, res.Body))
	if res.StatusCode != http.StatusOK || len(content) != 1 || content[0]["text"] != "另一个号答的。" {
		t.Fatalf("要换号：%d %v", res.StatusCode, content)
	}
	bad := "cx01"
	if e.responses()[0].Header.Get("Authorization") == "Bearer test-access-cx02" {
		bad = "cx02"
	}
	e.eventually("号被停用", func() bool {
		a, ok := accountOf(e, bad)
		return ok && !a.Enabled && a.DisabledReason == "disable: account_deactivated"
	})
}
