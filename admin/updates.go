package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sync"

	"rosetta/config"
	"rosetta/sdk/opt"
)

// 检查更新（v5-detail，用户 11-27 定：框架统一查，插件不另声明，只提示不自动升级）：
//   - 模拟客户端的新版：rosetta.yaml 的 client_updates（official.Source 的表，没写用 official.Defaults）写着每个客户端去哪查；
//     插件页“检查更新”按它查一次（Deps.CheckUpdates，和 rosetta official check 同一套），结果存进配置目录，
//     插件卡片和详情页头读它（PluginState.Latest）。
//   - 新模型：插件的模型目录（选项标了 catalog 的映射，例 Google 的 agy.models）里没有、各号已同步的清单里有的模型
//     （pluginItem.NewModels）。没有模型目录的插件不比（模型直接按名字发，新模型不用登记）。

// UpdateRow 是检查更新的一行：客户端、rosetta 照的版本、查到的最新版、查不到的原因。
type UpdateRow struct {
	Client string `json:"client"`
	Ours   string `json:"ours"`
	Latest string `json:"latest"`
	Error  string `json:"error"`
}

// updateSourcesBody 是 GET /admin/api/client-updates 的正文：value 是 rosetta.yaml 写的表（没写是 null），
// defaults 是没写时用的表，schema 是一行的 JSON Schema（网页画表格），base 是文件的 sha256（保存时带回来）；
// checked_at、clients 是上一次检查的结果。
type updateSourcesBody struct {
	Value     any                  `json:"value"`
	Defaults  any                  `json:"defaults"`
	Schema    json.RawMessage      `json:"schema"`
	Base      string               `json:"base"`
	CheckedAt string               `json:"checked_at"`
	Clients   map[string]UpdateRow `json:"clients"`
}

// UpdateDeps 是检查更新用到的外部能力（组装根给）。
type UpdateDeps struct {
	// Schema 是 client_updates 的表的 JSON Schema（SourceSchema）；Defaults 是没写时用的表。
	Schema   json.RawMessage
	Defaults any
	// Check 按当前配置的表查一次，存好结果，返回每一行。
	Check func(ctx context.Context) ([]UpdateRow, error)
	// Last 是上一次检查的结果：查的时刻（RFC 3339；没查过是空串）和客户端 → 一行。
	Last func() (string, map[string]UpdateRow)
}

// checkMu 让同一时刻只查一次（点两下只查一次，后点的等前一次查完再查）。
var checkMu sync.Mutex

// checkUpdates 是 POST /admin/api/client-updates/check：按 client_updates 查各客户端的最新版，存好，回 {rows}。
// 只访问表里写的公开发布渠道，不带任何号的令牌。
func (a *Admin) checkUpdates(w http.ResponseWriter, r *http.Request) {
	u := a.d.Updates
	if u == nil || u.Check == nil {
		writeError(w, http.StatusNotFound, "不支持检查更新")
		return
	}
	checkMu.Lock()
	defer checkMu.Unlock()
	rows, err := u.Check(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "检查更新失败："+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string][]UpdateRow{"rows": append([]UpdateRow{}, rows...)})
}

// clientUpdates 是 GET /admin/api/client-updates。
func (a *Admin) clientUpdates(w http.ResponseWriter, _ *http.Request) {
	u := a.d.Updates
	if u == nil {
		writeError(w, http.StatusNotFound, "不支持检查更新")
		return
	}
	text, base, err := a.d.Loader.Text()
	if err != nil {
		a.pluginError(w, "读取配置文件", err)
		return
	}
	body := updateSourcesBody{Defaults: u.Defaults, Schema: u.Schema, Base: base, Clients: map[string]UpdateRow{}}
	if body.Value, err = config.TopJSON(text, "client_updates"); err != nil {
		writeError(w, http.StatusConflict, "配置文件有误："+err.Error())
		return
	}
	if u.Last != nil {
		body.CheckedAt, body.Clients = u.Last()
	}
	writeJSON(w, http.StatusOK, body)
}

// putClientUpdates 是 PUT /admin/api/client-updates：{value, base}。value 是整张表（null 表示删掉，用默认的表）。
// 先跑和热加载同样的检查，过了才写；文件在网页读到以后又被改过回 409。
func (a *Admin) putClientUpdates(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Value json.RawMessage `json:"value"`
		Base  string          `json:"base"`
	}
	if !readBody(w, r, &b, `{"value","base"}`) {
		return
	}
	settingsMu.Lock()
	defer settingsMu.Unlock()
	text, cur, err := a.d.Loader.Text()
	if err != nil {
		a.pluginError(w, "读取配置文件", err)
		return
	}
	if b.Base != cur {
		writeError(w, http.StatusConflict, config.ErrChanged.Error())
		return
	}
	next, err := config.SetTop(text, "client_updates", b.Value)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := a.d.Loader.Try(next); err != nil {
		writeError(w, http.StatusBadRequest, "保存失败："+err.Error())
		return
	}
	if err := a.d.Loader.Write(next, cur); err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, config.ErrChanged) {
			status = http.StatusConflict
		}
		writeError(w, status, "保存失败："+err.Error())
		return
	}
	_, base, _ := a.d.Loader.Text()
	writeJSON(w, http.StatusOK, map[string]string{"base": base})
}

// newModels 是插件的新模型：各号已同步的清单（accounts）里有、模型目录里没有的模型名，按名字排。模型目录是插件的转换器
// 选项里标了 catalog 的映射（x-catalog）的键：默认值的加上插件设置 settings 写的（映射按键合）。插件没有模型目录时是 nil。
// 隐藏的模型（visibility hide）不算。例：agy.models 有 gemini-4-neon-high，号同步到 gemini-4-neon-high、gemini-5-pro →
// [gemini-5-pro]。
func newModels(convs []Converter, settings any, accounts []pluginAccount) []string {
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

// SourceSchema 是 client_updates 一行的 JSON Schema（opt.Schema 生成，网页画表格）；组装根用它填 UpdateDeps.Schema。
func SourceSchema[T any](defaults []T) (json.RawMessage, error) {
	b, err := opt.Schema(struct {
		Rows []T `yaml:"rows"`
	}{defaults})
	if err != nil {
		return nil, err
	}
	var s struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, err
	}
	return s.Properties["rows"], nil
}
