package admin

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"

	"go.yaml.in/yaml/v3"

	"rosetta/account"
	"rosetta/catalog"
	"rosetta/config"
	"rosetta/sdk/opt"
	"rosetta/store"
)

// 接入类型：编进本程序的平台（上游服务商，例 Anthropic）和客户端（例 Claude Code）。
// GET /api/types 是摘要；GET /api/types/{kind}/{name} 是一个类型的选项说明和当前设置；改设置见 settings.go。

// 类型的种类（TypeDoc.Kind，也是接口地址里的 {kind}）。
const (
	KindPlatform = "platform"
	KindClient   = "client"
)

// TypeDoc 是一个平台或客户端的说明，组装根按登记表给（Deps.Types）。例：
// {"kind":"platform","name":"anthropic","title":"Anthropic","auths":["oauth","apikey"],"formats":["claude"],
// "base_urls":{"claude":"https://api.anthropic.com"},"simulates":"Claude Code"}；
// {"kind":"client","name":"codex_cli","title":"Codex","formats":["responses"],"paths":["POST /v1/responses"]}。
type TypeDoc struct {
	Kind     string `json:"kind"`
	Name     string `json:"name"` // 平台名（号、路由目标、配置 platforms 写它）或客户端名（请求记录、配置 clients 写它）
	Title    string `json:"title"`
	Icon     string `json:"icon"`      // SVG 原文；空时网页显示显示名的第一个字
	IconDark string `json:"icon_dark"` // 深色主题用的 SVG；空时用 icon
	Color    string `json:"color"`     // #rrggbb
	// Formats 是协议格式（claude、responses、chat）：平台的上游格式，多于一种时号上要选；客户端只有一种。
	Formats []string `json:"formats"`
	// Auths、BaseURLs、Simulates 只有平台有：收哪些认证方式；格式 → 默认地址，没有的格式号上必填；模拟的官方客户端名，不模拟时为空。
	Auths      []account.Auth    `json:"auths"`
	BaseURLs   map[string]string `json:"base_urls"`
	Simulates  string            `json:"simulates"`
	UsageScope string            `json:"usage_scope,omitempty"` // 多组额度时优先显示哪一组
	Paths      []string          `json:"paths"`                 // 只有客户端有：现在接的地址，例 "POST /v1/responses"
	Presets    []PresetDoc       `json:"presets"`               // 平台的产品/接入入口预设
}

// PresetDoc 是 TypeDoc.Presets 的一项。
type PresetDoc struct {
	ID          string              `json:"id"`
	Title       string              `json:"title"`
	Description string              `json:"description"`
	Modes       []PresetModeDoc     `json:"modes"`
	BaseURLs    map[string]string   `json:"base_urls"`
	KeyPrefix   string              `json:"key_prefix"`
	Slots       []CredentialSlotDoc `json:"slots"`
}

// CredentialSlotDoc 是产品预设声明的一份凭据槽位（静态能力边界）。
type CredentialSlotDoc struct {
	ID             string   `json:"id"`
	Title          string   `json:"title"`
	Kind           string   `json:"kind"`
	Flow           string   `json:"flow,omitempty"`
	Required       bool     `json:"required"`
	Capabilities   []string `json:"capabilities"`
	DefaultWindows []int    `json:"default_windows,omitempty"`
	Purpose        string   `json:"purpose,omitempty"`
}

// PresetModeDoc 是预设允许的一种认证 + 计费组合。
type PresetModeDoc struct {
	Auth    string          `json:"auth"`
	Billing account.Billing `json:"billing"`
}

// normalize 把没写的列表换成空的（JSON 里写 []、{}，不写 null）。
func (d TypeDoc) normalize() TypeDoc {
	d.Formats, d.Auths, d.Paths = append([]string{}, d.Formats...), append([]account.Auth{}, d.Auths...), append([]string{}, d.Paths...)
	if d.BaseURLs == nil {
		d.BaseURLs = map[string]string{}
	}
	if d.Presets == nil {
		d.Presets = []PresetDoc{}
	}
	return d
}

// Converter 是一个转换器的选项说明，不含凭据。上游转换器写 Platform、Auth，客户端转换器写 Client。
type Converter struct {
	Name     string          `json:"name"`     // 实现名，例 codex
	Platform string          `json:"platform"` // 上游转换器属于哪个平台；客户端转换器为空
	Client   string          `json:"client"`   // 客户端转换器属于哪个客户端；上游转换器为空
	Auth     account.Auth    `json:"auth"`     // 用这个转换器的号的认证方式；客户端转换器为空
	Format   string          `json:"format"`   // 协议格式：claude、responses、chat；平台有几种时号按格式选转换器
	Schema   json.RawMessage `json:"schema"`   // 选项的 JSON Schema（draft 2020-12），每个字段的 default 是第 1 层默认值
	Defaults json.RawMessage `json:"defaults"` // 第 1 层默认值，字段名同 YAML
	// Originals 是 original 字段（空着用官方原文的长文字）的原文，和选项同形（opt.Originals）；没有这种字段、或没读到资源时不写。
	Originals json.RawMessage `json:"originals,omitempty"`
}

