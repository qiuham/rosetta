package admin_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"rosetta/store"
)

// 批量导入的测试：样本照真实格式的字段（CPA 认证文件、sub2api 导出、rosetta 凭据），令牌都是合成的 test-…。

type importRow struct {
	Key, Format, Platform, Auth, Name, Email, Action, Account, Reason string
	Renamed                                                           bool
	Carried                                                           []struct{ From, To string }
	Dropped                                                           []struct{ Field, Reason string }
}

// summary 是一行的要点：格式 平台 结果 名字 号 | 带过来的 | 没带过来的。
func (r importRow) summary() string {
	var c, d []string
	for _, x := range r.Carried {
		c = append(c, x.From+">"+x.To)
	}
	for _, x := range r.Dropped {
		d = append(d, x.Field)
	}
	return fmt.Sprintf("%s %s %s %s %s | %s | %s", r.Format, r.Platform, r.Action, r.Name, r.Account, strings.Join(c, ","), strings.Join(d, ","))
}

type source struct {
	Name string `json:"name"`
	Data []byte `json:"data"`
}

// postImport 调预览（commit 为假）或导入，回每行（按 key）。回复里不能有令牌。
func postImport(t *testing.T, e *env, commit bool, body map[string]any) map[string]importRow {
	t.Helper()
	b, _ := json.Marshal(body)
	p := "/api/accounts/import/preview"
	if commit {
		p = "/api/accounts/import"
	}
	code, raw := e.do(http.MethodPost, p, e.admin, string(b))
	if code != http.StatusOK {
		t.Fatalf("%s：%d %s", p, code, raw)
	}
	for _, secret := range []string{"test-access", "test-refresh", "test-key"} {
		if strings.Contains(raw, secret) {
			t.Fatalf("回复里有令牌：%s", raw)
		}
	}
	var r struct{ Rows []importRow }
	must(t, json.Unmarshal([]byte(raw), &r))
	out := map[string]importRow{}
	for _, x := range r.Rows {
		out[x.Key] = x
	}
	return out
}

// wantRows 比每行的要点（summary）；reasons 里的行还要求原因含这段字。
func wantRows(t *testing.T, rows map[string]importRow, want, reasons map[string]string) {
	t.Helper()
	if len(rows) != len(want) {
		t.Errorf("要 %d 行，有 %d 行：%v", len(want), len(rows), slices.Sorted(maps.Keys(rows)))
	}
	for k, w := range want {
		if got := rows[k].summary(); got != w {
			t.Errorf("%s：\n  有 %q（%s）\n  要 %q", k, got, rows[k].Reason, w)
		}
	}
	for k, w := range reasons {
		if !strings.Contains(rows[k].Reason, w) {
			t.Errorf("%s 的原因：%q，要有 %q", k, rows[k].Reason, w)
		}
	}
}

// wantEq 比两个值写成文字以后一样。
func wantEq(t *testing.T, what string, got, want any) {
	t.Helper()
	if g, w := fmt.Sprint(got), fmt.Sprint(want); g != w {
		t.Errorf("%s：有 %s，要 %s", what, g, w)
	}
}

func accountsOf(t *testing.T, e *env) map[string]store.Account {
	t.Helper()
	as, err := e.st.Accounts(context.Background())
	must(t, err)
	out := map[string]store.Account{}
	for _, a := range as {
		out[a.ID] = a
	}
	return out
}

func credOf(t *testing.T, e *env, id string) store.Credential {
	t.Helper()
	as, err := e.st.Accounts(context.Background())
	must(t, err)
	for _, a := range as {
		if a.ID == id {
			c, err := e.st.Credential(context.Background(), id, a.InferenceSlot)
			must(t, err)
			return c
		}
	}
	t.Fatalf("没有账号 %s", id)
	return store.Credential{}
}

