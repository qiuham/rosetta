package admin

import (
	"encoding/json"
	"errors"
	"net/http"

	"rosetta/config"
)

// 改平台、客户端的设置（第 2 层，rosetta.yaml 的 platforms.<平台>、clients.<客户端>），和配置文件的加载状态。

// section 是种类 kind 的设置在 rosetta.yaml 里的顶层键。
func section(kind string) string {
	if kind == KindClient {
		return "clients"
	}
	return "platforms"
}

// settingsKey 是 rosetta.yaml 里这个类型的设置实际写在哪个键下：旧平台名（bailian/kimi/zhipu）还在文件里时沿用旧键，
// 新键写了（或都没有）用新名，免得网页看不到旧段，保存后又多出一段旧名。
func settingsKey(text []byte, kind, name string) string {
	if kind != KindPlatform {
		return name
	}
	old, ok := map[string]string{"aliyun": "bailian", "moonshot": "kimi", "zai": "zhipu"}[name]
	if !ok {
		return name
	}
	if v, _, err := config.SettingsJSON(text, section(kind), name); err == nil && v != nil {
		return name
	}
	if v, _, err := config.SettingsJSON(text, section(kind), old); err == nil && v != nil {
		return old
	}
	return name
}

// settingsBody 是 PUT /api/types/{kind}/{name}/settings 的正文。settings 是表单的 JSON 值（null 表示删掉这个类型的设置）。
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
	Base    string `json:"base"`    // 文件现在的 sha256
}

// putSettings 是 PUT /api/types/{kind}/{name}/settings：先跑和热加载同样的检查，不过回 400 不写 → 回改前改后的差异 →
// confirm 为真时写入。文件在网页读到以后又被改过回 409。
func (a *Admin) putSettings(w http.ResponseWriter, r *http.Request) {
	d, ok := a.typeDoc(r.PathValue("kind"), r.PathValue("name"))
	if !ok {
		noType(w, r)
		return
	}
	var b settingsBody
	if !readBody(w, r, &b, `{"settings", "base", "confirm"}`) {
		return
	}
	a.settingsMu.Lock()
	defer a.settingsMu.Unlock()
	text, cur, err := a.d.Loader.Text()
	if err != nil {
		a.configError(w, err)
		return
	}
	if b.Base != cur {
		writeError(w, http.StatusConflict, config.ErrChanged.Error())
		return
	}
	key := settingsKey(text, d.Kind, d.Name)
	next, err := config.SetSettings(text, section(d.Kind), key, b.Settings)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := a.d.Loader.Try(next); err != nil {
		writeError(w, http.StatusBadRequest, "保存失败："+err.Error())
		return
	}
	res := settingsResult{Diff: config.TextDiff(string(text), string(next), 3), Base: cur}
	_, res.Before, _ = config.SettingsJSON(text, section(d.Kind), key)
	_, res.After, _ = config.SettingsJSON(next, section(d.Kind), key)
	if b.Confirm && res.Diff != "" {
		if err := a.d.Loader.Write(next, cur); err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, config.ErrChanged) {
				status = http.StatusConflict
			}
			writeError(w, status, "保存失败："+err.Error())
			return
		}
		res.Written = true
		_, res.Base, _ = a.d.Loader.Text()
	}
	writeJSON(w, http.StatusOK, res)
}

// configError 是读不了配置文件时的回复。
func (a *Admin) configError(w http.ResponseWriter, err error) {
	a.d.Log.Warn("管理接口读不了配置文件", "err", err)
	writeError(w, http.StatusInternalServerError, "读取配置文件失败："+err.Error())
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
