// Package admin 是管理网页：网页本身挂在根地址（web/ 构建出的单页应用，嵌在程序里；照 sub2api），
// /api/ 下是它用的 JSON 接口。
//
// 接口只认管理员的登录会话（cookie rosetta_session，见 session.go），不认 key：没登录或会话过期回 401。
// 写请求（POST、PUT、PATCH、DELETE）带了 Origin 头时，它要和请求的主机相同，否则回 403。
// 接口的逻辑只调 store、catalog 和组装根给的函数（Deps.AddAccount），和命令行 rosetta account、key、user 共用同一组函数。
// 不返回任何令牌。时刻一律写成带 +08:00 的 RFC 3339（北京时间），不知道的写 null。
package admin

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"rosetta/sdk/cred"

	"rosetta/account"
	"rosetta/catalog"
	"rosetta/config"
	"rosetta/selfupdate"
	"rosetta/store"
)

// Deps 是管理网页用到的对象，由组装根建好。
type Deps struct {
	Loader  *config.Loader // 配置：加载状态、插件设置
	Store   store.Store
	Catalog *catalog.Catalog // 模型清单；“立即同步”调它的 Sync
	// AddAccount 查要加的账号、补齐凭据、写进数据库。组装根给 app.AddAccount（和 rosetta account add 同一个函数）。
	AddAccount func(ctx context.Context, a store.Account, c store.Credential) error
	// UpdateAccount 先查再改号的设置（插件、认证方式不能改）。组装根给 app.UpdateAccount（和 rosetta account set 同一个函数）。
	UpdateAccount func(ctx context.Context, id string, ch store.AccountChange) error
	Files         fs.FS            // 网页文件，根上是 index.html；nil 用嵌进程序的 dist/app
	Now           func() time.Time // nil 用 time.Now
	Log           *slog.Logger     // nil 时不写日志
	Compile       func() any       // 后台编译的状态（GET /api/compile）；nil 时这个接口回 404
	// Converters 是编进本程序的转换器（GET /api/converters）：上游转换器，和客户端转换器（Auth 是空的），组装根按登记表给。
	Converters []Converter
	// Harnesses 是客户端目录（GET /api/harnesses），组装根给；nil 时是空的。
	Harnesses func() []HarnessDoc
	// ClientPaths 是每个客户端插件现在接的地址（插件编号 → 地址，例 "POST /v1/responses"）：当前快照的入口，插件页显示。nil 时是空的。
	ClientPaths func() map[string][]string
	// Plugins 是编进本程序的插件（GET /api/plugins），按插件的 Order 排（一样的按类型），组装根按登记表和插件目录给。
	// 每次调都读插件目录：改了名称、描述、适用平台马上生效。
	Plugins func() []PluginDoc
	// Platforms 是平台目录（GET /api/platforms）：编进本程序的全部插件声明过的平台，组装根给；nil 时是空的。
	Platforms func() []PlatformDoc
	// Manage 是插件管理：安装（上传；同名要确认替换）、卸载、安装随程序带的插件、改元数据（pluginmgr.go）。组装根给 app 的插件目录；
	// nil 时这些接口回 404。
	Manage PluginManager
	// Updates 是检查更新（updates.go）：client_updates 的表、查一次、上一次的结果。nil 时这些接口回 404。
	Updates *UpdateDeps
	// Test 在号 id 上发一条最小的请求测通不通（POST /api/accounts/{id}/test，conntest.go）；model 空时用号清单里第一个能用的。
	// 组装根给 app 的 Gateway.TestAccount；nil 时这个接口回 404。
	Test func(ctx context.Context, id, model string) (TestResult, error)
	// Probe 在一个号上查一次额度（POST /api/accounts/{id}/probe），组装根给 app 的 Gateway.Probe；nil 时这个接口回 404。
	Probe func(ctx context.Context, id string) (ProbeResult, error)
	// BalanceQuery 是号的余额查询（有余额接口的 API key 号，组装根给 app 的 Gateway.BalanceQuery）；没有时 false。nil 时都没有。
	BalanceQuery func(a account.Account) (BalanceQuery, bool)
	// UseCard 在一个号上用一张重置卡（POST /api/accounts/{id}/use-card），只发一次、不重试。组装根给 app 的 Gateway.UseCard；
	// nil 时这个接口回 404。号没有能用的卡、不能用卡时返回包着 ErrCardUnsupported 的错误。
	UseCard func(ctx context.Context, id string) (CardResult, error)
	// Login 取插件的网页登录（POST /api/oauth/start、finish，oauth.go）：插件不在、执行器不能网页登录、
	// 插件不收 oauth 号、代理写错时返回错误（说给人听）。
	// 还给一个这次登录自己的客户端（新号还没有节点，不和别的号共用连接；走 proxy 代理，空表示不走）。组装根按执行器给；nil 时 start 回 404。
	Login func(plugin, proxy string) (cred.Login, *http.Client, error)
	// CheckNew 查要新加的号（不写库），按项报问题（POST /api/accounts/check）。组装根给 app.CheckNew（和加号同一套检查）。
	CheckNew func(ctx context.Context, a store.Account) ([]Problem, error)
	// CheckChange 查对已有的号 id 的改动（不写库）。组装根给 app.CheckChange（和 UpdateAccount 同一套检查）。
	CheckChange func(ctx context.Context, id string, ch store.AccountChange) ([]Problem, error)
	// SyncAccount 马上给号 id 拉一次模型清单（POST /api/accounts/{id}/sync）。组装根给：先追上最新的快照（刚加的号
	// 马上能拉），再 catalog.SyncAccount。号不在用时返回 catalog.ErrUnknownAccount。
	SyncAccount func(ctx context.Context, id string) (catalog.AccountReport, error)
	// SuggestMap 是推荐的模型名映射（GET /api/suggested-map）：account 不为空且拉到了清单时按清单算，否则用插件的起点表。
	// 没有插件或号时返回包了 store.ErrNotFound 的错误。组装根给 app 的 Gateway.SuggestMap；nil 时这个接口回 404。
	SuggestMap func(ctx context.Context, plugin, account string) (MapSuggestion, error)
	// Relogin 把网页登录换到的凭据写进已有的号（只换令牌和身份几列，别的不动），并撤掉“令牌不可用”的冷却。
	// 组装根给 app 的 Gateway.Relogin。
	Relogin func(ctx context.Context, id string, c store.Credential) error
	// Refresh 马上刷新号 id 的令牌（POST /api/accounts/{id}/refresh、批量 refresh）。刷新失败返回给人看的原因
	// （例“授权已撤销”）；不能刷新时返回包着 ErrCannotRefresh 的错误。组装根给 app 的 Gateway.RefreshToken；nil 时接口回 404。
	Refresh func(ctx context.Context, id string) error
	// NextRefresh 是号 id 下次刷新令牌的时刻（号卡片显示）；不会自动刷新时返回 false。组装根给 auth.Credentials.NextRefresh。
	NextRefresh func(ctx context.Context, id string) (time.Time, bool)
	// Updater 查新版本、换程序、退回（system.go，照 sub2api）。组装根给 selfupdate.New；nil 时检查更新这几个接口回 404。
	Updater *selfupdate.Updater
	// Install 是装法（buildinfo.Install 的值）；空时用 buildinfo.Install()。测试注入。
	Install string
	// Restart 请主进程用程序文件起新工作进程、旧的交班（POST /api/system/restart）。不是主进程起的工作进程时
	// 返回错误（说给人听）。组装根给 app 的 Gateway.Restart；nil 时这个接口回 404。
	Restart func() error
	// SimulateRouting 模拟一次模型路由（POST /api/routing/simulate）：返回命中的规则、展开后的候选账号顺序和被跳过的原因。
	// 组装根给 app 的 Gateway.SimulateRouting；nil 时这个接口回 404。
	SimulateRouting func(ctx context.Context, model string) (RoutingSimulation, error)
}

