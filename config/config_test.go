package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"rosetta/executor"
	"rosetta/sdk/llm"
)

const good = `
listen: 127.0.0.1:3001
database: data/rosetta.db
plugin_settings:
  openai: {base_url: "http://x", models: ["gpt-5*"]}
limits: {max_attempts: 3}
`

// testWiring 是测试用的插件（照登记表）。
var testWiring = Wiring{Plugins: map[string][]llm.Format{"openai": {llm.FormatResponses},
	"compatible": {llm.FormatClaude, llm.FormatResponses}, "anthropic": {llm.FormatClaude}}}

// compile 把 conf 写进临时配置目录的 rosetta.yaml，加载一次。
func compile(t *testing.T, conf string) (*Config, error) {
	t.Helper()
	return loadWith(t, conf, testWiring)
}

func loadWith(t *testing.T, conf string, w Wiring) (*Config, error) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, File), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	return Load(dir, w)
}

func TestDefaultListen(t *testing.T) {
	c, err := compile(t, "plugin_settings: {}\n")
	if err != nil {
		t.Fatal(err)
	}
	if c.Listen != DefaultListen || DefaultListen != "127.0.0.1:8080" {
		t.Fatalf("没写 listen 应该用 %s：%q", DefaultListen, c.Listen)
	}
}

func TestParse(t *testing.T) {
	s, err := compile(t, good)
	if err != nil {
		t.Fatal(err)
	}
	c := s
	if c.Listen != "127.0.0.1:3001" || c.Limits.MaxAttempts != 3 || c.Limits.IdleTimeout != Defaults.IdleTimeout {
		t.Fatalf("解析不对：%+v", c)
	}
	if !filepath.IsAbs(c.Database) || !strings.HasSuffix(c.Database, "data/rosetta.db") {
		t.Fatalf("数据库路径应该相对配置目录：%s", c.Database)
	}
}

// TestMaxConcurrency：没写用默认值 20；写 0 是不限；写别的照写的。limits 里写了别的键也不影响。
func TestMaxConcurrency(t *testing.T) {
	base := strings.Replace(good, "limits: {max_attempts: 3}\n", "", 1)
	for conf, want := range map[string]int{
		base:                                    20,
		good:                                    20,
		base + "limits: {max_concurrency: 0}\n": 0,
		base + "limits: {max_concurrency: 3}\n": 3,
	} {
		s, err := compile(t, conf)
		if err != nil {
			t.Fatal(err)
		}
		if got := s.Limits.MaxConcurrency; got != want {
			t.Errorf("max_concurrency 得到 %d，要 %d（配置 %q）", got, want, conf)
		}
	}
}

// TestRetryLimits：重试总时长、重试预算、全冷却等待的默认值和显式值；0 对前两项表示不限，比例超范围或负数报错。
func TestRetryLimits(t *testing.T) {
	base := strings.Replace(good, "limits: {max_attempts: 3}\n", "", 1)
	s, err := compile(t, base)
	if err != nil {
		t.Fatal(err)
	}
	if s.Limits.MaxRetryTotal != 60*time.Second || s.Limits.RetryBudgetRatio != 0.2 || s.Limits.MaxWaitTotal != 20*time.Second {
		t.Fatalf("默认值不对：%+v", s.Limits)
	}
	s, err = compile(t, base+"limits: {max_retry_total: 0s, retry_budget_ratio: 0, max_wait_total: 5s}\n")
	if err != nil {
		t.Fatal(err)
	}
	if s.Limits.MaxRetryTotal != 0 || s.Limits.RetryBudgetRatio != 0 || s.Limits.MaxWaitTotal != 5*time.Second {
		t.Fatalf("显式值不对：%+v", s.Limits)
	}
	if _, err := compile(t, base+"limits: {retry_budget_ratio: 1.5}\n"); err == nil || !strings.Contains(err.Error(), "retry_budget_ratio 要在 0 到 1 之间") {
		t.Fatalf("比例超范围应报错：%v", err)
	}
	if _, err := compile(t, base+"limits: {max_retry_total: -1s}\n"); err == nil || !strings.Contains(err.Error(), "max_retry_total 不能是负数") {
		t.Fatalf("负总时长应报错：%v", err)
	}
}

