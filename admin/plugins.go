package admin

import (
	"fmt"
	"net/http"
	"strings"

	"rosetta/sdk/cred"

	"rosetta/account"
	"rosetta/catalog"
	"rosetta/config"
)

// PluginDoc 是一个插件（暂定名）的元数据：组装根按登记表和插件目录给（Deps.Plugins）。名称、描述、适用平台是插件页改过的，
// 没改的取插件声明的。例：{"id":"p_3f9a2c","name":"Anthropic","note":"",
// "auths":["oauth","apikey"],"formats":[],"base_urls":{"claude":"https://api.anthropic.com"},"converters":["anthropic-key","anthropic-sub"]}。
type PluginDoc struct {
	ID    string         `json:"id"`    // 插件编号，装上时生成，之后不变（号、插件设置、接口参数都写它）
	Name  string         `json:"name"`  // 名称（网页显示，用户能改；默认是插件声明的显示名）
	Type  string         `json:"-"`     // 插件类型（插件声明的名字，例 openai）：只用来认出是哪个包，不给网页
	Note  string         `json:"note"`  // 描述：用户自己写的一句话，默认空（11-27 用户定）
	Auths []account.Auth `json:"auths"` // 勾上的认证方式：oauth（网页登录、导入凭据）、apikey（填 key）；添加账号只按它列插件
	// SupportedAuths 是插件实现了的认证方式（它的转换器收的）；Auths 只能从这里面选（编辑插件对话框）。
	SupportedAuths []account.Auth `json:"supported_auths"`
	Formats        []string       `json:"formats"` // 号上要选的格式（例 deepseek：claude、chat、responses）；只有一种格式的插件为空
	// BaseURLs 是默认地址：格式 → 地址（例 deepseek 的 claude 是 https://api.deepseek.com/anthropic；只有一种格式的插件键是那一种格式）；
	// 没有的格式号上必填。
	BaseURLs   map[string]string `json:"base_urls"`
	Converters []string          `json:"converters"`
	Platforms  []PlatformDoc     `json:"platforms"` // 适用平台，至少一个，从平台目录里选（能改）；几个时加号要选
	Declared   []string          `json:"-"`         // 插件声明的适用平台（平台名）
}

// PlatformDoc 是平台目录里的一个平台（暂定名，reg.Platform）：网页显示用的名称、图标、颜色。
// 例：{"name":"deepseek","title":"DeepSeek","icon":"<svg…>","icon_dark":"","color":"#4d6bfe"}。
type PlatformDoc struct {
	Name     string `json:"name"`
	Title    string `json:"title"`
	Icon     string `json:"icon"`      // SVG 原文；空时网页显示显示名的第一个字
	IconDark string `json:"icon_dark"` // 深色主题用的 SVG；空时用 icon
	Color    string `json:"color"`     // #rrggbb
}

// HarnessDoc 是客户端目录里的一个客户端（GET /api/harnesses），和 PlatformDoc 对称。
type HarnessDoc struct {
	Name     string `json:"name"`
	Title    string `json:"title"`
	Icon     string `json:"icon"`
	IconDark string `json:"icon_dark"`
	Color    string `json:"color"`
	// Format 是接它的客户端插件吃的格式（claude、responses、chat；“使用密钥”按它给配置写法）；没有客户端插件接它时是空串。
	Format string `json:"format"`
}

// GuessPlatform 是导入、迁移时给插件 d 的号认平台：插件只有一个平台时就是它；hint（例 sub2api 号的 platform）是插件的某个平台名
// 时用它；都不是时空串（号上要选）。
func GuessPlatform(d PluginDoc, hint string) string {
	if len(d.Platforms) == 1 {
		return d.Platforms[0].Name
	}
	hint = strings.ToLower(strings.TrimSpace(hint))
	for _, pf := range d.Platforms {
		if hint != "" && pf.Name == hint {
			return pf.Name
		}
	}
	return ""
}

// pluginItem 是 GET /api/plugins 的一项：元数据、插件设置、用它的号和每个号的模型清单。
type pluginItem struct {
	PluginDoc
	Settings pluginSettings  `json:"settings"` // 插件设置（第 2 层，rosetta.yaml 的 plugin_settings）
	Models   int             `json:"models"`   // 各号清单的并集有几个模型
	Accounts []pluginAccount `json:"accounts"` // 用它的（启用的）号，按加入的先后
	// NewModels 是新模型：各号已同步的清单里有、插件的模型目录里没有的（updates.go newModels）；没有模型目录的插件是 null。
	NewModels []string `json:"new_models"`
}

