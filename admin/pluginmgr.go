package admin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

// 插件管理（设计稿 ux-redesign-draft.md 第四节；用户 11-26、11-27 定）：安装（上传插件源码；已有同名的就替换，要确认）、
// 卸载、安装随程序带的插件（卸载了的预置插件）、改元数据（名称、描述、适用平台）。网页上不分预置、上传。
// 做法在组装根（app/plugindir.go）：插件目录叠进源码快照，走后台编译 → 自检 → 换工作进程，新进程崩了主进程退回。
// 这里只管接口：收文件、查“有号在用”、把结果写成 JSON。不用再输密码（用户 11-26 定：管理网页的密码就是唯一的门）。

// PluginManager 是插件目录的操作。组装根给 app 的实现；nil 时这些接口回 404。by 是做这件事的管理员（记进操作日志）。
type PluginManager interface {
	// States 是每个插件（预置的、上传的、卸载了的）在插件目录里定的版本，和正在跑的程序对照。
	States() ([]PluginState, error)
	// Upload 查上传的源码包（zip 或 tar.gz），过了就放进插件目录，后台编译换进程。
	// 同类型的插件已经装了（预置的也算）时：replace 为假就不收，回 *ExistsError（网页问“已有 X，替换吗？”）；为真就替换。
	Upload(ctx context.Context, by string, replace bool, data []byte) (PluginVersion, error)
	// Remove 卸载：插件目录里标成卸载，后台编一个不带它的程序。有没有号在用由调用方先查。id 是插件编号。
	Remove(ctx context.Context, by, id string) error
	// Install 装上卸载了的、随程序带的插件（源码目录里那份），后台编译换进程。上传的插件卸载了就没了，要用再上传。
	Install(ctx context.Context, by, id string) error
	// Update 改插件的名称、描述、适用平台（ch 里非 nil 的项），只改插件目录，不用重编。不合规矩时回 *PluginError。
	// 有没有号用着要去掉的平台由调用方先查。
	Update(ctx context.Context, by, id string, ch PluginChange) error
	// Log 是操作日志，新的在前，最多 limit 条。
	Log(limit int) ([]PluginLogEntry, error)
}

// PluginChange 是 PATCH /api/plugins/{id} 的正文：要改的项，没写（null）的不改。
// 例：{"name":"DeepSeek 直连","note":"填 DeepSeek 的 API Key","platforms":["deepseek"],"auths":["apikey"]}。
// note 是用户自己写的一句描述，空串表示不写（11-27 用户定：默认空，空就不显示）；platforms 从平台目录（GET /api/platforms）里选，
// 至少一个；auths 是认证方式（暂定名），从插件实现了的（PluginDoc.SupportedAuths）里选，至少一个：没勾的认证方式，添加账号时不列这个插件。
type PluginChange struct {
	Name      *string   `json:"name"`
	Note      *string   `json:"note"`
	Platforms *[]string `json:"platforms"`
	Auths     *[]string `json:"auths"`
	Harnesses *[]string `json:"harnesses"` // 客户端插件的适用客户端（客户端目录里的名字）
}

// ExistsError 是上传的插件已经装了（同类型）、又没说替换：接口回 409 和 {error, exists: 插件编号, title: 名称}，网页问要不要替换。
type ExistsError struct {
	Name, Title string // Name 是插件编号，Title 是名称
}

func (e *ExistsError) Error() string { return "插件 " + e.Title + " 已存在" }

// PluginError 是插件管理拒绝的原因：Status 是回复的状态码（400 包不合规矩、404 没有这个插件、409 和现状冲突）。
type PluginError struct {
	Status int
	Msg    string
}

func (e *PluginError) Error() string { return e.Msg }

// 插件的种类（PluginState.Kind）。
const (
	KindClient   = "client"
	KindUpstream = "upstream"
)

