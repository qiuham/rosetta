package app_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"rosetta/account"
	"rosetta/admin"
	"rosetta/app"
	"rosetta/store"
	"rosetta/store/sqlite"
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

// 凭据槽位和能力的统一解析：百炼主 API Key + 附属阿里云 OAuth、MiniMax 主 API Key + 附属 OAuth、GLM/Kimi 单 Key。
func TestDescribeAccountCredentialSlots(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "rosetta.yaml"), []byte("listen: 127.0.0.1:0\ndatabase: data/rosetta.db\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := sqlite.Open(ctx, filepath.Join(dir, "data", "rosetta.db"))
	if err != nil {
		t.Fatal(err)
	}
	accts := []store.Account{
		{ID: "bl", Platform: "aliyun", Preset: "bailian_token_plan", Auth: account.AuthAPIKey, Billing: account.BillingSubscription, Format: "claude", Enabled: true},
		{ID: "mm", Platform: "minimax", Preset: "minimax_token_plan", Auth: account.AuthAPIKey, Billing: account.BillingSubscription, Format: "claude", Enabled: true},
		{ID: "gl", Platform: "zai", Preset: "glm_coding_plan", Auth: account.AuthAPIKey, Billing: account.BillingSubscription, Format: "claude", Enabled: true},
		{ID: "km", Platform: "moonshot", Preset: "kimi_code", Auth: account.AuthAPIKey, Billing: account.BillingSubscription, Format: "claude", Enabled: true},
		{ID: "ds", Platform: "deepseek", Preset: "deepseek_api", Auth: account.AuthAPIKey, Billing: account.BillingMetered, Format: "claude", Enabled: true},
		{ID: "cxr", Platform: "openai", Preset: "chatgpt_codex", Auth: account.AuthOAuth, Billing: account.BillingSubscription, Format: "responses", Enabled: true},
		{ID: "blproxy", Platform: "aliyun", Preset: "bailian_token_plan", Auth: account.AuthAPIKey, Billing: account.BillingSubscription, Format: "claude",
			BaseURL: "https://proxy.example/anthropic", Enabled: true},
		{ID: "glproxy", Platform: "zai", Preset: "glm_coding_plan", Auth: account.AuthAPIKey, Billing: account.BillingSubscription, Format: "claude",
			BaseURL: "https://proxy.example/api", Enabled: true},
	}
	for _, a := range accts {
		c := store.Credential{AccessToken: "sk-test", State: store.StateOK}
		if a.ID == "cxr" {
			c = store.Credential{AccessToken: "a", RefreshToken: "r", State: store.StateRelogin}
		}
		if err := st.AddAccount(ctx, a, c); err != nil {
			t.Fatal(err)
		}
	}
	_ = st.Close()
	gw, err := app.New(dir, app.Options{Poll: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = gw.Close() }()
	view := func(id string) admin.AccountCredentialView {
		t.Helper()
		as, err := gw.Store.Accounts(ctx)
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(as, func(a store.Account) bool { return a.ID == id })
		if i < 0 {
			t.Fatalf("没有账号 %s", id)
		}
		bs, err := gw.Store.Credentials(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return gw.DescribeAccount(as[i].Business(), bs)
	}
	cred := func(v admin.AccountCredentialView, id string) admin.CredentialDoc {
		t.Helper()
		for _, c := range v.Credentials {
			if c.Slot == id {
				return c
			}
		}
		t.Fatalf("没有槽位 %s", id)
		return admin.CredentialDoc{}
	}
	// 百炼没授权阿里云 OAuth：不能查额度，主 Key 仍能推理/拉清单，附属槽位可授权。
	v := view("bl")
	if v.UsageCapability != "unsupported" || !strings.Contains(v.UsageHint, "阿里云 OAuth") {
		t.Fatalf("百炼未授权：%+v", v)
	}
	if c := cred(v, "primary"); !c.Ready || !slices.Contains(c.Capabilities, "inference") || slices.Contains(c.Capabilities, "quota") || c.CanAuthorize {
		t.Fatalf("百炼主槽位：%+v", c)
	}
	if c := cred(v, "aliyun_oauth"); c.Configured || c.Ready || !c.CanAuthorize || c.Flow != "redirect" || !strings.Contains(c.Missing, "阿里云 OAuth") {
		t.Fatalf("百炼附属槽位未授权：%+v", c)
	}
	if len(cred(v, "aliyun_oauth").DefaultWindows) != 2 {
		t.Fatalf("百炼默认窗口：%+v", cred(v, "aliyun_oauth"))
	}
	if err := gw.Store.SaveSlotCredential(ctx, "bl", "aliyun_oauth", "oauth", store.Credential{AccessToken: "at", RefreshToken: "rt", State: store.StateOK}); err != nil {
		t.Fatal(err)
	}
	v = view("bl")
	if v.UsageCapability != "quota" || v.UsageHint != "" {
		t.Fatalf("百炼授权后：%+v", v)
	}
	if c := cred(v, "aliyun_oauth"); !c.Configured || !c.Ready || !c.CanAuthorize || !c.CanRemove ||
		!slices.Equal(c.Capabilities, []string{"quota", "plan", "subscription_until"}) {
		t.Fatalf("百炼附属槽位已授权：%+v", c)
	}
	// MiniMax：主 Key 查额度；附属设备码 OAuth 查套餐/到期，没授权时不影响额度。
	v = view("mm")
	if v.UsageCapability != "quota" || v.UsageHint != "" {
		t.Fatalf("MiniMax：%+v", v)
	}
	if c := cred(v, "primary"); !c.Ready || !slices.Contains(c.Capabilities, "quota") {
		t.Fatalf("MiniMax 主槽位：%+v", c)
	}
	if c := cred(v, "minimax_oauth"); c.Configured || !c.CanAuthorize || c.Flow != "device" || c.Missing == "" {
		t.Fatalf("MiniMax 附属槽位：%+v", c)
	}
	// GLM/Kimi 单 Key 全覆盖；默认窗口由槽位声明。
	v = view("gl")
	if v.UsageCapability != "quota" || len(v.Credentials) != 1 || !slices.Contains(cred(v, "primary").Capabilities, "subscription_until") {
		t.Fatalf("GLM：%+v", v)
	}
	v = view("km")
	if v.UsageCapability != "quota" || !slices.Equal(cred(v, "primary").DefaultWindows, []int{300, 43200}) {
		t.Fatalf("Kimi：%+v", v)
	}
	// 按量 API Key 的余额能力也来自槽位声明 + 入口支持。
	v = view("ds")
	if v.UsageCapability != "balance" || !slices.Contains(cred(v, "primary").Capabilities, "balance") {
		t.Fatalf("DeepSeek 余额：%+v", v)
	}
	// 主凭据要重新登录：没有可用能力，提示主凭据不可用。
	v = view("cxr")
	if v.UsageCapability != "unsupported" || v.UsageHint != "主凭据不可用" {
		t.Fatalf("OpenAI 需要重新登录：%+v", v)
	}
	if c := cred(v, "primary"); !c.Configured || c.Ready || c.Missing != "凭据不可用" || len(c.Capabilities) != 0 {
		t.Fatalf("主凭据不可用：%+v", c)
	}
	// 同一个号配了不支持额度的自定义地址：主槽位仍保留 inference/models，只是额度能力没了；
	// 附属 OAuth 槽位不能授权、不提示缺授权。
	v = view("blproxy")
	if v.UsageCapability != "unsupported" || v.UsageHint != "" {
		t.Fatalf("百炼自定义地址：%+v", v)
	}
	if c := cred(v, "primary"); !slices.Equal(c.Capabilities, []string{"inference", "models"}) {
		t.Fatalf("百炼自定义地址主槽位：%+v", c)
	}
	if c := cred(v, "aliyun_oauth"); c.CanAuthorize || c.CanRemove || c.Missing != "" {
		t.Fatalf("百炼自定义地址附属槽位：%+v", c)
	}
	v = view("glproxy")
	if v.UsageCapability != "unsupported" || v.UsageHint != "" || !slices.Equal(cred(v, "primary").Capabilities, []string{"inference", "models"}) {
		t.Fatalf("GLM 自定义地址：%+v", v)
	}
}
