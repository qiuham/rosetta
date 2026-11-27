package app_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"rosetta/admin"
	"rosetta/store"
	"rosetta/testsupport/fakecodex"
)

// usageText 是数据库里号 id 的额度，一行一个窗口：scope/长度/已用/重置时刻（Unix 秒）。
func usageText(t *testing.T, st store.Store, id string) []string {
	t.Helper()
	us, err := st.Usage(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, u := range us {
		if u.Account == id {
			reset := int64(0)
			if !u.ResetAt.IsZero() {
				reset = u.ResetAt.Unix()
			}
			out = append(out, fmt.Sprintf("%s/%d/%g/%d", u.Scope, u.Minutes, u.UsedPercent, reset))
		}
	}
	return out
}

// 手动查额度（Gateway.Probe）在 Codex 登录号上：发 GET …/backend-api/wham/usage（交互式 Codex 的头），读出 5 小时、7 天两个窗口，
// 回给管理员，也记进数据库（和对话回复头的 x-codex-* 是同一行）。
func TestQuotaQueryCodex(t *testing.T) {
	e := newEnv(t, []string{"cx01"}, conf{})
	if err := e.gw.Refresh(); err != nil {
		t.Fatal(err)
	}
	res, err := e.gw.Probe(context.Background(), "cx01")
	if got := probeText(res); err != nil || got != "200//300/42/2026-11-29T18:23:54Z,/10080/18.5/2026-11-30T00:53:20Z" {
		t.Fatalf("查额度：%s %v", got, err)
	}
	var got fakecodex.Recorded
	for _, r := range e.fc.Requests() {
		if strings.HasSuffix(r.Path, "/wham/usage") {
			got = r
		}
	}
	if got.Path != "/backend-api/wham/usage" || !strings.HasPrefix(got.Header.Get("User-Agent"), "codex-tui/") ||
		got.Header.Get("X-Openai-Codex-Luna-Reserve") != "1" || got.Header.Get("Chatgpt-Account-Id") == "" || len(got.Body) != 0 {
		t.Fatalf("上游收到：%s %v", got.Path, got.Header)
	}
	want := "/300/42/1795976634,/10080/18.5/1796000000"
	e.eventually("额度写进数据库", func() bool { return strings.Join(usageText(t, e.gw.Store, "cx01"), ",") == want })
}

// 手动查额度在 Google 登录号上：发 retrieveUserQuotaSummary，每组每个窗口一行（scope 是组名）；拉模型清单时顺路记每个模型的
// quotaInfo（scope 是模型名，窗口长度 0）。
func TestQuotaQueryAntigravity(t *testing.T) {
	e := newAGEnv(t, "proj-1")
	if err := e.gw.Refresh(); err != nil {
		t.Fatal(err)
	}
	res, err := e.gw.Probe(context.Background(), "ag01")
	if got := probeText(res); err != nil || got != "200/Gemini Models/10080/10/2026-12-01T04:49:33Z,Gemini Models/300/25/2026-11-24T22:09:36Z,"+
		"Claude and GPT models/300/0/2026-11-24T22:24:40Z" {
		t.Fatalf("查额度：%s %v", got, err)
	}
	calls := e.fa.Calls("retrieveUserQuotaSummary")
	if len(calls) != 1 || string(calls[0].Body) != `{"project":"proj-1"}` || calls[0].Proto != "HTTP/1.1" ||
		!strings.HasPrefix(calls[0].Header.Get("User-Agent"), "antigravity/cli/1.5.18 ") {
		t.Fatalf("上游收到 %d 个：%+v", len(calls), calls)
	}
	groups := "Claude and GPT models/300/0/1795559080,Gemini Models/300/25/1795558176,Gemini Models/10080/10/1796100573" // fakeag.QuotaSummary
	e.eventuallyUsage(t, groups)

	if _, err := e.gw.Catalog.SyncAccount(context.Background(), "ag01"); err != nil {
		t.Fatal(err)
	}
	reset := time.Date(2026, 11, 20, 15, 0, 0, 0, time.UTC).Unix()
	e.eventuallyUsage(t, fmt.Sprintf("%s,claude-opus-4-6-thinking/0/20/%d,gemini-4-neon-high/0/20/%d,gemini-4-neon-low/0/20/%d", groups, reset, reset, reset))
}

// probeText 是查额度的结果写成一行：状态码（出错时接着写错误），再一个窗口一段 scope/长度/已用/重置时刻。
func probeText(res admin.ProbeResult) string {
	var ws []string
	for _, u := range res.Usage {
		reset := ""
		if u.ResetAt != nil {
			reset = *u.ResetAt
		}
		ws = append(ws, fmt.Sprintf("%s/%d/%g/%s", u.Scope, u.Minutes, u.UsedPercent, reset))
	}
	return fmt.Sprint(res.Status, res.Error, "/", strings.Join(ws, ","))
}

func (e *agEnv) eventuallyUsage(t *testing.T, want string) {
	t.Helper()
	var got []string
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if got = usageText(t, e.gw.Store, "ag01"); strings.Join(got, ",") == want {
			return
		}
	}
	t.Fatalf("数据库里的额度：%v\n要：%s", got, want)
}
