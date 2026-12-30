package config

import (
	"errors"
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
platforms:
  openai: {base_url: "http://x", models: ["gpt-5*"]}
limits: {max_attempts: 3}
`

// testWiring 是测试用的平台和客户端（照登记表）；每次给新的（测试里可以往里加）。
func testWiring() Wiring {
	return Wiring{Platforms: map[string][]llm.Format{"openai": {llm.FormatResponses}, "google": {llm.FormatChat},
		"compatible": {llm.FormatClaude, llm.FormatResponses}, "anthropic": {llm.FormatClaude}},
		Clients: map[string]bool{"claude_code": true, "codex_cli": true}}
}

// compile 把 conf 写进临时配置目录的 rosetta.yaml，加载一次。
func compile(t *testing.T, conf string) (*Config, error) {
	t.Helper()
	return loadWith(t, conf, testWiring())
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
	c, err := compile(t, "platforms: {}\n")
	if err != nil {
		t.Fatal(err)
	}
	if c.Listen != DefaultListen || DefaultListen != "127.0.0.1:8080" {
		t.Fatalf("没写 listen 应该用 %s：%q", DefaultListen, c.Listen)
	}
}

func TestParse(t *testing.T) {
	c, err := compile(t, good)
	if err != nil {
		t.Fatal(err)
	}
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
		"不认识的平台":  strings.Replace(good, "  openai:", "  openaix:", 1),
		"平台写了两次":  strings.Replace(good, "limits:", "  openai: {}\nlimits:", 1),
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

// 去掉的顶层键（插件设置、后台编译、检查更新）再写就加载失败，报错带行号，写清改成什么。
func TestMovedKeysRejected(t *testing.T) {
	conf := good + "plugin_settings:\n  openai: {}\ncompile: {enabled: true}\nclient_updates: []\n"
	_, err := compile(t, conf)
	if err == nil {
		t.Fatal("应该报错")
	}
	for _, want := range []string{
		"rosetta.yaml 第 7 行：不再写 plugin_settings：插件去掉了：平台的选项直接写在 platforms.<平台> 下面",
		"rosetta.yaml 第 9 行：不再写 compile：后台编译去掉了；交班的 drain、drain_timeout 搬到了顶层",
		"rosetta.yaml 第 10 行：不再写 client_updates：检查更新去掉了",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("错误应含 %q：%v", want, err)
		}
	}
}

// 平台设置：宿主的键（base_url、count_tokens）读出来，别的键（转换器的选项）原样留着；没写的平台是零值；
// 宿主的键写成别的类型报错带行号。
func TestPlatformSettings(t *testing.T) {
	c, err := compile(t, good+"\n")
	if err != nil {
		t.Fatal(err)
	}
	p := c.Platforms["openai"]
	if p.BaseURL != "http://x" || p.Options.Kind != yaml.MappingNode || len(p.Options.Content) != 2 || p.Options.Content[0].Value != "models" {
		t.Fatalf("解析不对：%+v", p)
	}
	if z := c.Platforms["anthropic"]; z.BaseURL != "" || z.Options.Kind != 0 {
		t.Fatalf("没写的平台要是零值：%+v", z)
	}
	// 令牌地址、模拟的客户端版本、档位设置都是转换器的选项，不是宿主的键：原样留在选项里，和 base_url 同级。
	conf := "platforms:\n  google:\n    base_url: \"http://g\"\n    client_version: \"1.6.4\"\n    agy: {quota: [a]}\n    model_map: {a: b}\n"
	if c, err = compile(t, conf); err != nil {
		t.Fatalf("选项和宿主键同级：%v", err)
	} else if c.Platforms["google"].BaseURL != "http://g" || len(c.Platforms["google"].Options.Content) != 6 {
		t.Fatalf("选项应留在选项里：%v %+v", err, c.Platforms["google"])
	}
	if c, err = compile(t, "platforms:\n  openai: {count_tokens: local}\n"); err != nil || c.Platforms["openai"].Options.Kind != 0 ||
		c.Platforms["openai"].CountTokens != "local" {
		t.Fatalf("只写宿主的键时没有选项：%v", err)
	}
	if c, err = compile(t, "platforms:\n  openai:\n    base_url_claude: https://c.test\n    base_url_chat: https://h.test\n    base_url_responses: https://r.test\n    base_url_antigravity: https://a.test\n"); err != nil ||
		c.Platforms["openai"].BaseURLFor("claude") != "https://c.test" || c.Platforms["openai"].BaseURLFor("chat") != "https://h.test" ||
		c.Platforms["openai"].BaseURLFor("responses") != "https://r.test" || c.Platforms["openai"].BaseURLFor("antigravity") != "https://a.test" || c.Platforms["openai"].BaseURLFor("claude") != c.Platforms["openai"].BaseURLClaude {
		t.Fatalf("按格式地址解析不对：%v %+v", err, c)
	}
	if _, err = compile(t, "platforms:\n  openai:\n    base_url: [a]\n"); err == nil || !strings.Contains(err.Error(), "第 3 行：platforms 里的 base_url 要写字符串") {
		t.Fatalf("宿主的键写错类型：%v", err)
	}
	if _, err = compile(t, "platforms:\n  openai: [a]\n"); err == nil || !strings.Contains(err.Error(), "第 2 行：platforms 里每个平台的设置要写成映射") {
		t.Fatalf("平台设置写成列表：%v", err)
	}
}

// 客户端设置整段原样留着（由客户端自己的选项声明查）；写成空当没写；不是映射报错带行号。
func TestClients(t *testing.T) {
	conf := "clients:\n  claude_code:\n    paths: [/v1/messages]   # 入口\n    key_from: [x-api-key]\n  codex_cli:\n"
	c, err := compile(t, conf)
	if err != nil {
		t.Fatal(err)
	}
	n := c.Clients["claude_code"]
	if n.Kind != yaml.MappingNode || len(n.Content) != 4 || n.Content[0].Value != "paths" || n.Content[1].Kind != yaml.SequenceNode ||
		n.Line != 3 {
		t.Fatalf("客户端设置解析不对：%+v", n)
	}
	if z := c.Clients["codex_cli"]; z.Kind != 0 {
		t.Fatalf("写成空当没写：%+v", z)
	}
	if c, err = compile(t, "clients: {codex_cli: {}}\nplatforms: {openai: {}}\n"); err != nil ||
		c.Clients["codex_cli"].Kind != 0 || c.Platforms["openai"].Options.Kind != 0 {
		t.Fatalf("写成空映射、只有宿主键时也没有选项：%v", err)
	}
	if _, err = compile(t, "clients:\n  codex_cli: foo\n"); err == nil || !strings.Contains(err.Error(), "第 2 行：clients 里 codex_cli 的设置要写成映射（键: 值）") {
		t.Fatalf("客户端设置写成字符串：%v", err)
	}
}

// OptionNamespaces：平台的给去掉宿主键以后的选项，客户端的给整段，没写的和没有的都是零值。
func TestOptionNamespaces(t *testing.T) {
	c, err := compile(t, good+"clients:\n  codex_cli: {paths: [/v1/responses]}\nplatforms2: {}\n")
	if err == nil { // 占位的错键不该出现
		t.Fatal("platforms2 不该认")
	}
	c, err = compile(t, good+"clients:\n  codex_cli: {paths: [/v1/responses]}\n")
	if err != nil {
		t.Fatal(err)
	}
	if n := c.Platforms["openai"].Options; n.Kind != yaml.MappingNode || len(n.Content) != 2 || n.Content[0].Value != "models" {
		t.Fatalf("平台的选项：%+v", n)
	}
	if n := c.Clients["codex_cli"]; n.Kind != yaml.MappingNode || n.Content[0].Value != "paths" {
		t.Fatalf("客户端的选项：%+v", n)
	}
	for _, name := range []string{"anthropic", "claude_code", "kimi"} {
		if c.Platforms[name].Options.Kind != 0 || c.Clients[name].Kind != 0 {
			t.Errorf("%s 没写，应该是零值", name)
		}
	}
}

// TestDisableCooling：全局、平台层都能关冷却；平台的开关走宿主的键，不留在转换器选项里；写错类型报错带行号。
func TestDisableCooling(t *testing.T) {
	c, err := compile(t, "platforms:\n  openai: {base_url: \"http://x\", models: [\"gpt-5*\"]}\n  anthropic: {disable_cooling: true}\nlimits: {max_attempts: 3, disable_cooling: true}\n")
	if err != nil {
		t.Fatal(err)
	}
	if !c.Limits.DisableCooling || !c.Platforms["anthropic"].DisableCooling || c.Platforms["openai"].DisableCooling {
		t.Fatalf("开关解析不对：limits=%v anthropic=%+v openai=%+v", c.Limits.DisableCooling, c.Platforms["anthropic"], c.Platforms["openai"])
	}
	if c.Platforms["anthropic"].Options.Kind != 0 {
		t.Fatalf("disable_cooling 应走宿主的键，不该留在选项里：%+v", c.Platforms["anthropic"].Options)
	}
	if !strings.Contains(strings.Join(HostKeys, ","), "disable_cooling") {
		t.Fatalf("HostKeys 缺 disable_cooling：%v", HostKeys)
	}
	if _, err := compile(t, "platforms:\n  openai: {disable_cooling: yesplease}\n"); err == nil || !strings.Contains(err.Error(), "disable_cooling 要写 true 或 false") {
		t.Fatalf("平台层写错类型应报错：%v", err)
	}
	if _, err := compile(t, "limits: {disable_cooling: 1}\n"); err == nil {
		t.Fatalf("全局写错类型应报错")
	}
}

// 以前规则引擎的顶层键、规则目录一律报错，写清改成什么。
func TestRulesRejected(t *testing.T) {
	_, err := compile(t, good+"rules: []\nscript_ms: 5\n")
	if err == nil || !strings.Contains(err.Error(), "第 7 行：不再写 rules：规则引擎已退役，改写成 platforms 里平台的选项") ||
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

// TestCheckNames：count_tokens 只能写 local 或 upstream；写 upstream 的平台要有吃 claude 格式的转换器；
// 平台名、客户端名要在本程序里；Wiring 不知道（零值）时不查名字。
func TestCheckNames(t *testing.T) {
	for _, c := range []struct{ conf, want string }{
		{"compatible: {count_tokens: upstream}", ""},
		{"anthropic: {count_tokens: local}", ""},
		{"openai: {count_tokens: upstream}", "platforms：openai 的 count_tokens 写了 upstream，只有吃 claude 格式的平台能转发"},
		{"openai: {count_tokens: remote}", "platforms：openai 的 count_tokens 要写 local 或 upstream"},
		{"mystery: {}", "platforms：平台 mystery 不在本程序里（有 anthropic、compatible、google、openai）"},
	} {
		_, err := compile(t, "platforms:\n  "+c.conf+"\n")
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
	if _, err := compile(t, "clients:\n  kimi_cli: {}\n"); err == nil ||
		!strings.Contains(err.Error(), "clients：客户端 kimi_cli 不在本程序里（有 claude_code、codex_cli）") {
		t.Errorf("不认识的客户端：%v", err)
	}
	// 以后加的平台、客户端：程序里登记了就认，配置不用改。
	w := testWiring()
	w.Platforms["minimax"] = nil
	w.Clients["pi"] = true
	if _, err := loadWith(t, "platforms: {minimax: {}}\nclients: {pi: {}}\n", w); err != nil {
		t.Errorf("登记了就该认：%v", err)
	}
	if _, err := loadWith(t, "platforms: {mystery: {}}\nclients: {kimi_cli: {}}\n", Wiring{}); err != nil {
		t.Errorf("Wiring 零值不查名字：%v", err)
	}
}

// 会话、交班和策略：没写用默认值；写了照写的（session_affinity 没写是开，写 false 是关）；策略写错、时长是负数报错。
func TestSessionAndStrategy(t *testing.T) {
	c, err := compile(t, good)
	if err != nil {
		t.Fatal(err)
	}
	if c.Strategy != "round_robin" || c.RebindOn != "quota" || c.SessionTTL != time.Hour || !c.SessionAffinity ||
		c.Drain != 5*time.Second || c.DrainTimeout != 30*time.Minute {
		t.Fatalf("默认值不对：strategy=%s rebind_on=%s ttl=%v affinity=%v drain=%v timeout=%v",
			c.Strategy, c.RebindOn, c.SessionTTL, c.SessionAffinity, c.Drain, c.DrainTimeout)
	}
	for _, s := range []string{"fill_first", "round_robin", "weighted_round_robin"} {
		for _, r := range []string{"any", "quota", "never"} {
			c, err := compile(t, "strategy: "+s+"\nrebind_on: "+r+"\nsession_ttl: 30m\nsession_affinity: false\ndrain: 0s\ndrain_timeout: 1m\n")
			if err != nil {
				t.Fatal(err)
			}
			if c.Strategy != s || c.RebindOn != r || c.SessionTTL != 30*time.Minute || c.SessionAffinity ||
				c.Drain != 5*time.Second || c.DrainTimeout != time.Minute {
				t.Fatalf("显式值不对：%+v", c)
			}
		}
	}
	for conf, want := range map[string]string{
		"strategy: random\n":        "strategy 要写 fill_first、round_robin 或 weighted_round_robin，不能写 \"random\"",
		"rebind_on: always\n":       "rebind_on 要写 any、quota 或 never，不能写 \"always\"",
		"session_ttl: -1h\n":        "session_ttl 不能是负数",
		"session_affinity: 1\n":     "第 7 行：session_affinity 里的值 1 写法不对，要写 true 或 false",
		"session_ttl: 1d\n":         "第 7 行：session_ttl 里的值 1d 写法不对，要写时长，例如 30s、2m",
		"stratgy: round_robin\n":    "stratgy",
		"strategy: [round_robin]\n": "strategy 的写法不对",
	} {
		if _, err := compile(t, good+conf); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q：要报“%s”，得 %v", conf, want, err)
		}
	}
}

// Loader：第一次读失败直接报错；运行期改坏了旧配置照用；改回来清掉错误。
func TestLoader(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, File)
	if err := os.WriteFile(p, []byte("platforms: {mystery: {}}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewLoader(dir, testWiring(), nil, nil); err == nil || !strings.Contains(err.Error(), "平台 mystery 不在本程序里") {
		t.Fatalf("第一次读失败应该报错：%v", err)
	}
	if err := os.WriteFile(p, []byte(good), 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := NewLoader(dir, testWiring(), func(c *Config) error {
		if c.Clients["claude_code"].Kind != 0 {
			return errors.New("claude_code 的选项不对")
		}
		return nil
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(p, []byte("strategy: bad\n"), 0o600)
	if err := l.Reload(); err == nil {
		t.Fatal("改坏了应该报错")
	}
	if st := l.Status(); st.Version != 1 || st.Failures != 1 || st.LastError == "" || l.Current().Strategy != "round_robin" {
		t.Fatalf("改坏后旧配置照用：%+v strategy=%s", st, l.Current().Strategy)
	}
	if _, h, err := l.Text(); err != nil {
		t.Fatal(err)
	} else if l.Write([]byte("strategy: fill_first\n"), h) != nil {
		t.Fatal("Write 应该成功")
	}
	if l.Current().Strategy != "fill_first" || l.Status().LastError != "" {
		t.Fatalf("改好以后换上新配置：%s %+v", l.Current().Strategy, l.Status())
	}
	_ = os.WriteFile(p, []byte("clients: {claude_code: {paths: [/v1/messages]}}\n"), 0o600)
	if err := l.Reload(); err == nil || !strings.Contains(err.Error(), "claude_code 的选项不对") {
		t.Fatalf("Check 不过时这份配置不生效：%v", err)
	}
	if l.Status().Version != 2 {
		t.Fatalf("版本不该涨：%+v", l.Status())
	}
	if err := l.Try([]byte("clients: {claude_code: {}}\n")); err != nil {
		t.Fatalf("Try：%v", err)
	}
}
