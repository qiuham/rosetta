package admin_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"rosetta/testsupport/pluginids"
)

// compileConf 开后台编译，源码目录是本仓库（测试里不是主进程起的工作进程，不会真编）。插件目录用默认的 <配置目录>/plugins。
func compileConf(t *testing.T) string {
	t.Helper()
	src, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	return "\n# 限制的注释\nlimits:\n  max_attempts: 4   # 行尾注释\n\ncompile:\n  enabled: true\n  source: " + src + "\n"
}

// pluginTgz 是一个合规矩的上传插件（tar.gz）。extra 里的文件另加进去。
func pluginTgz(t *testing.T, extra map[string]string) []byte {
	t.Helper()
	files := map[string]string{
		"conv.go": `package kimi

import "rosetta/sdk/llm/reg"

var KimiPlugin = reg.Plugin{Name: "kimi", Title: "Kimi", Note: "填 Kimi 的 API key", Platforms: []reg.Platform{{Name: "p", Title: "P", Color: "#000000"}}}

var Kimi = reg.Def[Options]{Name: "kimi-chat", Converter: Converter{}, Defaults: Defaults, Plugin: "kimi", Executor: "deepseek",
	Auth: reg.APIKey, BaseURL: "https://api.moonshot.invalid"}
`,
	}
	for k, v := range extra {
		files[k] = v
	}
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, body := range files {
		_ = tw.WriteHeader(&tar.Header{Name: "kimi/" + name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg})
		_, _ = tw.Write([]byte(body))
	}
	_ = tw.Close()
	_ = gz.Close()
	return buf.Bytes()
}

// upload 用 multipart 传文件（字段 file，另加 fields）。
func (e *env) upload(path string, data []byte, fields map[string]string) (int, string) {
	e.t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	for k, v := range fields {
		_ = mw.WriteField(k, v)
	}
	w, _ := mw.CreateFormFile("file", "x.tar.gz")
	_, _ = w.Write(data)
	_ = mw.Close()
	res, b := e.send(http.MethodPost, path, e.admin, body.String(), map[string]string{"Content-Type": mw.FormDataContentType()})
	return res.StatusCode, b
}

type pluginsResp struct {
	Plugins []struct {
		Name string `json:"name"`
	} `json:"plugins"`
	States []struct {
		ID, Name, Status, Version string
	} `json:"states"`
	InUse map[string][]string `json:"in_use"`
}

// state 是名称为 name 的插件的状态（网页上不分随程序带的、上传的：正文里没有来源）。
func (r pluginsResp) state(name string) string {
	for _, s := range r.States {
		if s.Name == name {
			return s.Status
		}
	}
	return ""
}

// fields 把几个值用空格连起来（fmt.Sprint 在两个字符串之间不加空格）。
func fields(a ...any) string { return strings.TrimSpace(fmt.Sprintln(a...)) }

// pluginEnv 是开了后台编译（源码目录是本仓库）的环境，boss 已登录。
func pluginEnv(t *testing.T) *env {
	t.Helper()
	e := newEnvConf(t, nil, true, compileConf(t))
	e.admin = e.login("boss", adminPassword)
	return e
}

// 卸载：有号在用、写了插件设置回 409 并列出号名；没号用的（随程序带的 google）能卸，再安装又回来；没卸载的安装回 409。
func TestPluginRemove(t *testing.T) {
	e := pluginEnv(t)
	var pr pluginsResp
	e.get("/admin/api/plugins", &pr)
	for _, n := range []string{"Anthropic", "OpenAI", "Google", "DeepSeek"} {
		if got := pr.state(n); got != "active" {
			t.Errorf("%s：%s", n, got)
		}
	}
	if strings.Join(pr.InUse[pluginids.OpenAI], ",") != "cx01,cx02" {
		t.Fatalf("在用：%v", pr.InUse)
	}
	code, b := e.do(http.MethodDelete, "/admin/api/plugins/p_a00002", e.admin, "")
	var cf struct {
		Error    string   `json:"error"`
		Accounts []string `json:"accounts"`
		Settings bool     `json:"settings"`
	}
	_ = json.Unmarshal([]byte(b), &cf)
	if code != http.StatusConflict || strings.Join(cf.Accounts, ",") != "cx01,cx02" || !cf.Settings || !strings.Contains(cf.Error, "请先删除或停用这些账号：cx01、cx02") {
		t.Fatalf("卸载在用的插件：%d %s", code, b)
	}
	if code, b := e.do(http.MethodDelete, "/admin/api/plugins/p_a00003", e.admin, ""); code != http.StatusAccepted {
		t.Fatalf("卸载 google：%d %s", code, b)
	}
	e.get("/admin/api/plugins", &pr)
	if got := pr.state("Google"); got != "removing" {
		t.Fatalf("卸载后（程序还没换）：%s", got)
	}
	if code, b := e.do(http.MethodPost, "/admin/api/plugins/p_a00003/install", e.admin, ""); code != http.StatusAccepted {
		t.Fatalf("安装：%d %s", code, b)
	}
	e.get("/admin/api/plugins", &pr)
	if got := pr.state("Google"); got != "active" {
		t.Fatalf("安装以后：%s", got)
	}
	if code, b := e.do(http.MethodPost, "/admin/api/plugins/p_a00003/install", e.admin, ""); code != http.StatusConflict {
		t.Fatalf("没卸载的装回：%d %s", code, b)
	}
}

