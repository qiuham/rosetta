package admin

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sync"

	"rosetta/config"
	"rosetta/sdk/opt"
)

// 插件详情（第二级页面）和插件设置编辑（rosetta.yaml 的 plugin_settings.<插件>）。

// pluginDetail 是 GET /api/plugins/{name} 的正文。插件页只管插件这一层：号的东西不在这里（只给几个号在用）。
type pluginDetail struct {
	Plugin     *pluginItem  `json:"plugin"` // 编进本程序的插件（元数据、设置、模型清单）；没编进来（等编译、已卸载）是 null
	State      *PluginState `json:"state"`  // 插件目录里的状态；没有插件管理时是 null
	Converters []Converter  `json:"converters"`
	// HostSchema 是插件设置里宿主的键（地址、令牌地址、数 token）的 JSON Schema（config.HostSettings），网页和转换器的选项画在一起。
	// 客户端插件没有这些键，是空的 Schema。
	HostSchema json.RawMessage `json:"host_schema"`
	Settings   settingsDoc     `json:"settings"`
	Accounts   int             `json:"accounts"` // 几个号在用它（含停用的）
	Compile    any             `json:"compile"`  // 后台编译的状态；没有时 null
}

// settingsDoc 是一个插件的插件设置：值（JSON）、文件的 sha256（保存时带回来，文件改过就拒绝）。
type settingsDoc struct {
	Value any    `json:"value"` // 没写是 null
	Base  string `json:"base"`
}

// emptySchema 是没有键的 JSON Schema。
var emptySchema = json.RawMessage(`{"type":"object","properties":{}}`)

// hostSchema 是 config.HostSettings 的 JSON Schema；default 是没写时的值（数 token 默认本地估，地址默认照插件，网页另填）。
var hostSchema = func() json.RawMessage {
	b, err := opt.Schema(config.HostSettings{CountTokens: config.CountLocal})
	if err != nil {
		panic(err) // 标签写错了，编不进程序
	}
	return b
}()

func (a *Admin) pluginDoc(id string) (*PluginDoc, bool) {
	docs := a.d.Plugins()
	for i := range docs {
		if docs[i].ID == id {
			return &docs[i], true
		}
	}
	return nil, false
}

// compiledIn 是插件 id 编进了本程序：上游插件有插件说明（PluginDoc），客户端插件有客户端转换器的说明。
func (a *Admin) compiledIn(id string) bool {
	if _, ok := a.pluginDoc(id); ok {
		return true
	}
	return slices.ContainsFunc(a.d.Converters, func(c Converter) bool { return c.Plugin == id })
}

// pluginDetailGet 是 GET /api/plugins/{name}。
func (a *Admin) pluginDetailGet(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	body := pluginDetail{Converters: []Converter{}, HostSchema: hostSchema}
	a.fillProgram(&body, name)
	if err := a.fillManage(&body, name); err != nil {
		a.pluginError(w, "读取插件目录", err)
		return
	}
	if body.Plugin == nil && body.State == nil {
		writeError(w, http.StatusNotFound, noPlugin(name))
		return
	}
	if body.State != nil && body.State.Kind == KindClient {
		body.HostSchema = emptySchema // 客户端插件没有地址、数 token 这些宿主的键：设置只有它的转换器的选项
	}
	text, base, err := a.d.Loader.Text()
	if err != nil {
		a.pluginError(w, "读取配置文件", err)
		return
	}
	body.Settings.Base = base
	if body.Settings.Value, _, err = config.SettingsJSON(text, name); err != nil {
		writeError(w, http.StatusConflict, "配置文件有误："+err.Error())
		return
	}
	accts, err := a.d.Store.Accounts(r.Context())
	if err != nil {
		a.storeError(w, "读取账号", err)
		return
	}
	for _, ac := range accts {
		if ac.Plugin == name {
			body.Accounts++
		}
	}
	writeJSON(w, http.StatusOK, body)
}