// PluginState 是一个插件在插件目录里的状态。例：
// {"id":"p_3f9a2c","name":"OpenAI","version":"preset","running":"preset","status":"active"}。
type PluginState struct {
	ID string `json:"id"` // 插件编号，装上时生成，之后不变
	// Kind 是插件的种类：client 客户端插件（一种客户端的接法，例 Claude Code）；upstream 上游插件（一种上游号的连法，例 Anthropic）。
	Kind string `json:"kind"`
	// Harnesses 是客户端插件现在适用的客户端（客户端目录里的名字）；上游插件是空的。
	Harnesses []string `json:"harnesses"`
	Name      string   `json:"name"` // 名称（网页显示，能改）
	Note      string   `json:"note"`
	Origin    string   `json:"-"`       // preset 随程序带的（源码目录里的）；upload 网页上传的。只在里面用：网页上一视同仁
	Version   string   `json:"version"` // 插件目录里定的版本：preset（源码目录里那份）或上传的版本号（内容 SHA-256 前 16 位）
	Running   string   `json:"running"` // 正在跑的程序里是哪一版；不在程序里是空串
	Removed   bool     `json:"removed"` // 卸载了（程序里可能还在，等换进程）
	// Status：active 在用；pending 等编译、换进程（版本和正在跑的不一样）；removing 卸载了、等换进程；
	// removed 已卸载（只有随程序带的插件会留着这个状态，网页列在“可安装”里）。
	Status string `json:"status"`
	// PluginVersion 是插件自己的版本（reg.Plugin.Version，例 1.0.0；state.json 记着装的是哪个版本）；没声明的是空串。
	PluginVersion string `json:"plugin_version"`
	// Client、ClientVersion 是模拟的官方客户端（网页“模拟客户端”写成 "Claude Code 2.1.331"）：Client 是 reg.Plugin.Client，
	// ClientVersion 是选项 client_version 现在的值（默认值加插件设置）。不模拟官方客户端的插件都是空串。
	Client        string `json:"client"`
	ClientVersion string `json:"client_version"`
	Latest        string `json:"latest"` // rosetta official check --save 查到的官方最新版；没查过、查不到是空串
}

// PluginVersion 是上传过的一版。
type PluginVersion struct {
	ID      string `json:"id"`      // 内容 SHA-256 前 16 位
	Plugin  string `json:"plugin"`  // 插件编号（查包时先是插件类型，收下后换成编号）
	Kind    string `json:"kind"`    // 种类：client 客户端插件、upstream 上游插件（见 PluginState.Kind）
	Package string `json:"package"` // Go 包名
	Title   string `json:"title"`
	// PluginVersion、Client 是包里 reg.Plugin 声明的插件版本和模拟的官方客户端名。
	PluginVersion string   `json:"plugin_version"`
	Client        string   `json:"client"`
	Converters    []string `json:"converters"`
	UploadedAt    string   `json:"uploaded_at"`
	By            string   `json:"by"`
	Files         int      `json:"files"`
	Bytes         int64    `json:"bytes"`
}

// PluginLogEntry 是操作日志的一条：谁、何时、哪个插件、哪个版本、结果。
type PluginLogEntry struct {
	At      string `json:"at"`
	By      string `json:"by"`
	Action  string `json:"action"` // upload 上传；remove 卸载；install 安装随程序带的插件；update 改元数据；build 后台编译的结果
	Plugin  string `json:"plugin"`
	Version string `json:"version"`
	OK      bool   `json:"ok"`
	Result  string `json:"result"` // 说给人听，例“收下了，后台编译”“拒收：不许带 go.mod”
}

// MaxPluginUpload 是插件源码包的上限：8 MB（打包 app.PackPlugin 也按它查）。
const MaxPluginUpload = 8 << 20

func (a *Admin) manager(w http.ResponseWriter) PluginManager {
	if a.d.Manage == nil {
		writeError(w, http.StatusNotFound, "不支持插件管理")
	}
	return a.d.Manage
}