// of 报告转换器 c 是不是类型 d 的。
func (c Converter) of(d TypeDoc) bool {
	if d.Kind == KindClient {
		return c.Client == d.Name
	}
	return c.Platform == d.Name
}

// typeItem 是 GET /api/types 的一项。
type typeItem struct {
	TypeDoc
	Converters []string `json:"converters"` // 它的转换器（实现名）
	// ClientVersion 是模拟的官方客户端版本：选项 client_version 现在的值（默认值叠上设置）；没有这个选项时为空。
	ClientVersion string `json:"client_version"`
	Accounts      int    `json:"accounts"` // 这个平台有几个号（含停用的）；客户端是 0
	Models        int    `json:"models"`   // 各号模型清单的并集有几个模型
	// NewModels 是各号同步到的清单里有、平台的模型目录里没有的模型；没有模型目录（选项标了 x-catalog 的映射）时是 null。
	NewModels []string `json:"new_models"`
}

type typesBody struct {
	Types []typeItem `json:"types"` // 平台在前、客户端在后，各按 Deps.Types 给的先后
}

// typeDetail 是 GET /api/types/{kind}/{name} 的正文。
type typeDetail struct {
	Type       typeItem    `json:"type"`
	Converters []Converter `json:"converters"`
	// HostSchema 是平台设置里宿主的键（config.HostSettings：地址、数 token、关闭冷却）的 JSON Schema，网页和转换器的选项画在一起；
	// 客户端没有这些键，是空的 Schema。
	HostSchema json.RawMessage `json:"host_schema"`
	Settings   settingsDoc     `json:"settings"`
}

// settingsDoc 是一个类型的设置（第 2 层）：值，和文件的 sha256（保存时带回来，文件改过就拒绝）。
type settingsDoc struct {
	Value any    `json:"value"` // 没写是 null
	Base  string `json:"base"`
}

var emptySchema = json.RawMessage(`{"type":"object","properties":{}}`)

// hostSchema 是 config.HostSettings 的 JSON Schema；default 是没写时的值。
var hostSchema = func() json.RawMessage {
	b, err := opt.Schema(config.HostSettings{CountTokens: config.CountLocal})
	if err != nil {
		panic(err) // 只有结构体标签写错才会到这里
	}
	return b
}()

// docs 是种类 kind 的全部类型。
func (a *Admin) docs(kind string) []TypeDoc {
	var out []TypeDoc
	for _, d := range a.d.Types() {
		if d.Kind == kind {
			out = append(out, d.normalize())
		}
	}
	return out
}

func (a *Admin) typeDoc(kind, name string) (TypeDoc, bool) {
	ds := a.docs(kind)
	i := slices.IndexFunc(ds, func(d TypeDoc) bool { return d.Name == name })
	if i < 0 {
		return TypeDoc{}, false
	}
	return ds[i], true
}

func (a *Admin) convertersOf(d TypeDoc) []Converter {
	out := []Converter{}
	for _, c := range a.d.Converters {
		if c.of(d) {
			out = append(out, c)
		}
	}
	return out
}

// types 是 GET /api/types。
func (a *Admin) types(w http.ResponseWriter, r *http.Request) {
	accts, err := a.d.Store.Accounts(r.Context())
	if err != nil {
		a.storeError(w, "读取账号", err)
		return
	}
	reps := a.d.Catalog.Reports(true)
	body := typesBody{Types: []typeItem{}}
	for _, d := range append(a.docs(KindPlatform), a.docs(KindClient)...) {
		body.Types = append(body.Types, a.typeItem(d, a.convertersOf(d), accts, reps))
	}
	writeJSON(w, http.StatusOK, body)
}

