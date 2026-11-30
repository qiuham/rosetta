package app

import (
	"net/http/httptest"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"rosetta/config"
	"rosetta/sdk/llm"
)

// clientCfg 是编号就是类型的配置（上游插件、客户端插件都有），settings 是 plugin_settings 的 YAML（键写插件类型）。
func clientCfg(t *testing.T, settings string) *config.Config {
	t.Helper()
	c := typeCfg()
	for typ := range clientPlugins {
		c.PluginTypes[typ] = typ
	}
	c.Settings = map[string]config.PluginSettings{}
	var m map[string]yaml.Node
	if err := yaml.Unmarshal([]byte(settings), &m); err != nil {
		t.Fatal(err)
	}
	for k, n := range m {
		var ps config.PluginSettings
		if err := n.Decode(&ps); err != nil {
			t.Fatal(err)
		}
		c.Settings[k] = ps
	}
	return c
}

// 内置客户端插件的默认入口：每个地址一个入口，数 token 的入口按路径认；模型列表的地址按地址归拢，按插件的先后。
func TestBuildEntries(t *testing.T) {
	tb, err := buildEntries(clientCfg(t, "{}"))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range tb.entries {
		got = append(got, e.Path+"="+e.Client)
	}
	want := "POST /v1/messages=claude_code POST /v1/messages/count_tokens=claude_code POST /v1/responses=codex_cli POST /responses=codex_cli " +
		"POST /v1/chat/completions=openai_compatible POST /chat/completions=openai_compatible"
	if strings.Join(got, " ") != want {
		t.Fatalf("入口：%v\n要 %s", got, want)
	}
	if tb.ops["POST /v1/messages/count_tokens"] != llm.OpCountTokens || tb.ops["POST /v1/messages"] != "" {
		t.Fatalf("操作：%v", tb.ops)
	}
	if n := len(tb.models["GET /v1/models"]); n != 3 {
		t.Fatalf("GET /v1/models 有 %d 个客户端认领，要 3", n)
	}
	if n := len(tb.models["GET /models"]); n != 2 {
		t.Fatalf("GET /models 有 %d 个客户端认领，要 2", n)
	}
}

// 写错的客户端插件设置不生效：地址重复、占了网关自己的地址、写法不对、写了上游插件才有的设置、写了没声明的键。
func TestCheckClients(t *testing.T) {
	for _, c := range []struct{ name, settings, want string }{
		{"地址重复", `openai_compatible: {paths: ["POST /v1/responses"]}`, "地址 POST /v1/responses 写了两次"},
		{"占了网关的地址", `codex_cli: {paths: ["GET /healthz"]}`, "地址 GET /healthz 写了两次"},
		{"管理接口", `codex_cli: {paths: ["POST /api/x"]}`, "/api/x"},
		{"没写方法", `codex_cli: {paths: ["/v2/responses"]}`, "要写成“方法 路径”"},
		{"模型列表不是 GET", `codex_cli: {models_paths: ["POST /models"]}`, "只能是 GET"},
		{"上游插件的设置", `codex_cli: {base_url: "https://x"}`, "设置里不能写 base_url"},
		{"没声明的键", `codex_cli: {nope: 1}`, "字段 nope 没有声明"},
		{"密钥位置写两样", `codex_cli: {key_from: [{header: X-Api-Key, query: key}]}`, "要写请求头或查询参数之一"},
	} {
		t.Run(c.name, func(t *testing.T) {
			err := checkClients(clientCfg(t, c.settings))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("要报 %q：%v", c.want, err)
			}
		})
	}
	if err := checkClients(clientCfg(t, `codex_cli: {paths: ["POST /v1/responses", "POST /v2/responses"]}`)); err != nil {
		t.Fatalf("加一个地址：%v", err)
	}
}

// 密钥按入口的 key_from 读：请求头（带不带前缀）、查询参数；没写时照网关自己的地址（X-Api-Key 或 Bearer）。转给上游前去掉放密钥的头。
func TestKeyOf(t *testing.T) {
	c := &llm.ClientCommon{KeyFrom: []llm.KeySource{{Header: "x-goog-api-key"}, {Query: "key"}, {Header: "Authorization", Scheme: "Bearer"}}}
	for _, x := range []struct {
		url    string
		header map[string]string
		want   string
	}{
		{"/x?key=q1", nil, "q1"},
		{"/x", map[string]string{"X-Goog-Api-Key": "g1"}, "g1"},
		{"/x", map[string]string{"Authorization": "bearer b1"}, "b1"},
		{"/x", map[string]string{"Authorization": "Basic b1"}, ""},
		{"/x", map[string]string{"X-Api-Key": "k1"}, ""}, // 没写 X-Api-Key：不读
	} {
		r := httptest.NewRequest("POST", x.url, nil)
		for k, v := range x.header {
			r.Header.Set(k, v)
		}
		if got, _ := keyOf(r, c); got != x.want {
			t.Errorf("%s %v：读到 %q，要 %q", x.url, x.header, got, x.want)
		}
	}
	r := httptest.NewRequest("GET", "/status", nil)
	r.Header.Set("X-Api-Key", "k1")
	if got, strip := keyOf(r, nil); got != "k1" || strings.Join(strip, ",") != "X-Api-Key,Authorization" {
		t.Errorf("网关自己的地址：%q %v", got, strip)
	}
	if _, strip := keyOf(r, c); strings.Join(strip, ",") != "x-goog-api-key,Authorization" {
		t.Errorf("去掉的头：%v", strip)
	}
}

// 发布的程序（没有构建清单）里，客户端插件和上游插件一样算“在跑”：插件页显示生效中，不是安装中。
func TestRunningVersionsHasClients(t *testing.T) {
	got := (&pluginDir{}).runningVersions()
	for typ := range clientPlugins {
		if got[typ] != presetVersion {
			t.Errorf("客户端插件 %s 不在正在跑的程序里：%v", typ, got)
		}
	}
	for typ := range plugins {
		if got[typ] != presetVersion {
			t.Errorf("上游插件 %s 不在正在跑的程序里：%v", typ, got)
		}
	}
}