// 上传：好包回 202，列表里是“上传、等编译”；带 go.mod、导入不在白名单回 400。操作日志记谁、哪个插件。
func TestPluginUploadAPI(t *testing.T) {
	e := pluginEnv(t)
	if code, b := e.upload("/admin/api/plugins", pluginTgz(t, map[string]string{"go.mod": "module kimi\n"}), nil); code != http.StatusBadRequest ||
		!strings.Contains(b, "go.mod") {
		t.Fatalf("带 go.mod：%d %s", code, b)
	}
	if code, b := e.upload("/admin/api/plugins", pluginTgz(t, nil), nil); code != http.StatusAccepted || !regexp.MustCompile(`"plugin":"p_[0-9a-f]{6}"`).MatchString(b) {
		t.Fatalf("上传好包：%d %s", code, b)
	}
	var pr pluginsResp
	e.get("/admin/api/plugins", &pr)
	if got := pr.state("Kimi"); got != "pending" {
		t.Fatalf("上传后：%s", got)
	}
	if code, b := e.upload("/admin/api/plugins", pluginTgz(t, map[string]string{"x.go": "package kimi\n\nimport \"net/http\"\n"}), nil); code != http.StatusBadRequest || !strings.Contains(b, "net/http") {
		t.Fatalf("导入不在白名单：%d %s", code, b)
	}
	var log struct {
		Entries []struct {
			By, Action, Plugin string
			OK                 bool
		} `json:"entries"`
	}
	e.get("/admin/api/plugins/log", &log)
	kimi := ""
	for _, s := range pr.States {
		if s.Name == "Kimi" {
			kimi = s.ID
		}
	}
	if len(log.Entries) != 3 || fields(log.Entries[0].OK, log.Entries[1]) != "false {boss upload "+kimi+" true}" {
		t.Fatalf("操作日志：%+v", log.Entries)
	}
	var d struct {
		Plugin *json.RawMessage `json:"plugin"`
		State  *struct{ Status string }
	}
	e.get("/admin/api/plugins/"+kimi, &d) // 等编译的插件（程序里还没有）也能看详情
	if d.Plugin != nil || fmt.Sprint(d.State) != "&{pending}" {
		t.Fatalf("kimi 详情：%+v", d)
	}
}

// 替换：同类型的插件已装（预置的 openai）回 409 和 {exists: 插件编号, title: 名称}，带 replace=true 再传就替换。
func TestPluginReplaceAPI(t *testing.T) {
	e := pluginEnv(t)
	openai := `package kimi

import "rosetta/sdk/llm/reg"

var OpenAIPlugin = reg.Plugin{Name: "openai", Title: "OpenAI 改", Note: "x", Platforms: []reg.Platform{{Name: "p", Title: "P", Color: "#000000"}}}

var Up = reg.Def[Options]{Name: "codex", Converter: Converter{}, Defaults: Defaults, Plugin: "openai", Executor: "openai",
	Auth: reg.OAuth, BaseURL: "https://chatgpt.invalid"}
`
	code, b := e.upload("/admin/api/plugins", pluginTgz(t, map[string]string{"conv.go": openai}), nil)
	var ex struct{ Exists, Title string }
	_ = json.Unmarshal([]byte(b), &ex)
	if code != http.StatusConflict || ex.Exists != pluginids.OpenAI || ex.Title != "OpenAI" {
		t.Fatalf("同名没说替换：%d %s", code, b)
	}
	if code, b := e.upload("/admin/api/plugins", pluginTgz(t, map[string]string{"conv.go": openai}), map[string]string{"replace": "true"}); code != http.StatusAccepted {
		t.Fatalf("说替换：%d %s", code, b)
	}
}