// ErrProbeUnsupported 是这个号不能查额度（不在用、没有查额度的请求：没有余额查询的 API key 号）：接口回 400。
var ErrProbeUnsupported = errors.New("不支持查询额度")

// ErrCardUnsupported 是这个号用不了重置卡（没有卡、不是 Claude 订阅号或 ChatGPT 登录号）：接口回 400。
var ErrCardUnsupported = errors.New("没有能用的重置卡")

// CardResult 是 POST /api/accounts/{id}/use-card 的正文。
// 例：{"result":"reset"}；{"result":"","error":"上游回 503","unknown":true}。
type CardResult struct {
	// Result 是上游说的结果：reset、already_used、not_limited、cooldown、ineligible、unavailable；没拿到时为空。
	Result string `json:"result"`
	Error  string `json:"error,omitempty"` // 没拿到结果时的原因
	// Unknown 为真：请求可能到了上游，不知道扣没扣卡（没回、5xx、回复读不懂）。10 分钟内再用这张卡时沿用同一个编号，不会多扣。
	Unknown bool `json:"unknown"`
}

// ProbeResult 是 POST /api/accounts/{id}/probe 的正文：上游回的状态码、读到的用量窗口；上游回错时 error 是原因。
// 例：{"status":200,"usage":[{"minutes":300,"used_percent":37,"reset_at":"2026-11-24T18:00:00Z"},{"minutes":10080,…}]}。
type ProbeResult struct {
	Status int           `json:"status"`
	Usage  []ProbeWindow `json:"usage"`
	Error  string        `json:"error,omitempty"`
	// LastProbeAt 是这个号最近一次额度探测的时刻（RFC 3339；手动的、客户端自己发来的都算，就是这一次时也写）。
	LastProbeAt *string `json:"last_probe_at"`
	// CardsError 是查重置卡失败的原因（Codex 另发一个请求查）；成功或没查时为空。
	CardsError string `json:"cards_error,omitempty"`
	// Balance、Currency 是 API key 号查到的账户余额和币种（v4-billing）；别的号、没查到时不写。
	Balance  *float64 `json:"balance,omitempty"`
	Currency string   `json:"currency,omitempty"`
}