// pluginError 把插件管理的错误写成回复。
func (a *Admin) pluginError(w http.ResponseWriter, what string, err error) {
	var ee *ExistsError
	if errors.As(err, &ee) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": what + " 失败：插件 " + ee.Title + " 已存在", "exists": ee.Name, "title": ee.Title})
		return
	}
	var pe *PluginError
	if errors.As(err, &pe) {
		writeError(w, pe.Status, what+" 失败："+pe.Msg)
		return
	}
	a.d.Log.Warn("插件管理出错", "what", what, "err", err)
	writeError(w, http.StatusInternalServerError, what+" 失败："+err.Error())
}

// readUpload 读 multipart 里的 file 字段，最多 limit 字节。
func readUpload(w http.ResponseWriter, r *http.Request, limit int64) ([]byte, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, limit+1<<20)
	f, _, err := r.FormFile("file")
	if err != nil {
		writeError(w, http.StatusBadRequest, "要用 multipart/form-data 传文件，字段名 file："+err.Error())
		return nil, false
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		writeError(w, http.StatusBadRequest, "读取文件失败："+err.Error())
		return nil, false
	}
	if int64(len(b)) > limit {
		writeError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("文件过大：不能超过 %d MB", limit>>20))
		return nil, false
	}
	return b, true
}

// uploadPlugin 是 POST /api/plugins：multipart，字段 file（zip 或 tar.gz 的 Go 源码包）；
// 插件名已有时回 409 {error, exists, title}，确认后带字段 replace=true 再传一次就替换。
// 回 202 和这一版的信息；编译、换进程在后台，看 GET /api/compile。
func (a *Admin) uploadPlugin(w http.ResponseWriter, r *http.Request) {
	m := a.manager(w)
	if m == nil {
		return
	}
	b, ok := readUpload(w, r, MaxPluginUpload)
	if !ok {
		return
	}
	v, err := m.Upload(r.Context(), currentUser(r), r.FormValue("replace") == "true", b)
	if err != nil {
		a.pluginError(w, "安装插件", err)
		return
	}
	writeJSON(w, http.StatusAccepted, v)
}

// inUse 是还在用插件 name 的启用和暂停的号（暂停的号还要刷新令牌、拉清单；上游停用的号不算）。
func (a *Admin) inUse(ctx context.Context, name string) ([]string, error) {
	accts, err := a.d.Store.Accounts(ctx)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, ac := range accts {
		if ac.Plugin == name && (ac.Enabled || ac.Paused()) {
			out = append(out, ac.ID)
		}
	}
	slices.Sort(out)
	return out, nil
}

// conflictBody 是卸载被挡时的正文：还在用它的号、写了插件设置没有。
type conflictBody struct {
	Error    string   `json:"error"`
	Accounts []string `json:"accounts"`
	Settings bool     `json:"settings"`
}