// 详情：预置的有转换器、几个号在用、插件设置；插件类型、旧名、没有的插件都 404（接口只认插件编号）。
func TestPluginDetail(t *testing.T) {
	e := pluginEnv(t)
	var d struct {
		Plugin     *json.RawMessage `json:"plugin"`
		Converters []struct{ Name string }
		Accounts   int `json:"accounts"`
		Settings   struct {
			Value map[string]any `json:"value"`
		}
	}
	e.get("/admin/api/plugins/p_a00002", &d)
	if d.Plugin == nil || len(d.Converters) != 1 || d.Accounts != 2 || d.Settings.Value["models"] == nil {
		t.Fatalf("openai 详情：%+v", d)
	}
	for _, n := range []string{"codex", "openai"} {
		if code, b := e.do(http.MethodGet, "/admin/api/plugins/"+n, e.admin, ""); code != http.StatusNotFound {
			t.Fatalf("%s：%d %s", n, code, b)
		}
	}
	if code, _ := e.do(http.MethodGet, "/admin/api/plugins/nope", e.admin, ""); code != http.StatusNotFound {
		t.Fatalf("没有的插件：%d", code)
	}
}

// settingsEnv 是改插件设置的测试环境：读文件、读详情、发 PUT。
type settingsEnv struct {
	*env
	file string
}

func (e settingsEnv) read() string {
	e.t.Helper()
	b, err := os.ReadFile(e.file)
	if err != nil {
		e.t.Fatal(err)
	}
	return string(b)
}

// codex 返回 codex 的插件设置（一份可改的副本）和文件的 sha256。
func (e settingsEnv) codex() (map[string]any, string) {
	var d struct {
		Settings struct {
			Value map[string]any `json:"value"`
			Base  string         `json:"base"`
		}
	}
	e.get("/admin/api/plugins/p_a00002", &d)
	return d.Settings.Value, d.Settings.Base
}

func (e settingsEnv) put(body map[string]any) (int, map[string]any) {
	e.t.Helper()
	b, _ := json.Marshal(body)
	code, res := e.do(http.MethodPut, "/admin/api/plugins/p_a00002/settings", e.admin, string(b))
	var out map[string]any
	_ = json.Unmarshal([]byte(res), &out)
	return code, out
}

func newSettingsEnv(t *testing.T) settingsEnv {
	e := pluginEnv(t)
	return settingsEnv{env: e, file: filepath.Join(e.dir, "rosetta.yaml")}
}

// 插件设置保存：检查不过不写（400）；不确认只给差异不写；确认后写、马上生效；注释留着；文件被别人改过回 409。
func TestPluginSettingsSave(t *testing.T) {
	e := newSettingsEnv(t)
	orig := e.read()
	v, base := e.codex()
	v["transprot"] = "http"
	if code, out := e.put(map[string]any{"settings": v, "base": base, "confirm": true}); code != http.StatusBadRequest || !strings.Contains(fmt.Sprint(out["error"]), "transprot") {
		t.Fatalf("写错的键：%d %v", code, out)
	}
	if e.read() != orig {
		t.Fatal("检查没过也写了文件")
	}
	delete(v, "transprot")
	v["models"] = []any{"gpt-*", "o9-*"}
	code, out := e.put(map[string]any{"settings": v, "base": base})
	if code != http.StatusOK || out["written"] != false || !strings.Contains(fmt.Sprint(out["diff"]), "o9-*") || e.read() != orig {
		t.Fatalf("预览（不该写）：%d %v", code, out)
	}
	if code, out := e.put(map[string]any{"settings": v, "base": base, "confirm": true}); code != http.StatusOK || out["written"] != true {
		t.Fatalf("确认写：%d %v", code, out)
	}
	for _, s := range []string{"# 限制的注释", "max_attempts: 4   # 行尾注释", "o9-*"} {
		if !strings.Contains(e.read(), s) {
			t.Errorf("写后的文件里没有 %q：\n%s", s, e.read())
		}
	}
	if now, _ := e.codex(); len(now["models"].([]any)) != 2 {
		t.Fatalf("写后没马上生效：%v", now)
	}
	if code, _ := e.put(map[string]any{"settings": v, "base": base, "confirm": true}); code != http.StatusConflict {
		t.Fatalf("拿旧的 base 写要 409：%d", code)
	}
}

// 保存插件设置不再存 .history 备份。
func TestPluginSettingsNoHistory(t *testing.T) {
	e := newSettingsEnv(t)
	v, base := e.codex()
	v["models"] = []string{"gpt-*", "o1-*"}
	if code, out := e.put(map[string]any{"settings": v, "base": base, "confirm": true}); code != http.StatusOK || out["written"] != true {
		t.Fatalf("写设置：%d %v\n%s", code, out, e.read())
	}
	if _, err := os.Stat(filepath.Join(e.dir, ".history")); err == nil {
		t.Fatal("不该再存 .history 备份")
	}
}