// typeDetail 是 GET /api/types/{kind}/{name}。
func (a *Admin) typeDetail(w http.ResponseWriter, r *http.Request) {
	d, ok := a.typeDoc(r.PathValue("kind"), r.PathValue("name"))
	if !ok {
		noType(w, r)
		return
	}
	accts, err := a.d.Store.Accounts(r.Context())
	if err != nil {
		a.storeError(w, "读取账号", err)
		return
	}
	convs := a.convertersOf(d)
	body := typeDetail{Type: a.typeItem(d, convs, accts, a.d.Catalog.Reports(true)), Converters: convs, HostSchema: hostSchema}
	if d.Kind == KindClient {
		body.HostSchema = emptySchema
	}
	text, base, err := a.d.Loader.Text()
	if err != nil {
		a.configError(w, err)
		return
	}
	body.Settings.Base = base
	key := settingsKey(text, d.Kind, d.Name)
	if body.Settings.Value, _, err = config.SettingsJSON(text, section(d.Kind), key); err != nil {
		writeError(w, http.StatusConflict, "配置文件有误："+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, body)
}

func noType(w http.ResponseWriter, r *http.Request) {
	writeError(w, http.StatusNotFound, fmt.Sprintf("接入类型 %s/%s 不存在", r.PathValue("kind"), r.PathValue("name")))
}

func (a *Admin) typeItem(d TypeDoc, convs []Converter, accts []store.Account, reps []catalog.Report) typeItem {
	it := typeItem{TypeDoc: d, Converters: []string{}}
	for _, c := range convs {
		it.Converters = append(it.Converters, c.Name)
	}
	if d.Kind != KindPlatform {
		return it
	}
	settings := decoded(a.d.Loader.Current().Platforms[d.Name].Options)
	it.ClientVersion = clientVersion(convs, settings)
	for _, x := range accts {
		if x.Platform == d.Name {
			it.Accounts++
		}
	}
	var rep catalog.Report
	if i := slices.IndexFunc(reps, func(r catalog.Report) bool { return r.Platform == d.Name }); i >= 0 {
		rep = reps[i]
	}
	it.Models, it.NewModels = rep.Models, newModels(convs, settings, rep.Accounts)
	return it
}

// decoded 是配置节点解出的值；没写时是 nil。节点加载配置时查过，这里解不开也当没写。
func decoded(n yaml.Node) any {
	var v any
	if n.Kind == 0 || n.Decode(&v) != nil {
		return nil
	}
	return jsonable(v)
}

// clientVersion 是选项 client_version 现在的值：设置写了用设置的，否则用转换器默认值里的第一个。
func clientVersion(convs []Converter, settings any) string {
	path := []string{"client_version"}
	if s, _ := at(settings, path).(string); s != "" {
		return s
	}
	for _, c := range convs {
		var def any
		if json.Unmarshal(c.Defaults, &def) == nil {
			if s, _ := at(def, path).(string); s != "" {
				return s
			}
		}
	}
	return ""
}

// sync 是 POST /api/sync：马上给每个号拉一次模型清单；?platform= 只同步这个平台的号。回同 GET /api/types 的正文。
func (a *Admin) sync(w http.ResponseWriter, r *http.Request) {
	if _, err := a.d.Catalog.Sync(r.Context(), r.URL.Query().Get("platform")); err != nil { // 只有一种错：点名的平台不存在或不能同步
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	a.types(w, r)
}

// newModels 是平台的新模型：各号同步到的清单里有、模型目录里没有的模型名，按名字排。模型目录是转换器选项里标了 catalog 的映射
// （x-catalog）的键：默认值的加上平台设置写的（映射按键合）。没有模型目录时是 nil。隐藏的模型（visibility hide）不算。
// 例：agy.models 有 gemini-4-neon-high，号同步到 gemini-4-neon-high、gemini-5-pro → [gemini-5-pro]。
func newModels(convs []Converter, settings any, accounts []catalog.AccountReport) []string {
	known := map[string]bool{}
	has := false
	for _, c := range convs {
		var s map[string]any
		var def any
		if json.Unmarshal(c.Schema, &s) != nil || json.Unmarshal(c.Defaults, &def) != nil {
			continue
		}
		for _, path := range catalogPaths(s, nil) {
			has = true
			for _, v := range []any{def, settings} {
				if m, ok := at(v, path).(map[string]any); ok {
					for k := range m {
						known[k] = true
					}
				}
			}
		}
	}
	if !has {
		return nil
	}
	out := []string{}
	for _, ac := range accounts {
		for _, m := range ac.Models {
			if m.Visibility != "hide" && !known[m.Slug] && !slices.Contains(out, m.Slug) {
				out = append(out, m.Slug)
			}
		}
	}
	slices.Sort(out)
	return out
}

// catalogPaths 是 Schema s 里标了 x-catalog 的字段的路径（结构往里找）。
func catalogPaths(s map[string]any, prefix []string) [][]string {
	props, _ := s["properties"].(map[string]any)
	var out [][]string
	for k, v := range props {
		p, _ := v.(map[string]any)
		path := append(slices.Clone(prefix), k)
		if p["x-catalog"] == true {
			out = append(out, path)
		} else if p["properties"] != nil {
			out = append(out, catalogPaths(p, path)...)
		}
	}
	return out
}

// at 是值 v 里路径 path 的那一项；没有时 nil。
func at(v any, path []string) any {
	for _, k := range path {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[k]
	}
	return v
}

// jsonable 把 YAML 解出来的值里的 map[any]any（键不是字符串的映射）换成能写成 JSON 的 map[string]any。
func jsonable(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			x[k] = jsonable(e)
		}
	case map[any]any:
		m := make(map[string]any, len(x))
		for k, e := range x {
			m[fmt.Sprint(k)] = jsonable(e)
		}
		return m
	case []any:
		for i, e := range x {
			x[i] = jsonable(e)
		}
	}
	return v
}