// fillProgram 填编进本程序的那部分：元数据、模型清单、转换器、编译状态。
func (a *Admin) fillProgram(body *pluginDetail, name string) {
	if doc, ok := a.pluginDoc(name); ok {
		items := a.items(a.d.Catalog.Reports(false), []PluginDoc{*doc})
		body.Plugin = &items[0]
	}
	if a.d.Compile != nil {
		body.Compile = a.d.Compile()
	}
	for _, c := range a.d.Converters {
		if c.Plugin == name {
			body.Converters = append(body.Converters, c)
		}
	}
}

// fillManage 填插件目录的那部分：状态。没有插件管理时不填。
func (a *Admin) fillManage(body *pluginDetail, name string) error {
	m := a.d.Manage
	if m == nil {
		return nil
	}
	sts, err := m.States()
	if err != nil {
		return err
	}
	if i := slices.IndexFunc(sts, func(s PluginState) bool { return s.ID == name }); i >= 0 {
		body.State = &sts[i]
	}
	return nil
}

// settingsBody 是 PUT /api/plugins/{name}/settings 的正文。settings 是表单的 JSON 值（null 表示删掉这个插件的设置）。
// base 是 GET 详情时给的文件 sha256。confirm 为假时只检查、给差异，不写；为真时写。
type settingsBody struct {
	Settings json.RawMessage `json:"settings"`
	Base     string          `json:"base"`
	Confirm  bool            `json:"confirm"`
}

// settingsResult 是保存（或预览）的结果。
type settingsResult struct {
	Diff    string `json:"diff"`    // rosetta.yaml 改前改后的逐行差异（每行前面“ ”“-”“+”）；没改动是空串
	Before  string `json:"before"`  // 改前这一段的 YAML
	After   string `json:"after"`   // 改后这一段的 YAML
	Written bool   `json:"written"` // 写进文件了
	Base    string `json:"base"`    // 写了以后文件的新 sha256
}

// settingsMu 让同一时刻只有一次写 rosetta.yaml。
var settingsMu sync.Mutex

// putSettings 是 PUT /api/plugins/{name}/settings：先跑和热加载同样的检查，不过回 400 不写 → 回改前改后的差异 →
// confirm 为真时写入。文件在网页读到以后又被改过回 409。
func (a *Admin) putSettings(w http.ResponseWriter, r *http.Request) {
	var b settingsBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&b); err != nil {
		writeError(w, http.StatusBadRequest, "正文要是 JSON："+err.Error())
		return
	}
	a.saveSettings(w, r.PathValue("name"), b.Settings, b.Base, b.Confirm)
}

func (a *Admin) saveSettings(w http.ResponseWriter, name string, value []byte, base string, confirm bool) {
	if !a.compiledIn(name) {
		writeError(w, http.StatusNotFound, noPlugin(name))
		return
	}
	settingsMu.Lock()
	defer settingsMu.Unlock()
	text, cur, err := a.d.Loader.Text()
	if err != nil {
		a.pluginError(w, "读取配置文件", err)
		return
	}
	if base != cur {
		writeError(w, http.StatusConflict, config.ErrChanged.Error())
		return
	}
	next, err := config.SetSettings(text, name, value)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := a.d.Loader.Try(next); err != nil {
		writeError(w, http.StatusBadRequest, "保存失败："+err.Error())
		return
	}
	res := settingsResult{Diff: config.TextDiff(string(text), string(next), 3), Base: cur}
	_, res.Before, _ = config.SettingsJSON(text, name)
	_, res.After, _ = config.SettingsJSON(next, name)
	if !confirm || res.Diff == "" {
		writeJSON(w, http.StatusOK, res)
		return
	}
	err = a.d.Loader.Write(next, cur)
	if errors.Is(err, config.ErrChanged) {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "保存失败："+err.Error())
		return
	}
	res.Written = true
	_, res.Base, _ = a.d.Loader.Text()
	writeJSON(w, http.StatusOK, res)
}

// noPlugin 是没有插件 id 时回的文字。
func noPlugin(id string) string {
	return "插件 " + id + " 不存在"
}