// 改元数据（PATCH，用户 11-27 定）：名称、描述、适用平台只改插件目录，插件列表、详情马上显示新的；号、rosetta.yaml 都不动；
// 名称空、太长、和别的插件重名、平台不在平台目录、插件不存在都拒绝；去掉的平台有账号在用回 409。平台目录（GET /platforms）不跟着变。
func TestPluginPatch(t *testing.T) {
	e := pluginEnv(t)
	yamlBefore, err := os.ReadFile(filepath.Join(e.dir, "rosetta.yaml"))
	must(t, err)
	path := "/admin/api/plugins/" + pluginids.OpenAI
	code, b := e.do(http.MethodPatch, path, e.admin, `{"name":"  我的 ChatGPT  ","note":"ChatGPT 账号","platforms":["openai","deepseek"]}`)
	if code != http.StatusOK || !strings.Contains(b, `"name":"我的 ChatGPT"`) || !strings.Contains(b, `"note":"ChatGPT 账号"`) {
		t.Fatalf("改元数据：%d %s", code, b)
	}
	var pr struct {
		pluginsResp
		Plugins []struct {
			ID, Name, Note string
			Platforms      []struct{ Name string }
		} `json:"plugins"`
		Platforms []struct{ Name string } `json:"platforms"`
	}
	e.get("/admin/api/plugins", &pr)
	p := pr.Plugins[1]
	if fields(p.ID, p.Name, p.Note, len(p.Platforms)) != pluginids.OpenAI+" 我的 ChatGPT ChatGPT 账号 2" || p.Platforms[1].Name != "deepseek" ||
		pr.state("我的 ChatGPT") != "active" {
		t.Fatalf("列表：%+v", pr)
	}
	var d struct {
		Plugin struct{ ID, Name, Note string }
		State  struct{ ID, Name, Note string }
	}
	e.get(path, &d)
	if fields(d.Plugin.Name, d.Plugin.Note, d.State.Name, d.State.Note) != "我的 ChatGPT ChatGPT 账号 我的 ChatGPT ChatGPT 账号" {
		t.Fatalf("详情：%+v", d)
	}
	var cat struct{ Platforms []struct{ Name string } }
	e.get("/admin/api/platforms", &cat)
	if len(cat.Platforms) != 8 || len(pr.Platforms) != 8 || cat.Platforms[3].Name != "deepseek" {
		t.Fatalf("平台目录：%+v", cat)
	}
	yamlAfter, err := os.ReadFile(filepath.Join(e.dir, "rosetta.yaml"))
	must(t, err)
	if string(yamlAfter) != string(yamlBefore) {
		t.Fatalf("改元数据不该动 rosetta.yaml：\n%s\n%s", yamlBefore, yamlAfter)
	}
	// 去掉 OpenAI 平台：cx01、cx02 在用，409 并列出号名。
	code, b = e.do(http.MethodPatch, path, e.admin, `{"platforms":["deepseek"]}`)
	if code != http.StatusConflict || !strings.Contains(b, "cx01、cx02") {
		t.Fatalf("去掉在用的平台：%d %s", code, b)
	}
}

// 改元数据不合规矩：名称空、太长、重名、平台不在目录、正文不是 JSON；按插件类型改是 404。
func TestPluginPatchRejects(t *testing.T) {
	e := pluginEnv(t)
	path := "/admin/api/plugins/" + pluginids.OpenAI
	if code, b := e.do(http.MethodPatch, path, e.admin, `{"name":"我的 ChatGPT"}`); code != http.StatusOK {
		t.Fatalf("改名：%d %s", code, b)
	}
	for body, want := range map[string]int{`{"name":""}`: 400, `{"name":"   "}`: 400, `{"name":"` + strings.Repeat("长", 33) + `"}`: 400,
		`{"name":"anthropic"}`: 409, `{"name":"我的 ChatGPT"}`: 200, `{"platforms":[]}`: 400, `{"platforms":["openai","nope"]}`: 400,
		`{"note":""}`: 200, `x`: 400} {
		if code, b := e.do(http.MethodPatch, path, e.admin, body); code != want {
			t.Errorf("%s：%d %s，要 %d", body, code, b, want)
		}
	}
	if code, _ := e.do(http.MethodPatch, "/admin/api/plugins/openai", e.admin, `{"name":"x"}`); code != http.StatusNotFound {
		t.Errorf("按插件类型改要 404：%d", code)
	}
}