// pluginsBody 是 GET /api/plugins 的正文：plugins 是编进本程序的插件（加号时能选的就是这些）；
// states 是插件目录里每个插件的状态（在用的、等编译的、卸载了的；没有插件管理时为空）；
// in_use 是每个插件有几个启用的号在用（插件名 → 号名）；platforms 是平台目录（同 GET /api/platforms）。
type pluginsBody struct {
	Plugins   []pluginItem        `json:"plugins"`
	States    []PluginState       `json:"states"`
	InUse     map[string][]string `json:"in_use"`
	Platforms []PlatformDoc       `json:"platforms"`
	Paths     map[string][]string `json:"paths"` // 客户端插件现在接的地址：插件编号 → 地址（Deps.ClientPaths）
}

// catalog 是平台目录；没给时是空的。
func (a *Admin) catalog() []PlatformDoc {
	if a.d.Platforms == nil {
		return []PlatformDoc{}
	}
	return append([]PlatformDoc{}, a.d.Platforms()...)
}

// platforms 是 GET /api/platforms：平台目录（编进本程序的全部插件声明过的平台），插件页改适用平台从这里选。
func (a *Admin) platforms(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string][]PlatformDoc{"platforms": a.catalog()})
}

// pluginSettings 是一个插件的插件设置。没写的是空串、null。
type pluginSettings struct {
	BaseURL        string `json:"base_url"`
	CountTokens    string `json:"count_tokens"` // local、upstream；空表示 local
	DisableCooling bool   `json:"disable_cooling"`
	Options        any    `json:"options"` // options 段原样转成 JSON；没写是 null
}

// pluginAccount 是一个号的模型清单。
type pluginAccount struct {
	Account   string            `json:"account"`
	FetchedAt *string           `json:"fetched_at"`
	Error     string            `json:"error"` // 上次拉清单的错误；清单是上次拉成功的
	Models    []cred.ModelEntry `json:"models"`
}

// plugins 是 GET /api/plugins：本程序加载了的全部插件（动态，登记表里有哪些就列哪些），带插件设置和每个号的模型清单。
func (a *Admin) plugins(w http.ResponseWriter, r *http.Request) {
	body := pluginsBody{Plugins: a.items(a.d.Catalog.Reports(true), a.d.Plugins()), States: []PluginState{}, InUse: map[string][]string{},
		Platforms: a.catalog(), Paths: map[string][]string{}}
	if a.d.ClientPaths != nil {
		body.Paths = a.d.ClientPaths()
	}
	if a.d.Manage != nil {
		sts, err := a.d.Manage.States()
		if err != nil {
			a.pluginError(w, "读取插件目录", err)
			return
		}
		body.States = sts
	}
	accts, err := a.d.Store.Accounts(r.Context())
	if err != nil {
		a.storeError(w, "读取账号", err)
		return
	}
	for _, ac := range accts {
		if (ac.Enabled || ac.Paused()) && ac.Plugin != "" {
			body.InUse[ac.Plugin] = append(body.InUse[ac.Plugin], ac.ID)
		}
	}
	writeJSON(w, http.StatusOK, body)
}