// BalanceQuery 是一个 API key 号的余额查询（v4-billing）：余额低于 WarnBelow 标黄、低于 LowBelow 标红；0 不标。
type BalanceQuery struct {
	WarnBelow float64 `json:"warn_below"`
	LowBelow  float64 `json:"low_below"`
}

// ProbeWindow 是一个用量窗口。
type ProbeWindow struct {
	Scope       string  `json:"scope"`        // 管哪些模型（例 Antigravity 的“Gemini Models”）；空是整个号
	Minutes     int     `json:"minutes"`      // 300 是 5 小时，10080 是 7 天；0 表示上游没说
	UsedPercent float64 `json:"used_percent"` // 已用百分比
	ResetAt     *string `json:"reset_at"`     // 重置时刻（RFC 3339）；不知道时 null
}

// Converter 是 GET /api/converters 的一项：一个上游转换器的选项说明。不含凭据。
type Converter struct {
	Name     string          `json:"name"`     // 实现名，例 codex
	Plugin   string          `json:"plugin"`   // 属于哪个插件，例 openai
	Auth     account.Auth    `json:"auth"`     // 用这个转换器的号的认证方式：oauth、apikey
	Format   string          `json:"format"`   // 吃哪种格式（claude、responses、gemini）；几种格式的插件的号按格式选转换器
	Schema   json.RawMessage `json:"schema"`   // 选项的 JSON Schema（draft 2020-12），每个字段的 default 是第 1 层默认值
	Defaults json.RawMessage `json:"defaults"` // 第 1 层默认值（转换器包里的 Defaults()），字段名同 YAML
	// Originals 是 original 字段（空着用官方原文的长文字）的原文，和选项同形（opt.Originals）；网页“载入原文”用。
	// 没有这种字段、或没读到资源时不写。
	Originals json.RawMessage `json:"originals,omitempty"`
}

// convertersBody 是 GET /api/converters 的正文。
type convertersBody struct {
	Converters []Converter `json:"converters"`
}

