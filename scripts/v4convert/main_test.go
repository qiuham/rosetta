package main

import (
	"bytes"
	"context"
	"database/sql"
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"rosetta/app"
	_ "rosetta/sdk/netguard"
	"rosetta/store"
	"rosetta/store/sqlite"
	"rosetta/testsupport/fakeag"
)

//go:embed testdata/v31.sql
var oldSchema string

const oldState = `{"plugins": {
	"p_aa0001": {"type": "anthropic", "name": "Anthropic", "version": "preset"},
	"p_ed7a66": {"type": "google", "name": "Google", "version": "preset"},
	"p_dd0001": {"type": "deepseek", "name": "DeepSeek", "version": "preset"},
	"p_cc0001": {"type": "openai_compatible", "name": "OpenAI 兼容", "version": "preset"},
	"p_cc0002": {"type": "codex_cli", "name": "Codex", "version": "preset"},
	"p_ff0001": {"type": "kimi", "name": "Kimi", "version": "1a2b"}
}}`

const oldYAML = `# 我的配置
listen: 127.0.0.1:3000
database: data/rosetta.db
compile:
  enabled: true
  drain: 7s
# 插件设置
plugin_settings:
  p_ed7a66: # 谷歌
    base_url: https://example.test
    agy:
      json_style: spaced
      headers: [{name: Host}, {name: User-Agent, value: mine}, {name: Content-Length}, {name: Authorization}, {name: Content-Type, value: application/json}, {name: X-New, value: "1"}]
    model_map: {"claude-*": gemini-x} # 映射
  openai:
    models: ["gpt-*"]
  p_cc0001:
    count_tokens: local
    paths: [POST /v1/chat/completions]
client_updates: []
limits:
  max_attempts: 4
`

const newYAML = `# 我的配置
listen: 127.0.0.1:3000
database: data/rosetta.db
drain: 7s
# 插件设置
platforms:
  google: # 谷歌
    base_url: https://example.test
    agy:
      json_style: spaced
    model_map: {"claude-*": gemini-x} # 映射
    headers:
      - name: User-Agent
        value: mine
      - name: Accept-Encoding
        delete: true
      - name: X-New
        value: "1"
  openai:
    models: ["gpt-*"]
clients:
  antigravity_cli:
    paths: [POST /v1/chat/completions]
limits:
  max_attempts: 4
`

func acct(id, plugin, platform string, created int) string {
	auth, format := "oauth", ""
	if plugin == "p_dd0001" || plugin == "compatible" {
		auth, format = "apikey", "chat"
	}
	return fmt.Sprintf(`INSERT INTO accounts (id, legacy_upstream, plugin, platform, headers, enabled, created_at, options, max_concurrency, auth, format)
		VALUES ('%s', '', '%s', '%s', '{"X-A":"1"}', 1, %d, 'models: [m1]', 3, '%s', '%s');
		INSERT INTO credentials (account, access_token, refresh_token, id_token, account_id, expires_at, state, updated_at, version)
		VALUES ('%s', 'test-access-%s', 'test-refresh', '', '', 9, 'ok', 1, 5);`, id, plugin, platform, created, auth, format, id, id)
}

func req(row int, plugin, platform, harness string) string {
	return fmt.Sprintf(`INSERT INTO requests (rowid, at, request_id, key_name, model, account, attempts, status, duration_ms, plugin, platform, harness)
		VALUES (%d, %d, 'r%d', 'k', 'm', 'x', 1, 200, 5, '%s', '%s', '%s');`, row, row, row, plugin, platform, harness)
}

