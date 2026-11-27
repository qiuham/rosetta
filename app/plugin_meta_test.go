package app

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"rosetta/account"
	"rosetta/admin"
	"rosetta/config"
	"rosetta/store"
)

// metaEnv 是只有本程序插件的插件目录（没有源码目录）和对上编号的配置。
func metaEnv(t *testing.T) (*pluginDir, *config.Config) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "plugins")
	ids, err := bindIDs(root)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Dir: t.TempDir(), PluginTypes: ids, Compile: config.Compile{Plugins: root}}
	return &pluginDir{cfg: func() *config.Config { return cfg }, now: time.Now}, cfg
}

func docOf(t *testing.T, d *pluginDir, cfg *config.Config, id string) admin.PluginDoc {
	t.Helper()
	meta, err := d.meta()
	if err != nil {
		t.Fatal(err)
	}
	for _, doc := range pluginDocs(cfg, meta) {
		if doc.ID == id {
			return doc
		}
	}
	t.Fatalf("没有插件 %s", id)
	return admin.PluginDoc{}
}

func platformNames(doc admin.PluginDoc) string {
	var out []string
	for _, pf := range doc.Platforms {
		out = append(out, pf.Name)
	}
	return strings.Join(out, ",")
}

// 改名称、描述、适用平台（用户 11-27 定）：只写 state.json，插件列表马上跟着变，插件目录签名不变（不重编）；
// 改成和声明的一样记 nil；描述写空串用回声明的。
func TestPluginUpdateMeta(t *testing.T) {
	d, cfg := metaEnv(t)
	ctx := context.Background()
	anth := cfg.IDOfType("anthropic")
	sig := pluginsSig(d.root())
	name, note, pfs := "Claude 直连", "填 Anthropic 的 API Key", []string{"anthropic", " deepseek "}
	if err := d.Update(ctx, "boss", anth, admin.PluginChange{Name: &name, Note: &note, Platforms: &pfs}); err != nil {
		t.Fatal(err)
	}
	doc := docOf(t, d, cfg, anth)
	if doc.Name != name || doc.Note != note || platformNames(doc) != "anthropic,deepseek" {
		t.Fatalf("改后：%s %s %s", doc.Name, doc.Note, platformNames(doc))
	}
	if doc.Platforms[1].Title != "DeepSeek" || doc.Platforms[1].Icon == "" {
		t.Fatalf("目录里的平台要带显示名、图标：%+v", doc.Platforms[1])
	}
	if got := pluginsSig(d.root()); got != sig {
		t.Fatalf("改元数据不该重编：%q → %q", sig, got)
	}
	b, _ := os.ReadFile(filepath.Join(d.root(), "state.json"))
	if !strings.Contains(string(b), `"deepseek"`) || !strings.Contains(string(b), note) {
		t.Fatalf("state.json：%s", b)
	}
}

// 改回声明的：适用平台记 nil；描述写空串就是没有描述（11-27 用户定：默认空，不用插件声明的说明）；名称不动。
func TestPluginUpdateMetaBack(t *testing.T) {
	d, cfg := metaEnv(t)
	ctx := context.Background()
	anth := cfg.IDOfType("anthropic")
	name, note, pfs := "Claude 直连", "填 Anthropic 的 API Key", []string{"anthropic", "deepseek"}
	if err := d.Update(ctx, "boss", anth, admin.PluginChange{Name: &name, Note: &note, Platforms: &pfs}); err != nil {
		t.Fatal(err)
	}
	declared, empty := []string{"anthropic"}, ""
	if err := d.Update(ctx, "boss", anth, admin.PluginChange{Note: &empty, Platforms: &declared}); err != nil {
		t.Fatal(err)
	}
	doc := docOf(t, d, cfg, anth)
	if doc.Note != "" || platformNames(doc) != "anthropic" || doc.Name != name {
		t.Fatalf("改回默认：%+v", doc)
	}
	stateMu.Lock()
	st, _ := readState(d.root())
	stateMu.Unlock()
	if s := st.Plugins[anth]; s.Platforms != nil || s.Note != "" {
		t.Fatalf("和声明的一样要记空：%+v", s)
	}
}