// removePlugin 是 DELETE /api/plugins/{name}：有启用的号在用回 409 并列出号名；rosetta.yaml 里还有它的插件设置也回 409
// （不带这个插件的新程序自检会过不了）。过了回 202，后台编译换进程。
func (a *Admin) removePlugin(w http.ResponseWriter, r *http.Request) {
	m := a.manager(w)
	if m == nil {
		return
	}
	name := r.PathValue("name")
	if !a.removable(w, r, name) {
		return
	}
	if err := m.Remove(r.Context(), currentUser(r), name); err != nil {
		a.pluginError(w, "卸载插件 "+name, err)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

// removable 查插件 name 能不能从程序里拿掉：没有启用的号在用、没写插件设置。不能时回 409 并返回假。
func (a *Admin) removable(w http.ResponseWriter, r *http.Request, name string) bool {
	ids, err := a.inUse(r.Context(), name)
	if err != nil {
		a.storeError(w, "读取账号", err)
		return false
	}
	_, settings := a.d.Loader.Current().Settings[name]
	if len(ids) > 0 || settings {
		var why []string
		if len(ids) > 0 {
			why = append(why, "请先删除这些账号："+strings.Join(ids, "、"))
		}
		if settings {
			why = append(why, "请先清空插件设置 plugin_settings."+name)
		}
		writeJSON(w, http.StatusConflict, conflictBody{Error: "插件 " + name + " 正在使用：" + strings.Join(why, "；"),
			Accounts: append([]string{}, ids...), Settings: settings})
		return false
	}
	return true
}

// installPlugin 是 POST /api/plugins/{id}/install：装上卸载了的、随程序带的插件。回 202，后台编译换进程（同上传）。
func (a *Admin) installPlugin(w http.ResponseWriter, r *http.Request) {
	m := a.manager(w)
	if m == nil {
		return
	}
	id := r.PathValue("name")
	if err := m.Install(r.Context(), currentUser(r), id); err != nil {
		a.pluginError(w, "安装插件", err)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

// updatePlugin 是 PATCH /api/plugins/{id}：改名称、描述、适用平台、认证方式（PluginChange）。只改插件目录，号、插件设置、请求记录都不动，
// 不用重编。去掉的适用平台还有号在用（含停用的）时回 409 {error, accounts}：号建好以后平台不变。
// 回 200 改后的插件（PluginDoc）；400 不合规矩；404 没有这个插件；409 重名、平台在用、插件还没装好。
func (a *Admin) updatePlugin(w http.ResponseWriter, r *http.Request) {
	m := a.manager(w)
	if m == nil {
		return
	}
	var ch PluginChange
	if !readBody(w, r, &ch, `{"name","note","platforms","auths"}`) {
		return
	}
	id := r.PathValue("name")
	if ch.Platforms != nil && len(*ch.Platforms) > 0 && !a.platformsFree(w, r, id, *ch.Platforms) { // 空的由 Update 回 400
		return
	}
	if err := m.Update(r.Context(), currentUser(r), id, ch); err != nil {
		a.pluginError(w, "保存", err)
		return
	}
	if d, ok := a.pluginDoc(id); ok {
		writeJSON(w, http.StatusOK, d)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"id": id})
}

// platformsFree 查插件 id 去掉的适用平台没有号在用（keep 是改后的平台）。有时回 409 并返回假。
func (a *Admin) platformsFree(w http.ResponseWriter, r *http.Request, id string, keep []string) bool {
	accts, err := a.d.Store.Accounts(r.Context())
	if err != nil {
		a.storeError(w, "读取账号", err)
		return false
	}
	byPlatform := map[string][]string{}
	for _, ac := range accts {
		if ac.Plugin == id && ac.Platform != "" && !slices.Contains(keep, ac.Platform) {
			byPlatform[ac.Platform] = append(byPlatform[ac.Platform], ac.ID)
		}
	}
	if len(byPlatform) == 0 {
		return true
	}
	var why []string
	var ids []string
	for _, pf := range slices.Sorted(maps.Keys(byPlatform)) {
		slices.Sort(byPlatform[pf])
		why = append(why, pf+"："+strings.Join(byPlatform[pf], "、"))
		ids = append(ids, byPlatform[pf]...)
	}
	writeJSON(w, http.StatusConflict, conflictBody{Error: "保存失败：去掉的平台有账号在用（" + strings.Join(why, "；") + "）",
		Accounts: ids})
	return false
}

// pluginLog 是 GET /api/plugins/log?limit=：操作日志，新的在前（默认 100 条）。
func (a *Admin) pluginLog(w http.ResponseWriter, r *http.Request) {
	m := a.manager(w)
	if m == nil {
		return
	}
	n, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if n <= 0 || n > 1000 {
		n = 100
	}
	es, err := m.Log(n)
	if err != nil {
		a.pluginError(w, "读取操作日志", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string][]PluginLogEntry{"entries": append([]PluginLogEntry{}, es...)})
}