// TestTransport：连接池写了的照写的，没写的用默认值；不写 transport 时全用默认值。
func TestTransport(t *testing.T) {
	for conf, want := range map[string]executor.Transport{
		good: executor.DefaultTransport,
		good + "transport: {max_idle_conns_per_host: 16, idle_conn_timeout: 30s}\n": {
			MaxIdleConns: 2560, MaxIdleConnsPerHost: 16, MaxConnsPerHost: 1024, IdleConnTimeout: 30 * time.Second},
	} {
		s, err := compile(t, conf)
		if err != nil {
			t.Fatal(err)
		}
		if got := s.Transport; got != want {
			t.Errorf("连接池得到 %+v，要 %+v", got, want)
		}
	}
}

func TestParseErrors(t *testing.T) {
	cases := map[string]string{
		"不认识的插件":  strings.Replace(good, "  openai:", "  openaix:", 1),
		"插件写了两次":  strings.Replace(good, "limits:", "  openai: {}\nlimits:", 1),
		"并发上限是负数": strings.Replace(good, "limits: {max_attempts: 3}", "limits: {max_attempts: 3, max_concurrency: -1}", 1),
	}
	for name, conf := range cases {
		if _, err := compile(t, conf); err == nil {
			t.Errorf("%s：应该报错", name)
		}
	}
}

// 报错用 rosetta.yaml 的真实行号，给拼写建议，不出现 Go 的类型名。
func TestParseErrorText(t *testing.T) {
	conf := strings.Replace(good, "max_attempts:", "max_atempts:", 1)
	_, err := compile(t, conf)
	if err == nil {
		t.Fatal("应该报错")
	}
	msg := err.Error()
	for _, want := range []string{"第 6 行：limits 里不认识的键 max_atempts（是不是 max_attempts？）"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("错误应含 %q：%s", want, msg)
		}
	}
	_, err = compile(t, strings.Replace(good, "max_attempts: 3", "max_attempts: three", 1))
	if err == nil || !strings.Contains(err.Error(), "第 6 行：limits 里的值 three 写法不对，要写整数") {
		t.Fatalf("类型错误的文字不对：%v", err)
	}
	for _, e := range []error{err} {
		if strings.Contains(e.Error(), "config.") || strings.Contains(e.Error(), "unmarshal") {
			t.Fatalf("错误里有 Go 的类型名：%v", e)
		}
	}
}

// 配置里再写 keys、accounts、upstreams 就加载失败，报错带行号，写清怎么改。
func TestMovedKeysRejected(t *testing.T) {
	conf := good + "keys:\n  - {name: dev, sha256: 2c26}\naccounts:\n  - {id: cx01, upstream: codex}\nupstreams:\n  - {name: codex, executor: openai}\n"
	_, err := compile(t, conf)
	if err == nil {
		t.Fatal("应该报错")
	}
	for _, want := range []string{
		"第 8 行：不再写 keys：客户端 key 存在数据库里，用 rosetta key add <配置目录> <名字> 加",
		"第 10 行：不再写 accounts：号存在数据库里，用 rosetta account add <配置目录> <名字> --plugin <插件>",
		"第 12 行：不再写 upstreams：上游去掉了（11-26），每个号记用哪个插件，一个号一份完整配置。改法：① 先跑 rosetta migrate <配置目录>",
		"② 把 upstreams 整段换成打出的 plugin_settings 段",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("错误应含 %q：%v", want, err)
		}
	}
}