// 认证方式（v5-detail，用户 11-27 定）：默认是插件实现了的全部；只勾 API Key 以后 PluginDoc.Auths 只剩它（添加账号只按它列插件），
// SupportedAuths 照旧是实现了的；勾回全部记 nil。反例：没勾、插件没实现的、重复的回 400。
func TestPluginUpdateAuths(t *testing.T) {
	d, cfg := metaEnv(t)
	ctx := context.Background()
	anth := cfg.IDOfType("anthropic")
	if doc := docOf(t, d, cfg, anth); !slices.Equal(doc.Auths, []account.Auth{"oauth", "apikey"}) || !slices.Equal(doc.SupportedAuths, doc.Auths) {
		t.Fatalf("默认：%v %v", doc.Auths, doc.SupportedAuths)
	}
	only := []string{"apikey"}
	if err := d.Update(ctx, "boss", anth, admin.PluginChange{Auths: &only}); err != nil {
		t.Fatal(err)
	}
	if doc := docOf(t, d, cfg, anth); !slices.Equal(doc.Auths, []account.Auth{"apikey"}) || len(doc.SupportedAuths) != 2 {
		t.Fatalf("只勾 API Key：%v %v", doc.Auths, doc.SupportedAuths)
	}
	b, _ := os.ReadFile(filepath.Join(d.root(), "state.json"))
	if !strings.Contains(string(b), `"auths": [`) {
		t.Fatalf("state.json 没记认证方式：%s", b)
	}
	all := []string{"apikey", "oauth"}
	if err := d.Update(ctx, "boss", anth, admin.PluginChange{Auths: &all}); err != nil {
		t.Fatal(err)
	}
	stateMu.Lock()
	st, _ := readState(d.root())
	stateMu.Unlock()
	if s := st.Plugins[anth]; s.Auths != nil {
		t.Fatalf("勾回全部要记 nil：%+v", s)
	}
	cx := cfg.IDOfType("openai")
	for what, ch := range map[string]*[]string{"没勾": {}, "没实现": {"apikey"}, "不认识": {"cookie"}} {
		if err := d.Update(ctx, "boss", cx, admin.PluginChange{Auths: ch}); status(err) != http.StatusBadRequest {
			t.Errorf("%s：要 400，得 %v", what, err)
		}
	}
	dup := []string{"apikey", "apikey"}
	if err := d.Update(ctx, "boss", anth, admin.PluginChange{Auths: &dup}); status(err) != http.StatusBadRequest {
		t.Errorf("重复：要 400，得 %v", err)
	}
}

// 改元数据不合规矩的回 400，没有的插件回 404。
func TestPluginUpdateMetaRejects(t *testing.T) {
	d, cfg := metaEnv(t)
	ctx := context.Background()
	anth := cfg.IDOfType("anthropic")
	name, empty := "x", ""
	long := strings.Repeat("长", maxPluginNote+1)
	for what, ch := range map[string]admin.PluginChange{
		"没选平台":  {Platforms: &[]string{}},
		"没有的平台": {Platforms: &[]string{"nope"}},
		"平台重复":  {Platforms: &[]string{"kimi", "kimi"}},
		"描述太长":  {Note: &long},
		"名称空":   {Name: &empty},
	} {
		if err := d.Update(ctx, "boss", anth, ch); status(err) != http.StatusBadRequest {
			t.Errorf("%s：要 400，得 %v", what, err)
		}
	}
	if err := d.Update(ctx, "boss", "p_ffffff", admin.PluginChange{Name: &name}); status(err) != http.StatusNotFound {
		t.Errorf("没有的插件要 404：%v", err)
	}
}

