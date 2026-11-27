package admin_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"rosetta/testsupport/pluginids"
)

// fakeReleases 是假的发布渠道（合成的回复）：/npm/claude 回 Claude Code 的 latest，/gh/releases/latest 回 Codex 的正式版，
// 别的回 404（agy 查不到）。记下每个请求的路径和有没有带令牌。
type fakeReleases struct {
	mu    sync.Mutex
	paths []string
	auth  bool
	srv   *httptest.Server
}

func newFakeReleases(t *testing.T) *fakeReleases {
	f := &fakeReleases{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.paths = append(f.paths, r.URL.Path)
		f.auth = f.auth || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != ""
		f.mu.Unlock()
		switch r.URL.Path {
		case "/npm/claude":
			_, _ = w.Write([]byte(`{"name":"@anthropic-ai/claude-code","version":"2.1.999"}`))
		case "/gh/releases/latest":
			_, _ = w.Write([]byte(`{"tag_name":"rust-v0.999.0","draft":false,"prerelease":false}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

// 检查更新（v5-detail，用户 11-27 定：框架统一查）：client_updates 写着去哪查；POST 检查只查表里的假地址、不带令牌，
// 结果存进 .official-check.json，插件列表的状态带上最新版（Anthropic 的 Claude Code、OpenAI 的 Codex）；查不到的（agy）写原因。
// GET 回写了的表、默认的表、一行的 Schema；PUT 改表写回 rosetta.yaml，写成 null 删掉这个键（用默认的表）；写错的回 400。
func TestCheckUpdates(t *testing.T) {
	f := newFakeReleases(t)
	conf := fmt.Sprintf("client_updates:\n  - {client: Claude Code, kind: json, url: %q}\n"+
		"  - {client: Codex, kind: github, url: %q, prefix: rust-v}\n  - {client: agy, kind: json, url: %q}\n",
		f.srv.URL+"/npm/claude", f.srv.URL+"/gh/releases", f.srv.URL+"/agy/manifest.json")
	e := newEnvConf(t, nil, true, conf)
	e.admin = e.login("boss", adminPassword)
	var got sourcesDoc
	e.get("/admin/api/client-updates", &got)
	if len(got.Value) != 3 || got.Value[1]["prefix"] != "rust-v" || len(got.Defaults) != 3 || got.Schema["type"] != "array" || got.Base == "" || got.CheckedAt != "" {
		t.Fatalf("GET 表：%+v", got)
	}
	if _, err := os.Stat(filepath.Join(e.dir, ".official-check.json")); err == nil {
		t.Fatal("没点检查更新前不该查")
	}
	checkOnce(t, e, f)
	e.get("/admin/api/client-updates", &got)
	if got.CheckedAt == "" {
		t.Fatal("查过以后要有查的时刻")
	}
	editSources(t, e, f, got.Base)
}

type sourcesDoc struct {
	Value     []map[string]string `json:"value"`
	Defaults  []map[string]string `json:"defaults"`
	Schema    map[string]any      `json:"schema"`
	Base      string              `json:"base"`
	CheckedAt string              `json:"checked_at"`
}

// checkOnce 点一次检查更新：只查表里的假地址、不带令牌；插件状态带上最新版。
func checkOnce(t *testing.T, e *env, f *fakeReleases) {
	code, b := e.do(http.MethodPost, "/admin/api/client-updates/check", e.admin, "")
	if code != http.StatusOK {
		t.Fatalf("检查更新：%d %s", code, b)
	}
	var res struct {
		Rows []struct{ Client, Ours, Latest, Error string } `json:"rows"`
	}
	must(t, json.Unmarshal([]byte(b), &res))
	if len(res.Rows) != 3 || res.Rows[0].Latest != "2.1.999" || res.Rows[0].Ours == "" || res.Rows[1].Latest != "0.999.0" ||
		res.Rows[2].Latest != "" || !strings.Contains(res.Rows[2].Error, "404") {
		t.Fatalf("检查结果：%s", b)
	}
	f.mu.Lock()
	paths, auth := strings.Join(f.paths, ","), f.auth
	f.mu.Unlock()
	if paths != "/npm/claude,/gh/releases/latest,/agy/manifest.json" || auth {
		t.Fatalf("只该按表查假地址、不带令牌：%s 带令牌 %v", paths, auth)
	}
	var list struct {
		States []struct{ ID, Client, ClientVersion, Latest string } `json:"states"`
	}
	e.get("/admin/api/plugins", &list)
	latest := map[string]string{}
	for _, s := range list.States {
		latest[s.ID] = s.Client + " " + s.Latest
	}
	if latest[pluginids.Anthropic] != "Claude Code 2.1.999" || latest[pluginids.OpenAI] != "Codex 0.999.0" || latest[pluginids.Google] != "agy " {
		t.Fatalf("插件卡片的最新版：%v", latest)
	}
}

// editSources 改表、写错、删掉表。
func editSources(t *testing.T, e *env, f *fakeReleases, base string) {
	var got sourcesDoc
	body := fmt.Sprintf(`{"value":[{"client":"Claude Code","kind":"json","url":%q}],"base":%q}`, f.srv.URL+"/npm/claude", base)
	if code, b := e.do(http.MethodPut, "/admin/api/client-updates", e.admin, body); code != http.StatusOK {
		t.Fatalf("改表：%d %s", code, b)
	}
	text, _ := os.ReadFile(filepath.Join(e.dir, "rosetta.yaml"))
	if strings.Contains(string(text), "/agy/") || !strings.Contains(string(text), "client_updates:") {
		t.Fatalf("改表没写回：\n%s", text)
	}
	// 反例：方式写错、文件被别人改过。
	e.get("/admin/api/client-updates", &got)
	if code, b := e.do(http.MethodPut, "/admin/api/client-updates", e.admin, fmt.Sprintf(`{"value":[{"client":"X","kind":"npm","url":"https://x"}],"base":%q}`, got.Base)); code != http.StatusBadRequest || !strings.Contains(b, "方式") {
		t.Fatalf("方式写错要 400：%d %s", code, b)
	}
	if code, _ := e.do(http.MethodPut, "/admin/api/client-updates", e.admin, `{"value":null,"base":"old"}`); code != http.StatusConflict {
		t.Fatalf("文件改过要 409：%d", code)
	}
	if code, b := e.do(http.MethodPut, "/admin/api/client-updates", e.admin, fmt.Sprintf(`{"value":null,"base":%q}`, got.Base)); code != http.StatusOK {
		t.Fatalf("删掉表：%d %s", code, b)
	}
	text, _ = os.ReadFile(filepath.Join(e.dir, "rosetta.yaml"))
	if strings.Contains(string(text), "client_updates") {
		t.Fatalf("写成 null 要删掉这个键：\n%s", text)
	}
	e.get("/admin/api/client-updates", &got)
	if got.Value != nil {
		t.Fatalf("删掉后 value 是 null：%+v", got.Value)
	}
}