func jsonOf(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

func zipOf(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, n := range slices.Sorted(maps.Keys(files)) {
		w, err := zw.Create(n)
		must(t, err)
		_, _ = w.Write(files[n])
	}
	must(t, zw.Close())
	return buf.Bytes()
}

// cpaZip 是一个 CPA 认证目录打的 zip（合成）：claude（带代理、优先级、备注、排除模型、模型别名、prefix、weight）、
// codex 两个（一个邮箱同已有的 cx01，一个文件名同已有的 cx02）、和 cx02.json 同一个号的 zz-dup.json、antigravity、
// gemini（没有对应的平台）、readme.txt（不是 .json）、__MACOSX（不算）。
func cpaZip(t *testing.T) []byte {
	claude := map[string]any{"type": "claude", "access_token": "test-access-c", "refresh_token": "test-refresh-c",
		"email": "a@example.invalid", "account_uuid": "acct-1", "organization_uuid": "org-1", "expired": "2026-12-01T00:00:00Z",
		"last_refresh": "2026-11-26T00:00:00Z", "claude_device_ids": []string{strings.Repeat("ab", 32)},
		"proxy_url": "socks5://127.0.0.1:1080", "priority": 5, "prefix": "team", "note": "甲的号", "weight": 3,
		"excluded_models": []string{"claude-haiku-*"}, "model_aliases": []map[string]string{{"name": "claude-opus-5-5-high", "alias": "claude-opus-5-5"}}}
	codexNew := map[string]any{"type": "codex", "access_token": "test-access-n", "refresh_token": "test-refresh-n", "email": "n@example.invalid"}
	return zipOf(t, map[string][]byte{
		"auths/claude-a@example.invalid.json": jsonOf(claude),
		"auths/codex-cx01.json": jsonOf(map[string]any{"type": "codex", "access_token": "test-access-x", "refresh_token": "test-refresh-x",
			"email": "CX01@example.invalid", "proxy_url": "http://127.0.0.1:8080"}),
		"auths/cx02.json":   jsonOf(codexNew),
		"auths/zz-dup.json": jsonOf(codexNew),
		"auths/antigravity-g.json": jsonOf(map[string]any{"type": "antigravity", "access_token": "test-access-g", "refresh_token": "test-refresh-g",
			"email": "g@example.invalid", "project_id": "proj-1", "expires_in": 3599, "timestamp": 1764100000000, "disabled": true}),
		"auths/gemini-x.json": jsonOf(map[string]any{"type": "gemini", "token": map[string]any{"access_token": "test-access-y"}}),
		"auths/readme.txt":    []byte("hello"),
		"__MACOSX/._x.json":   []byte("junk"),
	})
}

// CPA 的认证目录打成 zip：认出平台；同一个号认出已有的 cx01（只换令牌）；重名加后缀；这次上传里重复的跳过；
// 设置带过来、没带过来的列出；预览不写库，导入和预览一样；再导入一次不新建。
func TestImportCPAZip(t *testing.T) {
	e, _ := newOAuthEnv(t)
	body := map[string]any{"platform": "openai", "sources": []source{{Name: "cpa.zip", Data: cpaZip(t)}}}
	n := len(accountsOf(t, e))
	rows := postImport(t, e, false, body)
	wantEq(t, "预览后的号数", len(accountsOf(t, e)), n)
	const z = "cpa.zip/auths/"
	want := map[string]string{
		z + "claude-a@example.invalid.json": "cpa anthropic add claude-a-example.invalid claude-a-example.invalid | " +
			"proxy_url>proxy,note>note,excluded_models>options,model_aliases>options | prefix,priority,weight",
		z + "codex-cx01.json":    "cpa openai update cx01 cx01 |  | proxy_url",
		z + "cx02.json":          "cpa openai add cx02-2 cx02-2 |  | ",
		z + "zz-dup.json":        "cpa openai skip   |  | ",
		z + "antigravity-g.json": "cpa google add antigravity-g antigravity-g |  | disabled",
		z + "gemini-x.json":      "cpa  fail   |  | ",
		z + "readme.txt":         "  skip   |  | ",
	}
	reasons := map[string]string{z + "zz-dup.json": "与 cx02-2 是同一账号", z + "gemini-x.json": "不支持 CPA 的 gemini 账号",
		z + "readme.txt": "不是 JSON 文件"}
	wantRows(t, rows, want, reasons)
	wantEq(t, "改名", rows[z+"claude-a@example.invalid.json"].Renamed, true)

	done := postImport(t, e, true, body)
	wantRows(t, done, want, reasons)
	as := accountsOf(t, e)
	wantEq(t, "导入后的号数", len(as), n+3)
	c := as["claude-a-example.invalid"]
	wantEq(t, "claude 的设置", []any{c.Platform, c.Proxy, c.Note, c.Options}, []any{"anthropic", "socks5://127.0.0.1:1080", "甲的号",
		`{"exclude_models":["claude-haiku-*"],"model_map":{"claude-opus-5-5":"claude-opus-5-5-high"}}`})
	cc := credOf(t, e, "claude-a-example.invalid")
	wantEq(t, "claude 的凭据", []any{cc.AccountID, cc.OrganizationUUID, cc.DeviceID == strings.Repeat("ab", 32), cc.AccessToken == "test-access-c"},
		[]any{"acct-1", "org-1", true, true})
	wantEq(t, "cx01 换了令牌、没改设置", []any{credOf(t, e, "cx01").AccessToken == "test-access-x", as["cx01"].Proxy}, []any{true, ""})
	wantEq(t, "antigravity 的项目编号", credOf(t, e, "antigravity-g").ProjectID, "proj-1")

	// 同一个 zip 再导入一次：登录号都认出是已有的号，不新建。
	for k, r := range postImport(t, e, false, body) {
		if r.Action == "add" {
			t.Errorf("再导入又新建了：%s", k)
		}
	}
}

// sub2apiExport 是 sub2api 的账号导出（合成，字段照 handler/admin/account_data.go 的 DataPayload）。
func sub2apiExport() map[string]any {
	return map[string]any{
		"type": "sub2api-data", "version": 1, "exported_at": "2026-11-26T10:00:00+08:00",
		"proxies": []map[string]any{
			{"proxy_key": "socks5|10.0.0.1|1080|u|p", "name": "hk", "protocol": "socks5", "host": "10.0.0.1", "port": 1080, "username": "u", "password": "p", "status": "active"},
			{"proxy_key": "ftp|10.0.0.2|21||", "name": "bad", "protocol": "ftp", "host": "10.0.0.2", "port": 21, "status": "active"},
		},
		"accounts": []map[string]any{
			{"name": "Claude 主号", "notes": "张三的 Max", "platform": "anthropic", "type": "oauth", "priority": 2, "concurrency": 3,
				"rate_multiplier": 1.5, "proxy_key": "socks5|10.0.0.1|1080|u|p",
				"credentials": map[string]any{"access_token": "test-access-1", "refresh_token": "test-refresh-1", "expires_at": "1764200000",
					"model_mapping": map[string]any{"claude-opus-5-5": "claude-opus-5-5-high"}},
				"extra": map[string]any{"email_address": "z@example.invalid", "account_uuid": "acct-z", "org_uuid": "org-z", "openai_passthrough": true}},
			{"name": "oai-key", "platform": "openai", "type": "apikey", "priority": 0, "concurrency": 0, "rate_multiplier": 1,
				"credentials": map[string]any{"api_key": "test-key-o", "base_url": "https://api.openai.com"}},
			{"name": "ds", "platform": "deepseek", "type": "apikey", "proxy_key": "ftp|10.0.0.2|21||",
				"credentials": map[string]any{"api_key": "test-key-d", "base_url": "https://api.deepseek.com"}},
			{"name": "ant-key", "platform": "anthropic", "type": "apikey", "credentials": map[string]any{"api_key": "test-key-a"}},
			{"name": "st", "platform": "anthropic", "type": "setup-token", "credentials": map[string]any{"access_token": "test-access-s"}},
			{"name": "gm", "platform": "gemini", "type": "oauth", "credentials": map[string]any{"access_token": "test-access-g", "refresh_token": "test-refresh-g"}},
		},
	}
}

// sub2api 的导出贴进来（导入接口的正文 {"data": …}）：按平台和类型认；代理按 proxies 找地址，写法不对的不带、号照样加；
// model_mapping、notes、concurrency 带过来；priority 忽略；没有的项列进“没带过来”；地址补 /v1；再贴一次：登录号更新、key 号跳过。
// openai 平台不收 key 号，不导入。
func TestImportSub2apiPaste(t *testing.T) {
	e, _ := newOAuthEnv(t)
	body := map[string]any{"sources": []source{{Name: "粘贴", Data: jsonOf(map[string]any{"data": sub2apiExport()})}}}
	rows := postImport(t, e, true, body)
	wantRows(t, rows, map[string]string{
		// “Claude 主号”里不许的字换成 -，末尾的 - 去掉
		"粘贴#1": "sub2api anthropic add Claude Claude | notes>note,concurrency>max_concurrency,proxy_key>proxy," +
			"credentials.model_mapping>options | priority,rate_multiplier,extra.openai_passthrough",
		"粘贴#2": "sub2api openai fail   |  | ",
		"粘贴#3": "sub2api deepseek add ds ds |  | proxy_key",
		"粘贴#4": "sub2api anthropic add ant-key ant-key |  | ",
		"粘贴#5": "sub2api  fail   |  | ",
		"粘贴#6": "sub2api  fail   |  | ",
	}, map[string]string{"粘贴#2": "平台 OpenAI 不支持 apikey 账号", "粘贴#5": "setup-token", "粘贴#6": "gemini"})
	wantEq(t, "代理写法不对的原因", strings.Contains(fmt.Sprint(rows["粘贴#3"].Dropped), "代理"), true)
	wantEq(t, "邮箱", rows["粘贴#1"].Email, "z@example.invalid")
	as := accountsOf(t, e)
	c := as["Claude"]
	wantEq(t, "Claude 的设置", []any{c.Note, c.MaxConcurrency, c.Proxy, c.Options},
		[]any{"张三的 Max", 3, "socks5://u:p@10.0.0.1:1080", `{"model_map":{"claude-opus-5-5":"claude-opus-5-5-high"}}`})
	cc := credOf(t, e, "Claude")
	wantEq(t, "Claude 的凭据", []any{cc.AccountID, cc.OrganizationUUID, cc.ExpiresAt.Unix()}, []any{"acct-z", "org-z", 1764200000})
	wantEq(t, "deepseek key", []any{as["ds"].Format, as["ds"].BaseURL, as["ds"].Proxy}, []any{"chat", "https://api.deepseek.com/v1", ""})
	wantEq(t, "anthropic key", []any{as["ant-key"].Auth, as["ant-key"].BaseURL}, []any{"apikey", ""})

	again := postImport(t, e, false, body)
	wantEq(t, "再导入登录号", again["粘贴#1"].Action+" "+again["粘贴#1"].Account, "update Claude")
	wantEq(t, "再导入 key 号", again["粘贴#3"].Action+" "+again["粘贴#3"].Reason, "skip 已有相同 API Key 的账号 ds")
}

// rosetta 自己的凭据：平台用对话框选的；预览表里改名、去掉不要的；改的名字重名或不合规矩时失败；认不出、不是 JSON 报原因。
func TestImportRosettaRename(t *testing.T) {
	e, _ := newOAuthEnv(t)
	cred := func(email string) []byte {
		return jsonOf(map[string]string{"access_token": "test-access-" + email, "refresh_token": "test-refresh-r", "email": email})
	}
	body := map[string]any{"platform": "openai", "sources": []source{
		{Name: "r1.json", Data: cred("r1@example.invalid")},
		{Name: "r2.json", Data: cred("r2@example.invalid")},
		{Name: "r3.json", Data: cred("r3@example.invalid")},
		{Name: "r4.json", Data: cred("r4@example.invalid")},
		{Name: "odd.json", Data: []byte(`{"foo": 1}`)},
		{Name: "bad.json", Data: []byte("{\n\"a\": 1,\n}")},
		{Name: "nokey.json", Data: []byte(`{"access_token": "test-access-q"}`)},
	}, "names": map[string]string{"r1.json": "mine01", "r2.json": "cx01", "r3.json": "坏名字"}, "skip": []string{"r4.json"}}
	rows := postImport(t, e, true, body)
	wantRows(t, rows, map[string]string{
		"r1.json":    "rosetta openai add mine01 mine01 |  | ",
		"r2.json":    "rosetta openai fail cx01  |  | ",
		"r3.json":    "rosetta openai fail 坏名字  |  | ",
		"r4.json":    "rosetta openai skip   |  | ",
		"odd.json":   "  fail   |  | ",
		"bad.json":   "  fail   |  | ",
		"nokey.json": "rosetta  fail   |  | ",
	}, map[string]string{"r2.json": "已存在", "r3.json": "字母", "r4.json": "未选择", "odd.json": "无法识别的格式", "bad.json": "第 3 行",
		"nokey.json": "refresh_token"})
	as := accountsOf(t, e)
	wantEq(t, "号", []any{len(as), as["mine01"].Platform}, []any{3, "openai"})

	// 没选平台时 rosetta 凭据报原因。
	rows = postImport(t, e, false, map[string]any{"sources": []source{{Name: "r5.json", Data: cred("r5@example.invalid")}}})
	wantRows(t, rows, map[string]string{"r5.json": "rosetta  fail   |  | "}, map[string]string{"r5.json": "请先选择平台"})
	code, _ := e.do(http.MethodPost, "/api/accounts/import/preview", e.admin, `{"platform":"openai","sources":[]}`)
	wantEq(t, "没有内容", code, http.StatusBadRequest)
}

// 导入 sub2api 的 ChatGPT 登录号：凭据里的 subscription_expires_at（sub2api openai_oauth_service.go 第 423 到 425 行写的）
// 带过来，账号接口的 subscription_until 写它；再导入一次（更新）也留着。
func TestImportSub2apiSubscription(t *testing.T) {
	e, _ := newOAuthEnv(t)
	export := map[string]any{"type": "sub2api-data", "version": 1, "accounts": []map[string]any{
		{"name": "gpt", "platform": "openai", "type": "oauth", "credentials": map[string]any{"access_token": "test-access-c",
			"refresh_token": "test-refresh-c", "chatgpt_account_id": "acct-c", "email": "c@example.invalid", "subscription_expires_at": "2026-07-20T19:22:48+00:00"}},
	}}
	body := map[string]any{"sources": []source{{Name: "粘贴", Data: jsonOf(map[string]any{"data": export})}}}
	rows := postImport(t, e, true, body)
	wantEq(t, "导入", rows["粘贴#1"].Action, "add")
	want := time.Date(2026, 7, 20, 19, 22, 48, 0, time.UTC)
	wantEq(t, "存下的订阅到期", credOf(t, e, "gpt").SubscriptionUntil.Equal(want), true)
	code, raw := e.do(http.MethodGet, "/api/accounts", e.admin, "")
	if code != http.StatusOK {
		t.Fatalf("账号接口：%d %s", code, raw)
	}
	var got struct {
		Accounts []struct {
			ID                string  `json:"id"`
			SubscriptionUntil *string `json:"subscription_until"`
		} `json:"accounts"`
	}
	must(t, json.Unmarshal([]byte(raw), &got))
	found := false
	for _, a := range got.Accounts {
		if a.ID == "gpt" {
			found = true
			wantEq(t, "账号接口的 subscription_until", a.SubscriptionUntil != nil && *a.SubscriptionUntil == "2026-07-21T03:22:48+08:00", true)
		}
	}
	wantEq(t, "账号接口里有 gpt", found, true)
	again := postImport(t, e, true, body)
	wantEq(t, "再导入", again["粘贴#1"].Action, "update")
	wantEq(t, "更新后订阅到期还在", credOf(t, e, "gpt").SubscriptionUntil.Equal(want), true)
}
