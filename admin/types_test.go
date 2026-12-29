package admin

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"

	"rosetta/catalog"
	"rosetta/sdk/cred"
)

const unitYAML = `# 开头的注释
listen: 127.0.0.1:0

platforms:
  p1:
    base_url: https://old.example.invalid # 地址
    client_version: "1.2.3"
clients:
  c1:
    paths: ["POST /v1/messages"]
`

// 摘要：平台在前、客户端在后；账号数含停用的；版本取设置的；新模型是清单里有、目录里没有的；没有目录的是 null。
func TestTypesList(t *testing.T) {
	u := newUnit(t, unitYAML, nil)
	var b typesBody
	raw := u.do(http.MethodGet, "/api/types", "", http.StatusOK, &b)
	var got []string
	for _, x := range b.Types {
		got = append(got, fmt.Sprintf("%s %s %v v=%s a=%d m=%d new=%#v", x.Kind, x.Name, x.Converters, x.ClientVersion, x.Accounts, x.Models, x.NewModels))
	}
	want := "platform p1 [p1-claude] v=1.2.3 a=2 m=2 new=[]string{\"m-new\"}\n" +
		"platform p2 [p2-chat] v= a=0 m=0 new=[]string(nil)\n" +
		"client c1 [c1] v= a=0 m=0 new=[]string(nil)"
	if strings.Join(got, "\n") != want {
		t.Fatalf("类型：\n%s\n要\n%s", strings.Join(got, "\n"), want)
	}
	for _, s := range []string{`"auths":null`, `"paths":null`, `"formats":null`, `"base_urls":null`, "test-key"} {
		if strings.Contains(raw, s) {
			t.Errorf("正文里不该有 %s：%s", s, raw)
		}
	}
}

// 详情：平台有宿主的键，客户端没有；设置带当前值；没有的种类、名字回 404（平台名不能当客户端查）。
func TestTypeDetail(t *testing.T) {
	u := newUnit(t, unitYAML, nil)
	var d typeDetail
	u.do(http.MethodGet, "/api/types/platform/p1", "", http.StatusOK, &d)
	v, _ := d.Settings.Value.(map[string]any)
	if d.Type.Name != "p1" || len(d.Converters) != 1 || !strings.Contains(string(d.HostSchema), "base_url") ||
		v["client_version"] != "1.2.3" || v["base_url"] != "https://old.example.invalid" || d.Settings.Base == "" {
		t.Fatalf("平台详情：%+v", d)
	}
	d = typeDetail{}
	u.do(http.MethodGet, "/api/types/client/c1", "", http.StatusOK, &d)
	if len(d.Converters) != 1 || d.Converters[0].Client != "c1" || strings.Contains(string(d.HostSchema), "base_url") {
		t.Fatalf("客户端详情：%+v", d)
	}
	d = typeDetail{}
	u.do(http.MethodGet, "/api/types/platform/p2", "", http.StatusOK, &d)
	if d.Settings.Value != nil {
		t.Fatalf("没写设置的要是 null：%v", d.Settings.Value)
	}
	for _, p := range []string{"platform/nope", "client/p1", "nope/p1"} {
		u.do(http.MethodGet, "/api/types/"+p, "", http.StatusNotFound, nil)
		u.do(http.MethodPut, "/api/types/"+p+"/settings", `{"settings":{},"base":""}`, http.StatusNotFound, nil)
	}
}

// 改设置：不确认只给差异不写；确认才写、别处和注释不动；base 旧了回 409；写不对回 400；null 删掉这一段。
func TestTypeSettings(t *testing.T) {
	u := newUnit(t, unitYAML, nil)
	const path = "/api/types/platform/p1/settings"
	base := func() string {
		var d typeDetail
		u.do(http.MethodGet, "/api/types/platform/p1", "", http.StatusOK, &d)
		return d.Settings.Base
	}
	file := func() string {
		b, err := os.ReadFile(u.file)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	put := func(settings, base string, confirm bool, want int) settingsResult {
		t.Helper()
		var r settingsResult
		b, _ := json.Marshal(map[string]any{"settings": json.RawMessage(settings), "base": base, "confirm": confirm})
		u.do(http.MethodPut, path, string(b), want, &r)
		return r
	}
	old := base()
	next := `{"base_url":"https://new.example.invalid","client_version":"1.2.3"}`
	if r := put(next, old, false, http.StatusOK); r.Written || !strings.Contains(r.Diff, "+    base_url: https://new.example.invalid") || file() != unitYAML {
		t.Fatalf("预览：%+v", r)
	}
	r := put(next, old, true, http.StatusOK)
	if !r.Written || r.Base == old || r.Base != base() || file() != strings.Replace(unitYAML, "old.example", "new.example", 1) {
		t.Fatalf("保存：%+v\n%s", r, file())
	}
	put(next, old, true, http.StatusConflict)
	put(`{"count_tokens":"nope"}`, r.Base, true, http.StatusBadRequest)
	put(`[1]`, r.Base, true, http.StatusBadRequest)
	if r = put(`null`, r.Base, true, http.StatusOK); !r.Written || strings.Contains(file(), "platforms") || !strings.Contains(file(), "c1:") {
		t.Fatalf("删掉设置：%+v\n%s", r, file())
	}
}

// 去掉的旧接口都回 404。
func TestRemovedRoutes(t *testing.T) {
	u := newUnit(t, unitYAML, nil)
	for _, p := range []string{"/api/converters", "/api/plugins", "/api/plugins/log", "/api/plugins/p1", "/api/compile", "/api/client-updates", "/api/platforms", "/api/harnesses"} {
		u.do(http.MethodGet, p, "", http.StatusNotFound, nil)
	}
}

// 新模型：清单里有、模型目录（x-catalog 的映射，默认值加设置）里没有的，按名字排，不重复；隐藏的不算。没有模型目录是 nil。
func TestNewModels(t *testing.T) {
	schema := json.RawMessage(`{"type":"object","properties":{"agy":{"type":"object","properties":{"models":{"type":"object","x-catalog":true}}},
		"model_map":{"type":"object"}}}`)
	defaults := json.RawMessage(`{"agy":{"models":{"m-old":{"name":"Old"}}},"model_map":{"x":"m-mapped"}}`)
	convs := []Converter{{Name: "c", Schema: schema, Defaults: defaults}}
	settings := map[string]any{"agy": map[string]any{"models": map[string]any{"m-added": map[string]any{}}}}
	accts := []catalog.AccountReport{
		{Models: []cred.ModelEntry{{Slug: "m-old"}, {Slug: "m-new2"}, {Slug: "m-hidden", Visibility: "hide"}}},
		{Models: []cred.ModelEntry{{Slug: "m-added"}, {Slug: "m-new1"}, {Slug: "m-new2"}, {Slug: "m-mapped"}}},
	}
	if got := strings.Join(newModels(convs, settings, accts), ","); got != "m-mapped,m-new1,m-new2" {
		t.Fatalf("新模型：%q", got)
	}
	plain := []Converter{{Name: "c", Schema: json.RawMessage(`{"type":"object","properties":{"model_map":{"type":"object"}}}`), Defaults: json.RawMessage(`{}`)}}
	if got := newModels(plain, nil, accts); got != nil {
		t.Fatalf("没有模型目录的不比：%v", got)
	}
}