// Admin 是管理网页和它的接口。
type Admin struct {
	d Deps
}

// New 建一个 Admin。
func New(d Deps) *Admin {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Log == nil {
		d.Log = slog.New(slog.DiscardHandler)
	}
	if d.Files == nil {
		d.Files = Built()
	}
	return &Admin{d: d}
}

//go:embed all:dist
var dist embed.FS

// Built 是嵌进程序的网页文件（admin/dist/app）。没构建时它没有 index.html，网页地址回一页说明。
func Built() fs.FS {
	sub, err := fs.Sub(dist, "dist/app")
	if err != nil {
		panic(err) // "dist/app" 是合法路径，fs.Sub 不会出错
	}
	return sub
}

// Handler 返回管理接口（/api/ 下）和网页（其余地址）。照 sub2api（internal/web/embed_on.go 的 ServeEmbeddedFrontend）：
// 网页挂在根地址，没有对应文件的地址都给 index.html。组装根把 /api/ 和不归模型入口管的地址交给它（app/gateway.go 的 site）。
func (a *Admin) Handler() http.Handler {
	mux := http.NewServeMux()
	api := func(pattern string, h http.HandlerFunc) {
		mux.Handle(pattern, a.sameOrigin(a.auth(h)))
	}
	mux.Handle("GET /api/setup", http.HandlerFunc(a.setup))
	mux.Handle("POST /api/login", a.sameOrigin(http.HandlerFunc(a.login)))
	mux.Handle("POST /api/logout", a.sameOrigin(http.HandlerFunc(a.logout)))
	api("GET /api/whoami", a.whoami)
	api("GET /api/overview", a.overview)
	api("GET /api/accounts", a.accounts)
	api("POST /api/accounts", a.addAccount)
	api("PATCH /api/accounts/{id}", a.updateAccount)
	api("DELETE /api/accounts/{id}", a.deleteAccount)
	api("POST /api/accounts/{id}/probe", a.probe)
	api("POST /api/accounts/{id}/use-card", a.useCard)
	api("POST /api/accounts/{id}/test", a.testAccount)
	api("GET /api/accounts/{id}/models", a.accountModels)
	api("POST /api/accounts/batch", a.batchAccounts)
	api("POST /api/accounts/check", a.check)
	api("POST /api/accounts/import", a.importAccounts)
	api("POST /api/accounts/import/preview", a.previewImport)
	api("POST /api/accounts/{id}/sync", a.syncAccount)
	api("POST /api/accounts/{id}/refresh", a.refreshAccount)
	api("GET /api/suggested-map", a.suggestMap)
	api("PUT /api/me/password", a.changeMyPassword)
	api("POST /api/oauth/start", a.oauthStart)
	api("POST /api/oauth/finish", a.oauthFinish)
	api("GET /api/requests", a.requests)
	api("GET /api/requests/{seq}", a.request)
	api("GET /api/dashboard", a.dashboard)
	api("GET /api/stats", a.stats)
	api("GET /api/availability", a.availability)
	a.pluginRoutes(api)
	a.routingRuleRoutes(api)
	a.systemRoutes(api)
	api("GET /api/users", a.users)
	api("POST /api/users", a.addUser)
	api("PATCH /api/users/{name}", a.updateUser)
	api("PUT /api/users/{name}/password", a.changePassword)
	api("DELETE /api/users/{name}", a.deleteUser)
	api("GET /api/keys", a.keys)
	api("POST /api/keys", a.addKey)
	api("PATCH /api/keys/{name}", a.updateKey)
	api("DELETE /api/keys/{name}", a.deleteKey)
	api("GET /api/config", a.config)
	api("GET /api/converters", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, convertersBody{Converters: append([]Converter{}, a.d.Converters...)})
	})
	api("GET /api/compile", func(w http.ResponseWriter, _ *http.Request) {
		if a.d.Compile == nil {
			writeError(w, http.StatusNotFound, "不支持在线安装")
			return
		}
		writeJSON(w, http.StatusOK, a.d.Compile())
	})
	mux.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, "接口不存在")
	})
	mux.HandleFunc("/", a.page)
	return mux
}