// sync 是 POST /api/sync：马上给每个号拉一次模型清单，同 POST /sync；?plugin=插件编号 只同步这个插件的号。
// 同步完回同样格式的正文。
func (a *Admin) sync(w http.ResponseWriter, r *http.Request) {
	if _, err := a.d.Catalog.Sync(r.Context(), r.URL.Query().Get("plugin")); err != nil { // 只有一种错：点名的插件不存在或不能同步
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	a.plugins(w, r)
}

func (a *Admin) items(reps []catalog.Report, docs []PluginDoc) []pluginItem {
	cfg := a.d.Loader.Current()
	byName := map[string]catalog.Report{}
	for _, r := range reps {
		byName[r.Plugin] = r
	}
	out := []pluginItem{}
	for _, d := range docs {
		ps := cfg.SettingsOf(d.ID)
		it := pluginItem{PluginDoc: d, Accounts: []pluginAccount{},
			Settings: pluginSettings{BaseURL: ps.BaseURL, CountTokens: ps.CountTokens, DisableCooling: ps.DisableCooling}}
		if ps.Options.Kind != 0 {
			var v any
			if err := ps.Options.Decode(&v); err == nil {
				it.Settings.Options = jsonable(v)
			}
		}
		r := byName[d.ID]
		it.Models = r.Models
		for _, ar := range r.Accounts {
			ms := ar.Models
			if ms == nil {
				ms = []cred.ModelEntry{}
			}
			it.Accounts = append(it.Accounts, pluginAccount{Account: ar.Account, FetchedAt: stampText(ar.FetchedAt), Error: ar.Error, Models: ms})
		}
		it.NewModels = newModels(a.convsOf(d.ID), it.Settings.Options, it.Accounts)
		out = append(out, it)
	}
	return out
}

// convsOf 是插件 id 的转换器。
func (a *Admin) convsOf(id string) []Converter {
	var out []Converter
	for _, c := range a.d.Converters {
		if c.Plugin == id {
			out = append(out, c)
		}
	}
	return out
}

// jsonable 把 YAML 解出来的值里的 map[any]any 换成能写成 JSON 的 map[string]any（yaml.v3 解到 any 时键已经是字符串，
// 这里只是保险）。
func jsonable(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			x[k] = jsonable(e)
		}
		return x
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
		return x
	}
	return v
}

// configBody 是 GET /api/config 的正文：配置文件 rosetta.yaml 的加载状态。
type configBody struct {
	Version     int64   `json:"version"` // 第几次成功加载
	Hash        string  `json:"hash"`    // rosetta.yaml 的 sha256
	LoadedAt    *string `json:"loaded_at"`
	LastError   string  `json:"last_error"` // 最近一次加载失败的原因；之后成功了就清空
	LastErrorAt *string `json:"last_error_at"`
	Attempts    int64   `json:"attempts"` // 加载尝试总次数
	Failures    int64   `json:"failures"`
}

func (a *Admin) config(w http.ResponseWriter, _ *http.Request) {
	st := a.d.Loader.Status()
	writeJSON(w, http.StatusOK, configBody{Version: st.Version, Hash: st.Hash, LoadedAt: stamp(st.LoadedAt), LastError: st.LastError,
		LastErrorAt: stamp(st.LastErrorAt), Attempts: st.Attempts, Failures: st.Failures})
}

// ResolvePlugin 认出 s 指的是 docs 里哪个插件：插件编号、名称（不分大小写）、插件类型都认。
// 认不出、或名称对上几个插件时报错。命令行 --plugin、导入（rosetta 自己的凭据写的插件）用它。
// 例：p_3f9a2c、"OpenAI"、openai 都认成同一个插件。
func ResolvePlugin(docs []PluginDoc, s string) (PluginDoc, error) {
	s = strings.TrimSpace(s)
	if err := config.Renamed(s); err != nil {
		return PluginDoc{}, err
	}
	for _, d := range docs {
		if d.ID == s {
			return d, nil
		}
	}
	var hit []PluginDoc
	for _, d := range docs {
		if strings.EqualFold(d.Name, s) || d.Type == s {
			hit = append(hit, d)
		}
	}
	switch len(hit) {
	case 1:
		return hit[0], nil
	case 0:
		var have []string
		for _, d := range docs {
			have = append(have, d.Name+"（"+d.ID+"）")
		}
		return PluginDoc{}, fmt.Errorf("没有插件 %s（有 %s）", s, strings.Join(have, "、"))
	}
	var ids []string
	for _, d := range hit {
		ids = append(ids, d.ID)
	}
	return PluginDoc{}, fmt.Errorf("插件 %s 对上几个插件（%s），请写插件编号", s, strings.Join(ids, "、"))
}

// harnesses 是 GET /api/harnesses：客户端目录，登录的人都能看（“使用密钥”按它列客户端、给配置写法）。
func (a *Admin) harnesses(w http.ResponseWriter, _ *http.Request) {
	out := []HarnessDoc{}
	if a.d.Harnesses != nil {
		out = append(out, a.d.Harnesses()...)
	}
	writeJSON(w, http.StatusOK, struct {
		Harnesses []HarnessDoc `json:"harnesses"`
	}{out})
}