// 一个平台多个插件：Anthropic 插件也适用 DeepSeek 以后，两个插件都能建 DeepSeek 账号；只写平台不写插件时报错要写插件；
// 默认地址归插件（v5-deepseek）：Anthropic 插件的 DeepSeek 账号没写地址时用 Anthropic 插件的地址。DeepSeek 插件改成只适用 Kimi 以后
// 它就不能再建 DeepSeek 账号，只写平台时自动用 Anthropic 插件。
func TestPlatformSeveralPlugins(t *testing.T) {
	d, cfg := metaEnv(t)
	ctx := context.Background()
	anth, dsID := cfg.IDOfType("anthropic"), cfg.IDOfType("deepseek")
	ds := func(plugin string) account.Account {
		return account.Account{ID: "ds01", Plugin: plugin, Auth: account.AuthAPIKey, Platform: "deepseek", Format: "claude"}
	}
	if err := checkPlatform(cfg, plugins["anthropic"], ds(anth)); err == nil {
		t.Fatal("没改适用平台时 Anthropic 插件不该能建 DeepSeek 账号")
	}
	pfs := []string{"anthropic", "deepseek"}
	if err := d.Update(ctx, "boss", anth, admin.PluginChange{Platforms: &pfs}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{anth, dsID} {
		if ps := checkFields(cfg, resolved(cfg, ds(id))); len(ps) != 0 {
			t.Errorf("插件 %s 建 DeepSeek 账号：%v", id, ps)
		}
	}
	if got := resolved(cfg, ds(anth)).BaseURL; got != "https://api.anthropic.com" {
		t.Errorf("Anthropic 插件的 DeepSeek 账号的地址：%q", got)
	}
	a := store.Account{ID: "ds02", Platform: "deepseek"}
	if err := fillPlatform(cfg, &a); err == nil || !strings.Contains(err.Error(), "有几个插件") {
		t.Fatalf("平台有两个插件、没写插件：%v", err)
	}
	keep := []string{"kimi"}
	if err := d.Update(ctx, "boss", dsID, admin.PluginChange{Platforms: &keep}); err != nil {
		t.Fatal(err)
	}
	if ps := checkFields(cfg, resolved(cfg, ds(dsID))); len(ps) == 0 || ps[0].Field != "platform" {
		t.Errorf("DeepSeek 插件去掉 DeepSeek 以后还能建 DeepSeek 账号：%v", ps)
	}
	a = store.Account{ID: "ds02", Platform: "deepseek"}
	if err := fillPlatform(cfg, &a); err != nil || a.Plugin != anth {
		t.Fatalf("只有 Anthropic 插件适用 DeepSeek：%v %+v", err, a)
	}
	// 平台目录不跟着适用平台变：平台目录是预置的。
	if !slices.ContainsFunc(platformDocs(), func(p admin.PlatformDoc) bool { return p.Name == "deepseek" }) {
		t.Fatal("平台目录里没有 DeepSeek")
	}
}

// 描述默认空（11-27 用户定）：state.json 里等于旧的声明说明的描述，读的时候清空、写回；用户自己写的留着。
func TestClearOldNotes(t *testing.T) {
	root := t.TempDir()
	st := `{"plugins":{"p_000001":{"type":"anthropic","name":"Anthropic","note":"Claude 账号授权或 API Key","version":"preset"},` +
		`"p_000002":{"type":"openai","name":"OpenAI","note":"主力号","version":"preset"}}}`
	if err := os.WriteFile(filepath.Join(root, "state.json"), []byte(st), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := readState(root)
	if err != nil {
		t.Fatal(err)
	}
	if got.Plugins["p_000001"].Note != "" || got.Plugins["p_000002"].Note != "主力号" {
		t.Fatalf("读出：%q %q", got.Plugins["p_000001"].Note, got.Plugins["p_000002"].Note)
	}
	b, _ := os.ReadFile(filepath.Join(root, "state.json"))
	if strings.Contains(string(b), "Claude 账号授权") || !strings.Contains(string(b), "主力号") {
		t.Errorf("没写回：%s", b)
	}
}
