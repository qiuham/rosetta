package app

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"rosetta/account"
	"rosetta/config"
	"rosetta/convgen"
	"rosetta/sdk/llm"

	"rosetta/testsupport/pluginids"
)

// 提交的登记表和 conv/* 一致：改了转换器包没重新生成（go run ./cmd/convgen），这里就不过。
func TestRegistryUpToDate(t *testing.T) {
	want, err := convgen.Generate("..")
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(convgen.Out[len("app/"):])
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatalf("%s 和 conv/* 不一致：在仓库根目录跑 go run ./cmd/convgen 再提交", convgen.Out)
	}
}

// 按插件汇总出的信息（暂定名）：插件划分照 CPA 的 provider，执行器、格式、固定头、认证方式和以前按执行器汇总的表相同
// （执行器 anthropic → 插件 anthropic，openai → openai，google → google，compatible → compatible）；登记表自洽。
func TestPlugins(t *testing.T) {
	if registryErr != nil {
		t.Fatal(registryErr)
	}
	oauth, key := account.AuthOAuth, account.AuthAPIKey
	type info struct {
		executor string
		formats  []llm.Format
		fixed    []string
		auths    []account.Auth
		baseURLs map[llm.Format]string
		http1    bool
	}
	want := map[string]info{
		// 第 2 步：Codex 照官方 0.172.0 组装，固定头换成官方的小写头名、按请求算出来的头和 WebSocket 握手的头。
		"openai": {"openai", []llm.Format{llm.FormatResponses}, []string{"authorization", "chatgpt-account-id", "content-type",
			"accept", "accept-encoding", "session-id", "thread-id", "x-client-request-id", "x-codex-window-id", "x-codex-turn-metadata",
			"x-codex-turn-state", "openai-beta", "sec-websocket-key", "sec-websocket-version", "sec-websocket-extensions"},
			[]account.Auth{oauth}, map[llm.Format]string{llm.FormatResponses: "https://chatgpt.com/backend-api/codex"}, false},
		"anthropic": {"anthropic", []llm.Format{llm.FormatClaude}, []string{"X-Api-Key", "Authorization", "Content-Type", "Accept"},
			[]account.Auth{oauth, key}, map[llm.Format]string{llm.FormatClaude: "https://api.anthropic.com"}, false},
		// v5-deepseek：默认地址按格式，claude 格式带 /anthropic（DeepSeek 官方文档）。
		"deepseek": {"deepseek", []llm.Format{llm.FormatChat, llm.FormatClaude, llm.FormatResponses}, []string{"X-Api-Key", "Authorization", "Content-Type", "Accept"},
			[]account.Auth{key}, map[llm.Format]string{llm.FormatChat: "https://api.deepseek.com", llm.FormatClaude: "https://api.deepseek.com/anthropic",
				llm.FormatResponses: "https://api.deepseek.com"}, false},
		"google": {"google", []llm.Format{llm.FormatAntigravity}, []string{"Authorization", "Content-Type"},
			[]account.Auth{oauth}, map[llm.Format]string{llm.FormatAntigravity: "https://daily-cloudcode-pa.googleapis.com"}, true},
	}
	got := map[string]info{}
	for name, p := range plugins {
		got[name] = info{p.executor, p.formats, p.fixed, p.auths, p.baseURLs, p.http1}
		if p.Title == "" {
			t.Errorf("插件 %s 缺显示名", name)
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("按插件汇总：\n%+v\n要\n%+v", got, want)
	}
	docs := pluginDocs(typeCfg(), nil)
	var order []string
	for _, d := range docs {
		order = append(order, d.Type)
	}
	// 先后照插件的 Order（用户 11-26 定：Anthropic、OpenAI、Google，DeepSeek 最后）。
	if !slices.Equal(order, []string{"anthropic", "openai", "google", "deepseek"}) || len(docs[2].Formats) != 0 ||
		!slices.Equal(docs[3].Formats, []string{"chat", "claude", "responses"}) {
		t.Errorf("GET /api/plugins 的元数据：%+v", docs)
	}
}

// 设置表单（用户 11-26）：每个选项都有中文名（title）和不超过 20 个字的说明；公共选项在所有插件里同一组（x-section，
// 每个选项都有组见 TestEveryOptionHasSection）；错误表的“怎么处理”是这个转换器许用的预设，带中文。
func TestConverterSchemaTitles(t *testing.T) {
	docs, err := converterDocs(typeCfg())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range docs {
		var s map[string]any
		if err := json.Unmarshal(d.Schema, &s); err != nil {
			t.Fatal(err)
		}
		checkTitles(t, d.Name, "", s)
		if d.Auth == "" {
			continue // 客户端转换器：只有地址、密钥位置这几项，没有模型、错误表、请求头
		}
		checkGroups(t, d.Name, s)
		sig := s["properties"].(map[string]any)["errors"].(map[string]any)["items"].(map[string]any)["properties"].(map[string]any)["signal"].(map[string]any)
		enum, titles := sig["enum"].([]any), sig["x-enum-titles"].([]any)
		if len(enum) == 0 || len(enum) != len(titles) || !slices.Contains(enum, any("retry_other")) {
			t.Errorf("%s 错误表的处理方式：%v %v", d.Name, enum, titles)
		}
		if d.Name == "google" && slices.Contains(enum, any("strip_thinking")) {
			t.Errorf("google 不许用 strip_thinking：%v", enum)
		}
	}
}

// 号用哪个转换器：插件、认证方式对得上，插件有几种格式时格式也对得上；对不上时说清楚。
func TestConverterOf(t *testing.T) {
	for _, e := range registry {
		if !slices.Contains(knownAuths, account.Auth(e.Auth)) {
			t.Errorf("%s 的认证方式 %q 业务包不认识", e.Name, e.Auth)
		}
	}
	for _, c := range []struct {
		plugin string
		format llm.Format
		auth   account.Auth
		want   string
	}{
		{"openai", "", account.AuthOAuth, "codex"},
		{"anthropic", "", account.AuthAPIKey, "anthropic-key"},
		{"anthropic", "", account.AuthOAuth, "anthropic-sub"},
		{"google", "", account.AuthOAuth, "antigravity"},
		{"deepseek", llm.FormatClaude, account.AuthAPIKey, "deepseek-claude"},
		{"deepseek", llm.FormatResponses, account.AuthAPIKey, "deepseek-responses"},
		{"deepseek", llm.FormatChat, account.AuthAPIKey, "deepseek-chat"},
		{"openai", "", account.AuthAPIKey, "插件 OpenAI 不支持 apikey 账号，支持：[oauth]"},
		{"codex", "", account.AuthOAuth, "插件 codex 改名叫 openai 了"},
		{"deepseek", "", account.AuthAPIKey, "插件 DeepSeek 的接口格式须为 chat 或 claude 或 responses，不能是 \"\""},
		{"kimi", "", account.AuthAPIKey, "插件 kimi 不在本程序里"},
	} {
		e, err := converterOf(typeCfg(), account.Account{Plugin: c.plugin, Format: string(c.format), Auth: c.auth})
		got := ""
		if err != nil {
			got = err.Error()
		} else {
			got = e.Name
		}
		if !strings.HasPrefix(got, c.want) {
			t.Errorf("%s/%s/%s 选到 %q，要 %q", c.plugin, c.format, c.auth, got, c.want)
		}
	}
}

// 管理接口的内容：每个转换器（上游的、客户端的）一项，有 Schema（object、字段带默认值）和第 1 层默认值。
// 环境变量 ROSETTA_WANT_CONVERTER 给了名字时，还要求有这个转换器（TestNewConverterPackage 在快照里跑它）。
func TestConverterDocs(t *testing.T) {
	docs, err := converterDocs(typeCfg())
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, d := range docs {
		names[d.Name] = true
		var s struct {
			Type       string                    `json:"type"`
			Properties map[string]map[string]any `json:"properties"`
		}
		key := "headers" // 上游转换器都有的选项；客户端转换器（Auth 是空的）都有 paths
		if d.Auth == "" {
			key = "paths"
		}
		if err := json.Unmarshal(d.Schema, &s); err != nil || s.Type != "object" || s.Properties[key] == nil {
			t.Errorf("%s 的 Schema 不对：%v %s", d.Name, err, d.Schema)
		}
		var dv map[string]any
		if err := json.Unmarshal(d.Defaults, &dv); err != nil {
			t.Errorf("%s 的默认值不是 JSON 对象：%v", d.Name, err)
		}
	}
	if len(docs) != len(registry)+len(clientRegistry) {
		t.Errorf("%d 项，登记表有 %d 个上游转换器、%d 个客户端转换器", len(docs), len(registry), len(clientRegistry))
	}
	if w := os.Getenv("ROSETTA_WANT_CONVERTER"); w != "" && !names[w] {
		t.Errorf("没有转换器 %s：%v", w, names)
	}
	if w := os.Getenv("ROSETTA_WANT_CONVERTER"); w != "" {
		t.Logf("有转换器 %s", w)
	}
}

// fakeConv 是“加一个转换器”的最小包：只放这一个目录，别的不改。
const fakeConv = `package fake

import (
	"errors"

	"rosetta/core"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/llm/reg"
	"rosetta/sdk/opt"
)

type Options struct {
	opt.Base ` + "`yaml:\",inline\"`" + `
	Greeting string ` + "`yaml:\"greeting\" jsonschema:\"description=问候语\"`" + `
}

func Defaults() Options { return Options{Greeting: "hi"} }

type Converter struct{}

func (Converter) Format() string                       { return "fake" }
func (Converter) Mode(string, string, bool) core.Mode { return core.Mode{} }
func (Converter) Build(core.Input[ir.Request], *core.Attempt) (*core.OutRequest, core.UpstreamReader[ir.Event], error) {
	return nil, nil, errors.New("fake")
}

var Fake = reg.Upstream[Options]{Name: "fake", Converter: Converter{}, Defaults: Defaults, Plugin: "deepseek", Executor: "deepseek", Auth: reg.APIKey}
`

// 加一个转换器只要放一个包：源码目录 = 本仓库 + conv/fake（登记表不动），走后台编译同一个快照步骤（在快照里生成登记表），
// 然后在快照里跑 TestConverterDocs：新转换器被认出、出得了 Schema。要跑 go test，-short 时跳过。
func TestNewConverterPackage(t *testing.T) {
	if testing.Short() {
		t.Skip("要在快照里跑 go test")
	}
	src, work := t.TempDir(), t.TempDir()
	t.Cleanup(func() { _ = removeTree(work) })
	if err := copySource("..", src); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(src, "conv", "fake"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "conv", "fake", "fake.go"), []byte(fakeConv), 0o644); err != nil {
		t.Fatal(err)
	}
	snap, err := snapshot(src, filepath.Join(work, "snap"), convgen.Write)
	if err != nil {
		t.Fatal(err)
	}
	gen, err := os.ReadFile(filepath.Join(snap.Snapshot, convgen.Out))
	if err != nil || !strings.Contains(string(gen), "reg.OfUpstream(fake.Fake)") {
		t.Fatalf("快照里的登记表没有 fake：%v\n%s", err, gen)
	}
	if old, _ := os.ReadFile(filepath.Join(src, convgen.Out)); strings.Contains(string(old), "fake") {
		t.Fatal("源码目录不该被改")
	}
	cmd := exec.Command("go", "test", "-trimpath", "-count=1", "-p", "2", "-run", "^TestConverterDocs$", "-v", "./app")
	cmd.Dir = snap.Snapshot
	cmd.Env = append(os.Environ(), "ROSETTA_WANT_CONVERTER=fake", "GOFLAGS=-mod=readonly", "GOPROXY=off", "GOWORK=off")
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "有转换器 fake") {
		t.Fatalf("快照里的 TestConverterDocs：%v\n%s", err, out)
	}
}