// 插件设置：宿主的键（base_url、count_tokens）读出来，别的键（插件的选项）原样留着（由转换器查）；
// 没写的插件是零值；宿主的键写成别的类型报错带行号。
func TestPluginSettings(t *testing.T) {
	c, err := compile(t, good+"\n")
	if err != nil {
		t.Fatal(err)
	}
	p := c.SettingsOf("openai")
	if p.BaseURL != "http://x" || p.Options.Kind != yaml.MappingNode || len(p.Options.Content) != 2 || p.Options.Content[0].Value != "models" {
		t.Fatalf("解析不对：%+v", p)
	}
	if z := c.SettingsOf("anthropic"); z.BaseURL != "" || z.Options.Kind != 0 {
		t.Fatalf("没写的插件要是零值：%+v", z)
	}
	if c, err := compile(t, "plugin_settings:\n  openai: {count_tokens: local}\n"); err != nil || c.SettingsOf("openai").Options.Kind != 0 ||
		c.SettingsOf("openai").CountTokens != "local" {
		t.Fatalf("只写宿主的键时没有选项：%v", err)
	}
	// 令牌地址是插件的选项（11-27），不是宿主的键：原样留在选项里
	if c, err := compile(t, "plugin_settings:\n  openai: {token_url: \"http://t\"}\n"); err != nil || len(c.SettingsOf("openai").Options.Content) != 2 {
		t.Fatalf("token_url 应留在选项里：%v", err)
	}
	if _, err := compile(t, "plugin_settings:\n  openai:\n    base_url: [a]\n"); err == nil || !strings.Contains(err.Error(), "第 3 行：plugin_settings 里的 base_url 要写字符串") {
		t.Fatalf("宿主的键写错类型：%v", err)
	}
}

// TestDisableCooling：全局、插件层都能关冷却；插件的开关走宿主的键，不留在转换器选项里；写错类型报错带行号。
func TestDisableCooling(t *testing.T) {
	c, err := compile(t, "plugin_settings:\n  openai: {base_url: \"http://x\", models: [\"gpt-5*\"]}\n  anthropic: {disable_cooling: true}\nlimits: {max_attempts: 3, disable_cooling: true}\n")
	if err != nil {
		t.Fatal(err)
	}
	if !c.Limits.DisableCooling || !c.SettingsOf("anthropic").DisableCooling || c.SettingsOf("openai").DisableCooling {
		t.Fatalf("开关解析不对：limits=%v anthropic=%+v openai=%+v", c.Limits.DisableCooling, c.SettingsOf("anthropic"), c.SettingsOf("openai"))
	}
	if c.SettingsOf("anthropic").Options.Kind != 0 {
		t.Fatalf("disable_cooling 应走宿主的键，不该留在选项里：%+v", c.SettingsOf("anthropic").Options)
	}
	if !strings.Contains(strings.Join(HostKeys, ","), "disable_cooling") {
		t.Fatalf("HostKeys 缺 disable_cooling：%v", HostKeys)
	}
	if _, err := compile(t, "plugin_settings:\n  openai: {disable_cooling: yesplease}\n"); err == nil || !strings.Contains(err.Error(), "disable_cooling 要写 true 或 false") {
		t.Fatalf("插件层写错类型应报错：%v", err)
	}
	if _, err := compile(t, "limits: {disable_cooling: 1}\n"); err == nil {
		t.Fatalf("全局写错类型应报错")
	}
}

// ReadLegacy 读旧配置的 upstreams（给 rosetta migrate）：认识的几项读出来，旧的请求头写法报错要手动改。
func TestReadLegacy(t *testing.T) {
	dir := t.TempDir()
	conf := "upstreams:\n  - {name: ds, executor: compatible, format: claude, base_url: \"http://d\", models: [\"deepseek-*\"], count_tokens: upstream}\n" +
		"  - {name: cx, executor: openai, models: auto, options: {model_map: {a: b}}}\n"
	_ = os.WriteFile(filepath.Join(dir, File), []byte(conf), 0o600)
	us, err := ReadLegacy(dir)
	if err != nil || len(us) != 2 {
		t.Fatalf("%+v %v", us, err)
	}
	if u := us[0]; u.Name != "ds" || u.Executor != "compatible" || u.Format != llm.FormatClaude || u.BaseURL != "http://d" ||
		u.CountTokens != CountUpstream || u.Models.Kind != yaml.SequenceNode {
		t.Fatalf("第 1 个：%+v", u)
	}
	if u := us[1]; u.Models.Value != "auto" || u.Options.Kind == 0 {
		t.Fatalf("第 2 个：%+v", u)
	}
	_ = os.WriteFile(filepath.Join(dir, File), []byte("upstreams:\n  - {name: cx, executor: openai, headers: {A: b}}\n"), 0o600)
	if _, err := ReadLegacy(dir); err == nil || !strings.Contains(err.Error(), "第 2 行：upstreams 的 headers 迁移不了") {
		t.Fatalf("旧的请求头写法要报错：%v", err)
	}
}

