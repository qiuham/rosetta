package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"rosetta/app"
	"rosetta/store"
)

// newConfDir 建一个配置目录：插件 openai 的插件设置写了模型白名单，数据库在 data/rosetta.db。
func newConfDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	conf := "listen: 127.0.0.1:0\ndatabase: data/rosetta.db\nplugin_settings:\n  openai: {models: [\"gpt-*\"]}\n"
	if err := os.WriteFile(filepath.Join(dir, "rosetta.yaml"), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// writeCredFile 写一个假凭据 JSON 文件（docs/host.md 第七节的格式），返回路径。
func writeCredFile(t *testing.T, dir, id string, fields map[string]any) string {
	t.Helper()
	c := map[string]any{"access_token": "test-access-" + id, "refresh_token": "test-refresh-" + id, "account_id": "acct-" + id,
		"expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}
	for k, v := range fields {
		c[k] = v
	}
	b, _ := json.Marshal(c)
	p := filepath.Join(dir, id+".json")
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// addKey 用 rosetta key add 加一个 key（用户 tester，没有就先用 rosetta user add 加），返回打印出来的 key。
func addKey(t *testing.T, dir, name string) string {
	t.Helper()
	if err := userCmd([]string{"add", dir, "tester"}); err != nil && !strings.Contains(err.Error(), "已存在") {
		t.Fatal(err)
	}
	out := capture(t, func() error { return keyCmd([]string{"add", dir, name, "--user", "tester"}) })
	lines := strings.Split(strings.TrimSpace(out), "\n")
	return lines[len(lines)-1]
}

// addAccount 用 rosetta account add 加一个号。
func addAccount(t *testing.T, dir, id string, extra ...string) {
	t.Helper()
	p := writeCredFile(t, t.TempDir(), id, nil)
	args := append([]string{"add", dir, id, "--plugin", "openai", "--credentials", p}, extra...)
	capture(t, func() error { return accountCmd(args) })
}

func openDB(t *testing.T, dir string) store.Store {
	t.Helper()
	_, st, err := openStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

// account add、list、del：凭据进数据库，list 打印状态、过期、冷却、用量，不打印令牌。
func TestAccountCommands(t *testing.T) {
	dir := newConfDir(t)
	addAccount(t, dir, "cx01", "--header", "X-Who=cx01", "--header=Version=")
	addAccount(t, dir, "cx02")
	st := openDB(t, dir)
	ctx := context.Background()
	as, err := st.Accounts(ctx)
	if err != nil || len(as) != 2 || as[0].Headers["X-Who"] != "cx01" || as[0].Headers["Version"] != "" || len(as[0].Headers) != 2 || !as[0].Enabled {
		t.Fatalf("数据库里的号：%+v %v", as, err)
	}
	if c, _ := st.Credential(ctx, "cx01"); c.RefreshToken != "test-refresh-cx01" || c.State != store.StateOK {
		t.Fatal("凭据没进数据库（令牌不打印）")
	}
	until := time.Now().Add(3 * time.Hour)
	if err := st.SaveCooldown(ctx, store.Cooldown{Account: "cx02", Until: until, Reason: "window_exhausted"}); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveUsage(ctx, []store.Usage{
		{Account: "cx01", UsageWindow: store.UsageWindow{Minutes: 300, UsedPercent: 12}, SeenAt: time.Now()},
		{Account: "cx01", UsageWindow: store.UsageWindow{Minutes: 10080, UsedPercent: 40.4, ResetAt: until}, SeenAt: time.Now()},
	}); err != nil {
		t.Fatal(err)
	}
	checkList(t, dir, until)
	capture(t, func() error { return accountCmd([]string{"del", dir, "cx02"}) })
	if as, _ := st.Accounts(ctx); len(as) != 1 {
		t.Fatalf("删号以后：%+v", as)
	}
	if err := accountCmd([]string{"del", dir, "cx02"}); err == nil || !strings.Contains(err.Error(), "不存在") {
		t.Fatalf("删没有的号应报错：%v", err)
	}
}

// checkList：account list 打印凭据状态、冷却、用量（北京时间），不打印令牌。
func checkList(t *testing.T, dir string, until time.Time) {
	t.Helper()
	out := capture(t, func() error { return accountList(os.Stdout, dir) })
	bj := until.In(beijing).Format("01-02 15:04")
	for _, want := range []string{"名字", "cx01  OpenAI  oauth  0    是", "12%", "40%（" + bj + " 重置）", bj + "（window_exhausted）", "北京时间"} {
		if !strings.Contains(out, want) {
			t.Errorf("缺 %q：\n%s", want, out)
		}
	}
	if strings.Contains(out, "test-") {
		t.Fatalf("输出里有令牌：\n%s", out)
	}
}

// account add 的错误：插件不对、认证方式不收、写了固定头、名字重复、凭据文件坏了或缺字段、号的设置写错。错误里不带令牌。
func TestAccountAddErrors(t *testing.T) {
	dir := newConfDir(t)
	addAccount(t, dir, "cx01")
	tmp := t.TempDir()
	good := writeCredFile(t, tmp, "cx09", nil)
	keyFile, optsFile := filepath.Join(tmp, "key.json"), filepath.Join(tmp, "opts.yaml")
	_ = os.WriteFile(keyFile, []byte(`{"api_key":"test-access-k"}`), 0o600)
	_ = os.WriteFile(optsFile, []byte("nope: 1\n"), 0o600)
	bad := filepath.Join(tmp, "bad.json")
	_ = os.WriteFile(bad, []byte("{\n  \"access_token\": \"test-access-leak\"\n  \"refresh_token\": \"x\"\n}"), 0o600)
	cases := map[string]struct {
		args []string
		want string
	}{
		"插件不对":   {[]string{"add", dir, "cx09", "--plugin", "nope", "--credentials", good}, "没有插件 nope（有 Anthropic（p_"},
		"平台不适用":  {[]string{"add", dir, "ds01", "--plugin", "deepseek", "--platform", "kimi", "--format", "claude", "--credentials", keyFile}, "不适用平台 \"kimi\""},
		"格式不对":   {[]string{"add", dir, "ds01", "--plugin", "deepseek", "--format", "gemini", "--credentials", keyFile}, "接口格式须为"},
		"优先级写错":  {[]string{"add", dir, "cx09", "--plugin", "openai", "--priority", "x", "--credentials", good}, "--priority 要写整数"},
		"号的设置写错": {[]string{"add", dir, "cx09", "--plugin", "openai", "--options", optsFile, "--credentials", good}, "nope"},
		"固定头":    {[]string{"add", dir, "cx09", "--plugin", "openai", "--credentials", good, "--header", "authorization=x"}, "请求头 authorization 由插件设置"},
		"编号重复":   {[]string{"add", dir, "cx01", "--plugin", "openai", "--credentials", good}, "已存在"},
		"坏 JSON": {[]string{"add", dir, "cx09", "--plugin", "openai", "--credentials", bad}, "第 3 行不是合法的 JSON"},
		"缺字段":    {[]string{"add", dir, "cx09", "--plugin", "openai", "--credentials", writeCredFile(t, tmp, "cx08", map[string]any{"refresh_token": ""})}, "缺 refresh_token"},
		"缺选项":    {[]string{"add", dir, "cx09", "--credentials", good}, "--plugin"},
		"编号写法":   {[]string{"add", dir, "cx 9", "--plugin", "openai", "--credentials", good}, "字母或数字开头"},
		"旧插件名":   {[]string{"add", dir, "cx09", "--plugin", "codex", "--credentials", good}, "插件 codex 改名叫 openai 了"},
	}
	for name, c := range cases {
		err := accountCmd(c.args)
		if err == nil || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), "test-access") {
			t.Errorf("%s：错误应含 %q：%v", name, c.want, err)
		}
	}
}

// key add 打印一次 key，数据库只存 sha256；list 只有名字和时刻；del 以后没了。
func TestKeyCommands(t *testing.T) {
	dir := newConfDir(t)
	key := addKey(t, dir, "laptop")
	if !strings.HasPrefix(key, "rk-") || len(key) < 40 {
		t.Fatalf("key 的样子：%q", key)
	}
	if err := keyCmd([]string{"add", dir, "laptop", "--user", "tester"}); err == nil || !strings.Contains(err.Error(), "已存在") {
		t.Fatalf("重名应报错：%v", err)
	}
	st := openDB(t, dir)
	rosters, err := store.NewRosterLoader(context.Background(), st, nil)
	if err != nil {
		t.Fatal(err)
	}
	if k, ok := rosters.Current(context.Background()).KeyBySHA256(sha256Of(key)); !ok || k.Name != "laptop" {
		t.Fatal("打印的 key 应能鉴权")
	}
	out := capture(t, func() error { return keyCmd([]string{"list", dir}) })
	if !strings.Contains(out, "laptop  tester") || strings.Contains(out, key) {
		t.Fatalf("list：\n%s", out)
	}
	capture(t, func() error { return keyCmd([]string{"del", dir, "laptop"}) })
	if ks, _ := st.Keys(context.Background()); len(ks) != 0 {
		t.Fatalf("删 key 以后：%+v", ks)
	}
}

// key add --key -：从标准输入（管道）读自己的 key，不打印原文；库里只有 sha256，能鉴权；
// --key 后面写 key 本身不行；太短、重复的 key 报错。
func TestKeyAddFromStdin(t *testing.T) {
	dir := newConfDir(t)
	addKey(t, dir, "first")
	const custom = "stdin-Key_0123456789"
	stdin := func(text string) {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		old := os.Stdin
		os.Stdin = r
		t.Cleanup(func() { os.Stdin = old; _ = r.Close() })
		_, _ = w.WriteString(text)
		_ = w.Close()
	}
	stdin(custom + "\n")
	out := capture(t, func() error { return keyCmd([]string{"add", dir, "own", "--user", "tester", "--key", "-"}) })
	if strings.Contains(out, custom) {
		t.Fatalf("不该打印自己输入的 key：\n%s", out)
	}
	st := openDB(t, dir)
	rosters, err := store.NewRosterLoader(context.Background(), st, nil)
	if err != nil {
		t.Fatal(err)
	}
	if k, ok := rosters.Current(context.Background()).KeyBySHA256(sha256Of(custom)); !ok || k.Name != "own" {
		t.Fatal("标准输入给的 key 应能鉴权")
	}
	if err := keyCmd([]string{"add", dir, "x", "--user", "tester", "--key", custom}); err == nil || !strings.Contains(err.Error(), "只能写 -") {
		t.Fatalf("--key 后面直接写 key 应报错：%v", err)
	}
	for in, want := range map[string]string{"short-key\n": "至少 16 个字符", custom + "\n": "API 密钥已存在", "\n": "没有 key"} {
		stdin(in)
		if err := keyCmd([]string{"add", dir, "y", "--user", "tester", "--key", "-"}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("标准输入 %q：%v，要“%s”", in, err, want)
		}
	}
}

// check 从数据库读凭据：state 不是 ok 的号查不过；没写 database 时不查。
func TestCheckCredentials(t *testing.T) {
	dir := newConfDir(t)
	p := writeCredFile(t, t.TempDir(), "cx01", map[string]any{"state": "relogin"})
	capture(t, func() error {
		return accountCmd([]string{"add", dir, "cx01", "--plugin", "openai", "--credentials", p})
	})
	addAccount(t, dir, "cx02")
	if err := check([]string{dir}); err == nil || !strings.Contains(err.Error(), "1 个账号的凭据不能用") {
		t.Fatalf("应查出 cx01：%v", err)
	}
	nodb := t.TempDir()
	conf := "plugin_settings:\n  openai: {models: [\"gpt-*\"]}\n"
	if err := os.WriteFile(filepath.Join(nodb, "rosetta.yaml"), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	out := capture(t, func() error { return check([]string{nodb}) })
	if !strings.Contains(out, "通过（写了插件设置的插件 1 个）") || !strings.Contains(out, "没写 database，不查凭据") {
		t.Fatalf("没写 database 时：\n%s", out)
	}
}

func sha256Of(s string) [32]byte { return sha256.Sum256([]byte(s)) }

// --credentials - 从标准输入读凭据 JSON；api key 号写 {"api_key": …}。错误文字不带 key。
func TestReadCredentialStdin(t *testing.T) {
	c, auth, err := readCredential("-", strings.NewReader(`{"api_key":"test-key-stdin"}`))
	if err != nil || auth != "apikey" || c.AccessToken != "test-key-stdin" {
		t.Fatalf("%v %v", auth, err)
	}
	_, _, err = readCredential("-", strings.NewReader(`{"api_key":"test-secret","access_token":"x"}`))
	if err == nil || !strings.Contains(err.Error(), "凭据文件 标准输入：") || strings.Contains(err.Error(), "test-secret") {
		t.Fatalf("%v", err)
	}
}

// account set --max-concurrency：写进数据库，account list 的“并发上限”列显示；0 显示“默认”；负数、不是数、没有的号报错。
func TestAccountSetMaxConcurrency(t *testing.T) {
	dir := newConfDir(t)
	addAccount(t, dir, "cx01")
	if out := capture(t, func() error { return accountCmd([]string{"set", dir, "cx01", "--max-concurrency", "3"}) }); !strings.Contains(out, "并发上限：3") {
		t.Fatalf("输出：%s", out)
	}
	if as, _ := openDB(t, dir).Accounts(context.Background()); len(as) != 1 || as[0].MaxConcurrency != 3 {
		t.Fatalf("数据库里：%+v", as)
	}
	if out := capture(t, func() error { return accountList(os.Stdout, dir) }); !strings.Contains(out, "并发上限") || !strings.Contains(out, "  3  ") {
		t.Fatalf("list 要显示 3：\n%s", out)
	}
	capture(t, func() error { return accountCmd([]string{"set", dir, "cx01", "--max-concurrency", "0"}) })
	if out := capture(t, func() error { return accountList(os.Stdout, dir) }); !strings.Contains(out, "默认") {
		t.Fatalf("0 显示“默认”：\n%s", out)
	}
	for _, v := range []string{"-1", "x"} {
		if err := accountCmd([]string{"set", dir, "cx01", "--max-concurrency", v}); err == nil || !strings.Contains(err.Error(), "不小于 0") {
			t.Errorf("%s：%v", v, err)
		}
	}
	if err := accountCmd([]string{"set", dir, "cx09", "--max-concurrency", "1"}); err == nil || !strings.Contains(err.Error(), "不存在") {
		t.Fatalf("没有的号：%v", err)
	}
}

// account set --enabled：停用写“人工停用”，list 显示原因；启用清掉原因、撤掉冷却（被上游停用的号人工确认后用）。
func TestAccountSetEnabled(t *testing.T) {
	dir := newConfDir(t)
	addAccount(t, dir, "cx01")
	st := openDB(t, dir)
	ctx := context.Background()
	capture(t, func() error { return accountCmd([]string{"set", dir, "cx01", "--enabled", "false"}) })
	if as, _ := st.Accounts(ctx); as[0].Enabled || as[0].DisabledReason != store.ReasonManualDisable {
		t.Fatalf("停用以后：%+v", as[0])
	}
	if err := st.SetAccountEnabled(ctx, "cx01", false, "disable: TOS_VIOLATION"); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveCooldown(ctx, store.Cooldown{Account: "cx01", Until: time.Now().Add(8 * 24 * time.Hour), Reason: "disabled"}); err != nil {
		t.Fatal(err)
	}
	if out := capture(t, func() error { return accountList(os.Stdout, dir) }); !strings.Contains(out, "disable: TOS_VIOLATION") {
		t.Fatalf("list 要显示停用原因：\n%s", out)
	}
	capture(t, func() error { return accountCmd([]string{"set", dir, "cx01", "--enabled", "true"}) })
	if as, _ := st.Accounts(ctx); !as[0].Enabled || as[0].DisabledReason != "" {
		t.Fatalf("启用以后：%+v", as[0])
	}
	if cds, _ := st.Cooldowns(ctx, time.Now().Add(time.Second)); len(cds) != 0 {
		t.Fatalf("启用以后冷却要撤掉：%+v", cds)
	}
	if err := accountCmd([]string{"set", dir, "cx01", "--enabled", "yes"}); err == nil {
		t.Fatal("--enabled 只认 true、false")
	}
}

// --plugin 认插件编号、名称（不分大小写）、插件类型；名称和别的插件的类型撞了算歧义，报错要写编号。
func TestAccountAddPluginNames(t *testing.T) {
	dir := newConfDir(t)
	cfg, err := app.LoadConfig(dir) // 加载时给插件配编号
	if err != nil {
		t.Fatal(err)
	}
	id := cfg.IDOfType("openai")
	if !regexp.MustCompile(`^p_[0-9a-f]{6}$`).MatchString(id) {
		t.Fatalf("openai 的编号：%q", id)
	}
	for i, p := range []string{id, "OpenAI", "openai", "  openai "} {
		acct := fmt.Sprint("cx1", i)
		cred := writeCredFile(t, t.TempDir(), acct, nil)
		capture(t, func() error { return accountCmd([]string{"add", dir, acct, "--plugin", p, "--credentials", cred}) })
	}
	st := openDB(t, dir)
	accts, err := st.Accounts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range accts {
		if a.Plugin != id || a.Platform != "openai" {
			t.Errorf("号 %s：插件 %q、平台 %q，要 %q、openai", a.ID, a.Plugin, a.Platform, id)
		}
	}
	if len(accts) != 4 {
		t.Fatalf("要 4 个号：%d", len(accts))
	}
	// DeepSeek 改名叫 openai：--plugin openai 对上两个插件（OpenAI 的类型、DeepSeek 的名称），要报歧义。
	b, err := os.ReadFile(filepath.Join(dir, "plugins", "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	b = []byte(strings.Replace(string(b), `"name": "DeepSeek"`, `"name": "openai"`, 1))
	if err := os.WriteFile(filepath.Join(dir, "plugins", "state.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	cred := writeCredFile(t, t.TempDir(), "cx19", nil)
	if err := accountCmd([]string{"add", dir, "cx19", "--plugin", "openai", "--credentials", cred}); err == nil || !strings.Contains(err.Error(), "对上几个插件") {
		t.Fatalf("有歧义要报错：%v", err)
	}
	if err := accountCmd([]string{"add", dir, "cx19", "--plugin", id, "--credentials", cred}); err != nil {
		t.Fatalf("写编号就没有歧义：%v", err)
	}
}