// 转换器不合约定：后台编译的快照步骤失败，报出哪个包缺什么。
func TestSnapshotRejectsBadConverter(t *testing.T) {
	src := t.TempDir()
	for p, s := range map[string]string{
		"go.mod":      "module rosetta\n\ngo 1.26\n",
		"conv/x/x.go": "package x\n\nimport \"rosetta/sdk/llm/reg\"\n\nvar X = reg.Upstream[O]{Name: \"x\", Converter: C{}}\n",
	} {
		_ = os.MkdirAll(filepath.Dir(filepath.Join(src, p)), 0o755)
		if err := os.WriteFile(filepath.Join(src, p), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	root := filepath.Join(t.TempDir(), "snap")
	t.Cleanup(func() { _ = removeTree(root) })
	_, err := snapshot(src, root, convgen.Write)
	var ge *genError
	if err == nil || !strings.Contains(err.Error(), "conv/x 的 X") || !strings.Contains(err.Error(), "缺 Defaults") || !errors.As(err, &ge) {
		t.Fatalf("应该报 conv/x 缺什么：%v", err)
	}
	if es, _ := os.ReadDir(root); len(es) != 0 {
		t.Errorf("失败时不该留快照：%d 项", len(es))
	}
}

// clientVersion：执行器自己发的请求用 oauth 号的转换器照的版本号（official.yaml），插件设置的 client_version 能盖；
// 只有 api key 转换器的（compatible）是空串。
func TestClientVersion(t *testing.T) {
	for conf, want := range map[string]map[string]string{
		"": {pluginids.OpenAI: "0.172.0", pluginids.DeepSeek: "", "nope": ""},
		"plugin_settings:\n  openai: {client_version: 0.180.0}\n": {pluginids.OpenAI: "0.180.0"},
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "rosetta.yaml"), []byte(conf), 0o600); err != nil {
			t.Fatal(err)
		}
		pluginids.Seed(t, dir)
		cfg, err := LoadConfig(dir)
		if err != nil {
			t.Fatal(err)
		}
		for name, v := range want {
			if got := clientVersion(cfg, name); got != v { // 插件 oauth 号的转换器前两层的 client_version
				t.Errorf("%s：%q，要 %q", name, got, v)
			}
		}
	}
	if ClientVersion("Codex") != "0.172.0" || ClientVersion("agy") != "1.5.18" || ClientVersion("nope") != "" {
		t.Errorf("照的客户端版本：Codex %q，agy %q", ClientVersion("Codex"), ClientVersion("agy"))
	}
}