// 以前规则引擎的顶层键、规则目录一律报错，写清改成什么。
func TestRulesRejected(t *testing.T) {
	_, err := compile(t, good+"rules: []\nscript_ms: 5\n")
	if err == nil || !strings.Contains(err.Error(), "第 7 行：不再写 rules：规则引擎已退役，改写成 plugin_settings 里插件的选项") ||
		!strings.Contains(err.Error(), "第 8 行：不再写 script_ms") {
		t.Fatalf("规则键应报错：%v", err)
	}
	if _, err := compile(t, good+"session_id: {}\n"); err == nil || !strings.Contains(err.Error(), "不再写 session_id") {
		t.Fatalf("session_id 应报错：%v", err)
	}
	if _, err := compile(t, good+"stagez: 1\n"); err == nil || !strings.Contains(err.Error(), "不认识的顶层键 stagez") {
		t.Fatalf("不认识的顶层键应报错：%v", err)
	}
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, File), []byte(good), 0o600)
	_ = os.MkdirAll(filepath.Join(dir, "rules"), 0o700)
	if _, err := Load(dir, Wiring{}); err != nil {
		t.Fatalf("空的 rules 目录不报错：%v", err)
	}
	_ = os.WriteFile(filepath.Join(dir, "rules", "r.yaml"), []byte("rules: []\n"), 0o600)
	if _, err := Load(dir, Wiring{}); err == nil || !strings.Contains(err.Error(), "配置目录里还有 rules/r.yaml：规则引擎已退役") {
		t.Fatalf("还有规则文件应报错：%v", err)
	}
}

// 编译工作区和源码目录重叠（同一个、父子、软链接解析后重叠）要拒绝：清理工作区会删到源码。
func TestCompileWorkOverlap(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "src")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(src, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		work string
		bad  bool
	}{
		{src, true},                              // 同一个
		{filepath.Join(src, ".build"), true},     // 工作区在源码里面
		{root, true},                             // 源码在工作区里面
		{filepath.Join(root, "link"), true},      // 软链接指向源码
		{filepath.Join(root, "link", "w"), true}, // 软链接下面、还不存在的目录
		{filepath.Join(root, "build"), false},
		{filepath.Join(root, "srcx"), false}, // 名字前缀相同不算重叠
	} {
		_, err := compile(t, "listen: 127.0.0.1:3000\ncompile: {enabled: true, source: "+src+", work: "+c.work+"}\n")
		if bad := err != nil && strings.Contains(err.Error(), "重叠"); bad != c.bad {
			t.Errorf("work=%s：应该拒绝=%v，实际 err=%v", c.work, c.bad, err)
		}
	}
}

// TestCheckPlugins：count_tokens 只能写 local 或 upstream；写 upstream 的插件要有吃 claude 格式的转换器。
func TestCheckPlugins(t *testing.T) {
	for _, c := range []struct{ conf, want string }{
		{"compatible: {count_tokens: upstream}", ""},
		{"anthropic: {count_tokens: local}", ""},
		{"openai: {count_tokens: upstream}", "plugin_settings：openai 的 count_tokens 写了 upstream，只有吃 claude 格式的插件能转发"},
		{"openai: {count_tokens: remote}", "plugin_settings：openai 的 count_tokens 要写 local 或 upstream"},
		{"kimi: {}", "plugin_settings：插件 kimi 不在本程序里（有 anthropic、compatible、openai）"},
		{"codex: {}", "plugin_settings：插件 codex 改名叫 openai 了，改成 openai"},
	} {
		_, err := compile(t, "plugin_settings:\n  "+c.conf+"\n")
		if c.want == "" {
			if err != nil {
				t.Errorf("%s：%v", c.conf, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s：%v", c.conf, err)
		}
	}
}