// seed 建一个旧的配置目录。
func seed(t *testing.T, inserts ...string) string {
	t.Helper()
	dir := t.TempDir()
	for _, d := range []string{"data", "plugins"} {
		if err := os.Mkdir(filepath.Join(dir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for name, s := range map[string]string{configFile: oldYAML, "plugins/state.json": oldState} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	for name, text := range map[string]string{"agy/1.5.18/prompt.json": fakeag.Prompt,
		"claude-code/2.1.358/subscriber-extras.json": `{"user_email": "email {email}"}`} {
		p := filepath.Join(dir, "resources", name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	db := openRaw(t, dir)
	for _, q := range append([]string{`PRAGMA journal_mode = WAL`, oldSchema}, inserts...) {
		if _, err := db.ExecContext(context.Background(), q); err != nil {
			t.Fatalf("%s：%v", q, err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	return dir
}

func openRaw(t *testing.T, dir string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(dir, "data/rosetta.db"))
	if err != nil {
		t.Fatal(err)
	}
	return db
}

var stamp = time.Date(2026, 12, 28, 1, 2, 3, 0, time.UTC)

func convert(dir string, edit func(*options)) (string, error) {
	var out bytes.Buffer
	o := options{dir: dir, platforms: map[string]string{}, now: stamp, out: &out}
	if edit != nil {
		edit(&o)
	}
	err := run(context.Background(), o)
	return out.String(), err
}

// files 是目录里全部文件的内容。
func files(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		out[strings.TrimPrefix(p, dir)] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func same(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}

// 整个转换：试跑不改东西；真跑换上新库和新配置，备份是原来的，号、凭据、请求记录、用户、key 都在。
func TestConvert(t *testing.T) {
	ctx := context.Background()
	dir := seed(t, acct("ag01", "p_ed7a66", "antigravity", 1), acct("cc01", "p_aa0001", "", 2), acct("ds01", "p_dd0001", "deepseek", 3),
		acct("cx01", "openai", "openai", 4),
		`INSERT INTO users VALUES ('bob', 0, 1, '', '', 0, 0, 0, 1)`, `INSERT INTO keys VALUES ('laptop', '`+strings.Repeat("ab", 32)+`', 'bob', 1)`,
		`INSERT INTO cooldowns VALUES ('ag01', 'm1', 99, 'capacity', 'r', 2)`,
		`INSERT INTO credits (account, cards, cards_at, balance, balance_at, currency) VALUES ('ds01', '[]', 0, 23.5, 7, 'CNY')`,
		`INSERT INTO "usage" VALUES ('ag01', '', 300, 10, 0, 1), ('ds01', '', 300, 20, 0, 2)`,
		`INSERT INTO refresh_leases VALUES ('ag01', 'dead', 99)`,
		req(3, "p_ed7a66", "antigravity", "agy"), req(5, "openai", "", "codex"), req(9, "p_dd0001", "kimi", "claude_code"),
		req(11, "p_gone", "", "pi"), req(12, "", "", ""))

	before := files(t, dir)
	report, err := convert(dir, func(o *options) { o.dryRun = true })
	if err != nil {
		t.Fatalf("试跑：%v\n%s", err, report)
	}
	if !same(before, files(t, dir)) {
		t.Fatal("试跑改了配置目录")
	}
	if strings.Contains(report, "test-access") {
		t.Fatal("报告里不能有令牌")
	}
	if report, err = convert(dir, nil); err != nil {
		t.Fatalf("%v\n%s", err, report)
	}
	after := files(t, dir)
	if got := after["/"+configFile]; got != newYAML {
		t.Errorf("rosetta.yaml：\n得\n%s\n要\n%s", got, newYAML)
	}
	backup := "/backup-v4-20261228T010203Z/"
	if after[backup+configFile] != oldYAML || after[backup+"state.json"] != oldState || after[backup+"rosetta.db"] == "" {
		t.Error("备份不全")
	}
	for p := range after {
		if strings.Contains(p, "v4convert") {
			t.Errorf("留下了临时文件 %s", p)
		}
	}
	if st, err := os.Stat(filepath.Join(dir, configFile)); err != nil || st.Mode().Perm() != 0o640 {
		t.Errorf("rosetta.yaml 的权限要照旧：%v %v", st.Mode(), err)
	}
	checkStore(ctx, t, filepath.Join(dir, "data/rosetta.db"))
	if _, err := convert(dir, nil); err == nil || !strings.Contains(err.Error(), "转换过了") {
		t.Errorf("再跑一次：%v", err)
	}
}

func checkStore(ctx context.Context, t *testing.T, path string) {
	t.Helper()
	st, err := sqlite.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	var got []string
	as, err := st.Accounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range as {
		got = append(got, a.ID+"="+a.Platform)
		if c, err := st.Credential(ctx, a.ID, a.InferenceSlot); err != nil || c.AccessToken != "test-access-"+a.ID || c.Version != 5 {
			t.Errorf("账号 %s 的凭据：%v", a.ID, err)
		}
		if a.Options != "models: [m1]" || a.MaxConcurrency != 3 || a.Headers["X-A"] != "1" || !a.Enabled {
			t.Errorf("账号的设置要照搬：%+v", a)
		}
	}
	if want := []string{"ag01=google", "cc01=anthropic", "ds01=deepseek", "cx01=openai"}; !slices.Equal(got, want) {
		t.Errorf("账号：得 %v，要 %v", got, want)
	}
	rs, err := st.Requests(ctx, store.RequestQuery{})
	if err != nil {
		t.Fatal(err)
	}
	got = nil
	for _, r := range rs {
		got = append(got, fmt.Sprintf("%d=%s/%s", r.Seq, r.Platform, r.Harness))
	}
	if want := []string{"12=/", "11=/pi", "9=kimi/claude_code", "5=openai/codex_cli", "3=google/antigravity_cli"}; !slices.Equal(got, want) {
		t.Errorf("请求记录：得 %v，要 %v", got, want)
	}
	if ks, err := st.Keys(ctx); err != nil || len(ks) != 1 || ks[0].User != "bob" {
		t.Errorf("key：%+v %v", ks, err)
	}
	if cs, err := st.Cooldowns(ctx, time.UnixMilli(1)); err != nil || len(cs) != 1 || cs[0].Level != 2 {
		t.Errorf("冷却：%+v %v", cs, err)
	}
	if cs, err := st.Credits(ctx); err != nil || len(cs) != 1 || cs[0].Balance != 23.5 || cs[0].Currency != "CNY" || cs[0].SourceSlot != "api_key" {
		t.Errorf("余额：%+v %v", cs, err)
	}
	us, err := st.Usage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	sources := map[string]string{}
	for _, u := range us {
		sources[u.Account] = u.SourceSlot
	}
	if len(us) != 2 || sources["ag01"] != "oauth" || sources["ds01"] != "api_key" {
		t.Errorf("用量来源槽位：%+v %v", us, err)
	}
	if n, err := st.Revision(ctx); err != nil || n != 42 {
		t.Errorf("修订号：%d %v", n, err)
	}
	if ok, err := st.AcquireRefreshLease(ctx, "ag01", "oauth", "new", time.UnixMilli(1), time.UnixMilli(2)); err != nil || !ok {
		t.Errorf("旧租约不能留下：%v %v", ok, err)
	}
}

// 拿不准的都报错，配置目录一个字节都不变。
func TestConvertRefuses(t *testing.T) {
	rule := `INSERT INTO routing_rules (pattern) VALUES ('gpt-*'); INSERT INTO routing_targets VALUES (1, 0, 0, 'account', 'cx01', 1)`
	for name, c := range map[string]struct {
		insert, yaml, want string
	}{
		"不认识的插件":              {insert: acct("k1", "p_ff0001", "kimi", 1), want: "--account-platform k1="},
		"平台不是插件自己的":           {insert: acct("mm01", "p_dd0001", "minimax", 1), want: "mm01"},
		"退役插件没写平台":            {insert: acct("x1", "compatible", "", 1), want: "x1"},
		"有旧路由规则":              {insert: rule, want: "--discard-routing-rules"},
		"版本不对":                {insert: `INSERT INTO schema_migrations VALUES (30, 1); DELETE FROM schema_migrations WHERE version = 31`, want: "第 30 版"},
		"设置里不认识的插件":           {yaml: "database: data/rosetta.db\nplugin_settings: {p_ff0001: {a: 1}}\n", want: "p_ff0001"},
		"两段对应一个平台":            {yaml: "database: data/rosetta.db\nplugin_settings: {p_dd0001: {a: 1}, compatible: {a: 2}}\n", want: "platforms.deepseek"},
		"plugin_settings 用锚点": {yaml: "database: data/rosetta.db\nlimits: &x {max_attempts: 4}\nplugin_settings: {openai: *x}\n", want: "锚点"},
		"平台和号都写了请求头":          {insert: strings.ReplaceAll(acct("ag01", "p_ed7a66", "antigravity", 1), "models: [m1]", `{"headers": [{"name": "X-Mine", "value": "1"}]}`), want: "账号 ag01"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := seed(t, c.insert)
			if c.yaml != "" {
				if err := os.WriteFile(filepath.Join(dir, configFile), []byte(c.yaml), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			// 真跑会先把 WAL 并回去，先并好再比。
			if err := settle(context.Background(), filepath.Join(dir, "data/rosetta.db")); err != nil {
				t.Fatal(err)
			}
			before := files(t, dir)
			if _, err := convert(dir, nil); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("得 %v，要“%s”", err, c.want)
			}
			if !same(before, files(t, dir)) {
				t.Fatal("没转换成却改了配置目录")
			}
		})
	}
}

// 人指定了平台、确认丢掉路由规则，就能转换。
func TestConvertWithDecisions(t *testing.T) {
	dir := seed(t, acct("mm01", "p_dd0001", "minimax", 1), `INSERT INTO routing_rules (pattern) VALUES ('gpt-*')`)
	report, err := convert(dir, func(o *options) { o.platforms["mm01"], o.discardRules = "deepseek", true })
	if err != nil || !strings.Contains(report, "gpt-*") {
		t.Fatalf("%v\n%s", err, report)
	}
}

// 旧程序还开着数据库时真跑报错；试跑可以。
func TestConvertWhileRunning(t *testing.T) {
	dir := seed(t, acct("cx01", "openai", "openai", 1))
	db := openRaw(t, dir)
	defer func() { _ = db.Close() }()
	var n int
	if err := db.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM accounts`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if _, err := convert(dir, nil); err == nil || !strings.Contains(err.Error(), "先停掉") {
		t.Fatalf("还开着：%v", err)
	}
	if _, err := convert(dir, func(o *options) { o.dryRun = true }); err != nil {
		t.Fatalf("试跑：%v", err)
	}
}

// agy.headers 并进 headers：只搬和官方不同的；headers 表达不了的、和别的请求头设置冲突的报错。
func TestMoveAgyHeaders(t *testing.T) {
	const (
		ua    = `{name: User-Agent, value: "antigravity/cli/{version} (aidev_client; os_type=linux; arch=amd64; cl=1030252320; auth_method=consumer)"}`
		slots = `{name: Content-Length}, {name: Authorization}`
		ct    = `{name: Content-Type, value: application/json}`
		ae    = `{name: Accept-Encoding, value: gzip}`
		mine  = `{agy: {headers: [{name: Host}, {name: User-Agent, value: mine}, ` + slots + `, ` + ct + `, ` + ae + `]}`
	)
	for name, c := range map[string]struct {
		in, want, err string
		platform      headerUse
	}{
		"没写 agy.headers 原样": {in: `{"agy": {"json_style": "spaced"},   "headers": []}`, want: `{"agy": {"json_style": "spaced"},   "headers": []}`},
		"空的设置":              {},
		"和官方一样":             {in: `{agy: {headers: [{name: Host}, ` + ua + `, ` + slots + `, ` + ct + `, ` + ae + `]}, a: 1}`, want: "{a: 1}\n"},
		"加在已有 headers 前面":   {in: mine + `, headers: [{name: X-B, delete: true}]}`, want: "{headers: [{name: User-Agent, value: mine}, {name: X-B, delete: true}]}\n"},
		"平台只写了别的":           {in: mine + `}`, platform: headerUse{}, want: "{headers: [{name: User-Agent, value: mine}]}\n"},
		"同名":                {in: mine + `, headers: [{name: user-agent, value: other}]}`, err: "都写了 User-Agent"},
		"和 replace_headers": {in: mine + `, replace_headers: true}`, err: "replace_headers"},
		"和 pass_headers":    {in: mine + `, pass_headers: ["x-*"]}`, err: "pass_headers"},
		"改了先后":              {in: `{agy: {headers: [` + ua + `, {name: Host}, ` + slots + `, ` + ct + `, ` + ae + `]}}`, err: "先后"},
		"新头插在中间":            {in: `{agy: {headers: [{name: Host}, {name: X-A, value: "1"}, ` + ua + `, ` + slots + `, ` + ct + `, ` + ae + `]}}`, err: "先后"},
		"少了凭据的位置":           {in: `{agy: {headers: [{name: Host}, ` + ua + `, {name: Content-Length}, ` + ct + `, ` + ae + `]}}`, err: "Authorization"},
		"改了 Content-Type":   {in: `{agy: {headers: [{name: Host}, ` + ua + `, ` + slots + `, {name: Content-Type, value: x}, ` + ae + `]}}`, err: "Content-Type"},
		"User-Agent 带版本模板":  {in: `{agy: {headers: [{name: Host}, {name: User-Agent, value: "x/{version}"}, ` + slots + `, ` + ct + `, ` + ae + `]}}`, want: "{agy: {user_agent: 'x/{version}'}}\n"},
		"写了两次":              {in: `{agy: {headers: [{name: Host}, {name: host}]}}`, err: "两次"},
		"平台也写了":             {in: mine + `}`, platform: headerUse{own: true}, err: "先手动合成一处"},
		"锚点":                {in: `{x: &h [], agy: {headers: *h}}`, err: "锚点"},
	} {
		got, err := moveOptions(c.in, c.platform)
		if (c.err == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), c.err)) || got != c.want {
			t.Errorf("%s：得 %q %v，要 %q “%s”", name, got, err, c.want, c.err)
		}
	}
}

// 试跑和实际切换都使用本地合成数据。切换后用新程序加载平台、客户端设置和账号。
func TestConvertedGateway(t *testing.T) {
	dir := seed(t, strings.ReplaceAll(acct("ag01", "p_ed7a66", "antigravity", 1), "models: [m1]", "models: [gemini-x]"))
	if _, err := convert(dir, nil); err != nil {
		t.Fatal(err)
	}
	g, err := app.New(dir, app.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	if len(g.ClientPaths()["antigravity_cli"]) != 1 || len(g.Rosters.Current(context.Background()).Accounts()) != 1 {
		t.Fatal("配置或账号缺失")
	}
}

// 能转换、但新程序加载不了的配置和用不了的号：试跑、真跑都报错并列全，配置目录一个字节都不变。
func TestConvertChecksWithNewProgram(t *testing.T) {
	const db = "database: data/rosetta.db\n"
	edit := func(sql, from, to string) string {
		if !strings.Contains(sql, from) {
			t.Fatalf("%q 里没有 %q", sql, from)
		}
		return strings.Replace(sql, from, to, 1)
	}
	cx, ds := acct("cx01", "openai", "openai", 1), acct("ds01", "p_dd0001", "deepseek", 2)
	for name, c := range map[string]struct {
		insert, yaml string
		platforms    map[string]string
		noResource   bool
		want, not    []string
	}{
		"指定的平台不收这种认证": {insert: acct("mm01", "p_dd0001", "minimax", 1), platforms: map[string]string{"mm01": "google"}, want: []string{"账号 mm01（平台 google）", "不支持 apikey"}},
		"指定的平台没有这种格式": {insert: edit(acct("mm01", "p_dd0001", "minimax", 1), "'chat'", "'gemini'"), platforms: map[string]string{"mm01": "deepseek"}, want: []string{"账号 mm01", `"gemini"`}},
		"几个号的设置不对，一次列全": {insert: edit(cx, "models: [m1]", "no_such_key: 1") + edit(ds, "'chat'", "''") + acct("ok01", "p_aa0001", "", 3),
			want: []string{"账号 cx01", "no_such_key", "账号 ds01"}, not: []string{"ok01"}},
		"停用的号也查":     {insert: edit(cx, `{"X-A":"1"}', 1,`, `{"X-A":"1"}', 0,`) + `; UPDATE accounts SET proxy = 'ftp://x'`, want: []string{"账号 cx01", "代理"}},
		"缺资源":        {insert: acct("ag01", "p_ed7a66", "antigravity", 1), yaml: db, noResource: true, want: []string{"账号 ag01", "缺资源"}},
		"平台设置的键不认识":  {yaml: db + "plugin_settings: {openai: {no_such_key: 1}}\n", want: []string{"配置加载不了", "no_such_key"}},
		"顶层键不认识":     {yaml: db + "no_such_top: 1\n", want: []string{"no_such_top"}},
		"两个客户端的入口冲突": {yaml: db + "plugin_settings: {p_cc0001: {paths: [POST /v1/same]}, p_cc0002: {paths: [POST /v1/same]}}\n", want: []string{"POST /v1/same", "写了两次"}},
		"入口占了管理接口":   {yaml: db + "plugin_settings: {p_cc0001: {paths: [POST /api/x]}}\n", want: []string{"/api/x", "管理接口"}},
	} {
		t.Run(name, func(t *testing.T) {
			dir := seed(t, c.insert)
			if c.yaml != "" {
				if err := os.WriteFile(filepath.Join(dir, configFile), []byte(c.yaml), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if c.noResource {
				if err := os.RemoveAll(filepath.Join(dir, "resources")); err != nil {
					t.Fatal(err)
				}
			}
			if err := settle(context.Background(), filepath.Join(dir, "data/rosetta.db")); err != nil {
				t.Fatal(err)
			}
			before := files(t, dir)
			for _, dry := range []bool{true, false} {
				report, err := convert(dir, func(o *options) {
					o.dryRun = dry
					if c.platforms != nil {
						o.platforms = c.platforms
					}
				})
				if err == nil {
					t.Fatalf("试跑 %v：要报错\n%s", dry, report)
				}
				for _, w := range c.want {
					if !strings.Contains(err.Error(), w) {
						t.Errorf("试跑 %v：错误里要有 %q：%v", dry, w, err)
					}
				}
				for _, w := range c.not {
					if strings.Contains(err.Error(), w) {
						t.Errorf("试跑 %v：错误里不该有 %q：%v", dry, w, err)
					}
				}
				if strings.Contains(err.Error()+report, "test-access") {
					t.Error("不能打出令牌")
				}
				if !same(before, files(t, dir)) {
					t.Fatalf("试跑 %v：没转换成却改了配置目录", dry)
				}
			}
		})
	}
}

// 旧库有订阅到期但 plans 里没有套餐行（例导入/刷新过 Codex 但没查过套餐名）：转换要给新库补一行订阅快照，行数校验不能因此失败。
func TestConvertSubscriptionUntilWithoutPlan(t *testing.T) {
	ctx := context.Background()
	dir := seed(t, acct("cx01", "openai", "openai", 1),
		`UPDATE credentials SET subscription_until = 1710000000000 WHERE account = 'cx01'`)
	if _, err := convert(dir, nil); err != nil {
		t.Fatalf("转换失败：%v", err)
	}
	st, err := sqlite.Open(ctx, filepath.Join(dir, "data", "rosetta.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	ps, err := st.Plans(ctx)
	if err != nil || len(ps) != 1 || ps[0].Account != "cx01" || ps[0].SourceSlot != "oauth" || ps[0].Name != "" ||
		ps[0].SubscriptionUntil.UnixMilli() != 1710000000000 {
		t.Fatalf("订阅快照：%+v %v", ps, err)
	}
	c, err := st.Credential(ctx, "cx01", "oauth")
	if err != nil || c.SubscriptionUntil.UnixMilli() != 1710000000000 {
		t.Fatalf("主凭据到期：%+v %v", c, err)
	}
}