// checkTitles 查 Schema s 里每个选项（连里层）都有中文名，中文名、说明不太长。
func checkTitles(t *testing.T, conv, path string, s map[string]any) {
	t.Helper()
	props, _ := s["properties"].(map[string]any)
	for k, v := range props {
		p := v.(map[string]any)
		at := conv + " " + path + k
		title, _ := p["title"].(string)
		desc, _ := p["description"].(string)
		switch {
		case title == "":
			t.Errorf("%s 没有中文名", at)
		case utf8.RuneCountInString(title) > 14:
			t.Errorf("%s 的中文名太长：%s", at, title)
		case utf8.RuneCountInString(desc) > 20:
			t.Errorf("%s 的说明超过 20 个字：%s", at, desc)
		}
		for _, sub := range []any{p, p["items"], p["additionalProperties"]} {
			if m, ok := sub.(map[string]any); ok && m["properties"] != nil {
				checkTitles(t, conv, path+k+".", m)
			}
		}
	}
}

// checkGroups 查顶层选项的分组：常用的是 models、model_map、exclude_models、errors、headers，别的是高级。
func checkGroups(t *testing.T, conv string, s map[string]any) {
	t.Helper()
	props := s["properties"].(map[string]any)
	for k, want := range map[string]string{"models": "model", "model_map": "model", "exclude_models": "model", "errors": "error", "headers": "header"} {
		if g := props[k].(map[string]any)["x-section"]; g != want {
			t.Errorf("%s %s 的分组是 %v，要 %s", conv, k, g, want)
		}
	}
}

// clientVersion 是插件 plugin 的 oauth 号的转换器在前两层合出的 client_version；没有时是空串。
func clientVersion(cfg *config.Config, plugin string) string {
	o, err := pluginOptions(cfg, plugin)
	if err != nil {
		return ""
	}
	if c, ok := o.(interface{ CommonOptions() *llm.Common }); ok {
		return c.CommonOptions().ClientVersion
	}
	return ""
}