// pluginRoutes 登记插件管理的接口：插件列表、上传、卸载、装回、插件设置、同步模型清单。
func (a *Admin) pluginRoutes(api func(pattern string, h http.HandlerFunc)) {
	api("GET /api/plugins", a.plugins)
	api("POST /api/plugins", a.uploadPlugin)
	api("GET /api/plugins/log", a.pluginLog)
	api("GET /api/plugins/{name}", a.pluginDetailGet)
	api("DELETE /api/plugins/{name}", a.removePlugin)
	api("POST /api/plugins/{name}/install", a.installPlugin)
	api("PATCH /api/plugins/{name}", a.updatePlugin)
	api("GET /api/platforms", a.platforms)
	api("GET /api/harnesses", a.harnesses)
	api("PUT /api/plugins/{name}/settings", a.putSettings)
	api("POST /api/sync", a.sync)
	api("GET /api/client-updates", a.clientUpdates)
	api("PUT /api/client-updates", a.putClientUpdates)
	api("POST /api/client-updates/check", a.checkUpdates)
}

// notBuilt 是没构建网页时网页地址回的页面。
const notBuilt = `<!doctype html>
<html lang="zh-CN"><head><meta charset="utf-8"><title>rosetta 管理网页</title></head>
<body style="font-family: sans-serif; max-width: 40rem; margin: 4rem auto; line-height: 1.6">
<h1>管理网页还没构建</h1>
<p>这个 rosetta 程序编译时没有网页文件。在仓库根目录执行：</p>
<pre>scripts/build.sh</pre>
<p>它先构建网页（web/ 里 npm run build），再编译 rosetta。然后重启 rosetta serve。</p>
<p>管理接口 /api/ 和模型入口 /v1/ 不受影响，照常能用。</p>
</body></html>
`

// page 给网页文件。路径没有对应的文件时给 index.html：单页应用的路由用路径（例如 /keys），刷新哪一页都走这里。
// assets/ 下的文件名带内容 hash，可以长期缓存；index.html 每次都要重新验证。
func (a *Admin) page(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "网页只认 GET", http.StatusMethodNotAllowed)
		return
	}
	name := strings.TrimPrefix(r.URL.Path, "/")
	if name == "" || !fs.ValidPath(name) {
		name = "index.html"
	}
	b, err := fs.ReadFile(a.d.Files, name)
	if err != nil && name != "index.html" {
		name = "index.html"
		b, err = fs.ReadFile(a.d.Files, name)
	}
	if err != nil {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(notBuilt))
		return
	}
	if strings.HasPrefix(name, "assets/") {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(b))
}

var beijing = time.FixedZone("CST", 8*3600)

// stamp 把时刻写成带 +08:00 的 RFC 3339；零值写 null。
func stamp(t time.Time) *string {
	if t.IsZero() {
		return nil
	}
	s := t.In(beijing).Format(time.RFC3339)
	return &s
}

// stampText 把 catalog 写的北京时间文字（例如 2026-11-19 22:05:31）换成 RFC 3339；空串写 null。
func stampText(s string) *string {
	t, err := time.ParseInLocation(time.DateTime, s, beijing)
	if err != nil {
		return nil
	}
	return stamp(t)
}

// errorBody 是出错时的正文。
type errorBody struct {
	Error string `json:"error"`
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, errorBody{Error: msg})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// storeError 把存储的错误写成回复：没有回 404，已有回 409，别的回 500（详情只进日志）。
// what 是在做什么，例如“删除账号 cx01”，回复写成“删除账号 cx01 失败：…”；可以为空。
func (a *Admin) storeError(w http.ResponseWriter, what string, err error) {
	if what != "" {
		what += " 失败："
	}
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, what+err.Error())
	case errors.Is(err, store.ErrExists):
		writeError(w, http.StatusConflict, what+err.Error())
	default:
		a.d.Log.Warn("管理接口读写数据库出错", "what", what, "err", err)
		writeError(w, http.StatusInternalServerError, what+"数据库错误，详见日志")
	}
}
