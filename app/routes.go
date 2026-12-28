package app

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"rosetta/catalog"
	"rosetta/config"
	"rosetta/core"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/plugin"
	"rosetta/store"
	"rosetta/tokens"
)

// routes 是网关自己的地址：healthz、status、sync（应用路由：不发上游，不走尝试循环）。模型的入口、模型列表的地址由客户端插件
// 设置，在当前快照里（site）。这几个地址客户端插件不能占（reservedPaths）。
func (g *Gateway) routes() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", g.healthz)
	mux.HandleFunc("GET /status", g.status)
	mux.HandleFunc("POST /sync", g.sync)
	return mux
}

// reject 用入口格式写一个错误回复（鉴权失败、请求不对）。
func reject(w http.ResponseWriter, en core.Client[ir.Request, ir.Event], f core.Failure) {
	o := &respOut{w: w}
	_ = en.Writer(core.Inspect{}).Fail(o, f)
	o.finish()
}

// count 答数 token 的入口 e（客户端转换器说是 count_tokens 操作的，例 Claude Code 的 POST /v1/messages/count_tokens；
// docs/plan-features.md 7.5）：有号能转给上游数（插件设置 count_tokens: upstream、吃 claude 格式的号）、且它接这个模型时
// 交给新核心转给上游（操作 count_tokens，只挑这些号），否则本地用 o200k 估。
// 本地估时先按排在最前的号（优先级最小）的选项换模型名、删系统提示（以前的入口规则）。
// 本地估记一行请求记录（账号为空）。
func (g *Gateway) count(w http.ResponseWriter, r *http.Request, e *core.Entry, coreH http.Handler) {
	start := time.Now()
	en := clientConvByName[e.Client].Client
	key, _ := keyOf(r, clientCommon(e.Opts))
	k, msg, ok := authorized(g.roster(r.Context()), key)
	if !ok {
		reject(w, en, core.Failure{Status: http.StatusUnauthorized, Code: core.CodeAuth, Message: msg})
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, g.Loader.Current().Limits.MaxBodyBytes))
	var tooBig *http.MaxBytesError
	switch {
	case errors.As(err, &tooBig):
		reject(w, en, core.Failure{Status: http.StatusRequestEntityTooLarge, Code: core.CodeTooLarge, Message: "请求体太大"})
		return
	case err != nil:
		g.log.Info("读请求体失败", "key", k.Name, "err", err)
		return
	}
	req := &core.Req{Method: r.Method, Path: r.URL.Path, RawQuery: r.URL.RawQuery, Header: core.HeaderOf(r.Header), Body: body, Opts: e.Opts}
	ins, err := en.Inspect(req)
	if err != nil {
		reject(w, en, core.Failure{Status: http.StatusBadRequest, Code: core.CodeInvalidRequest, Message: err.Error()})
		return
	}
	harness := g.harnessOf(e.Path, r)
	rt, ok := g.routeFor(e.Path, core.Caller{Name: k.Name, User: k.User, Harness: harness}, req, &ins)
	if !ok {
		reject(w, en, core.Failure{Status: http.StatusBadRequest, Code: core.CodeInvalidRequest, Message: g.noRoute(ins.RouteKey)})
		return
	}
	if rt.Attrs["count"] == config.CountUpstream {
		r.Body = io.NopCloser(bytes.NewReader(body))
		coreH.ServeHTTP(w, r)
		return
	}
	model, status := g.localCount(w, en, req, ins.RouteKey)
	ms := time.Since(start).Milliseconds()
	g.log.Info("数 token 结束", "model", model, "account", "", "status", status, "ms", ms)
	g.recorder.Record(store.RequestRecord{At: start, RequestID: newID(), Key: k.Name, User: k.User, Harness: harness, Model: model,
		Status: status, Millis: ms})
}

// newID 是请求编号：随机 16 个十六进制字符（同新核心的写法）。
func newID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// localCount 本地估，回 {"input_tokens":N}。返回换名以后的模型名和回给客户端的状态码。
func (g *Gateway) localCount(w http.ResponseWriter, en core.Client[ir.Request, ir.Event], req *core.Req, model string) (string, int) {
	m, err := en.Decode(req)
	if err != nil {
		reject(w, en, core.Failure{Status: http.StatusBadRequest, Code: core.CodeInvalidRequest, Message: err.Error()})
		return model, http.StatusBadRequest
	}
	r := m.Clone()
	if ns := g.candidates(model); len(ns) > 0 {
		if c, ok := ns[0].node.Opts.(interface{ CommonOptions() *llm.Common }); ok {
			model = c.CommonOptions().MapModel(model)
			r.Model = model
			ir.ApplySystem(r, c.CommonOptions())
		}
	}
	n, err := tokens.Count(r)
	if err != nil {
		reject(w, en, core.Failure{Status: http.StatusServiceUnavailable, Code: core.CodeAPI, Message: "本地数 token 失败：" + err.Error()})
		return model, http.StatusServiceUnavailable
	}
	b := tokenCountBody(n)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(b)
	return model, http.StatusOK
}

// models 是模型列表的地址（客户端插件设置的 models_paths，例 GET /v1/models；docs/plan-features.md 7.6）：要 key，不发上游。
// 几个客户端插件写了同一个地址时，按请求认是哪个客户端（plugin.ModelLister.Match，例：带 anthropic-version 头是 Claude Code），
// 都不认用第一个；写法、读密钥的位置都照它。
// 清单是每个号能接的模型名，去重、按名字排：没写模型白名单的号取它的清单（含 hide 的，去掉排除的）；
// 写了白名单的只列不带通配符的名字。
func (g *Gateway) models(w http.ResponseWriter, r *http.Request, mcs []modelClient) {
	mc := mcs[0]
	h := core.HeaderOf(r.Header)
	for _, c := range mcs {
		if c.lister.Match(h) {
			mc = c
			break
		}
	}
	key, _ := keyOf(r, mc.common)
	if _, msg, ok := authorized(g.roster(r.Context()), key); !ok {
		reject(w, mc.client, core.Failure{Status: http.StatusUnauthorized, Code: core.CodeAuth, Message: msg})
		return
	}
	seen := map[string]time.Time{}
	if m := g.nodes.Load(); m != nil {
		for _, n := range *m {
			c, ok := n.node.Opts.(interface{ CommonOptions() *llm.Common })
			if !ok {
				continue
			}
			if pats := c.CommonOptions().Models; len(pats) > 0 {
				for _, p := range pats {
					if _, ok := seen[p]; !ok && !strings.ContainsAny(p, "*?[") {
						seen[p] = time.Time{}
					}
				}
				continue
			}
			ids, at := g.Catalog.AccountModels(n.acct)
			for _, id := range ids {
				if at.After(seen[id]) && !globAny(c.CommonOptions().ExcludeModels, id) {
					seen[id] = at
				}
			}
		}
	}
	list := make([]plugin.Model, 0, len(seen))
	for id, at := range seen {
		list = append(list, plugin.Model{ID: id, Created: at})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(mc.lister.ModelList(list))
}

// health 是 /healthz 的正文。
type health struct {
	OK      bool  `json:"ok"`      // 最近一次加载配置成功
	Version int64 `json:"version"` // 当前生效的配置版本
}

func (g *Gateway) healthz(w http.ResponseWriter, _ *http.Request) {
	st := g.Loader.Status()
	writeJSON(w, http.StatusOK, health{OK: st.LastError == "", Version: st.Version})
}

// statusBody 是 /status 的正文。
type statusBody struct {
	Version   int64            `json:"version"`
	LastError string           `json:"last_error"` // 最近一次加载配置失败的原因；改好或改回以后清空
	Cooldowns []cooldownItem   `json:"cooldowns"`
	Plugins   []catalog.Report `json:"plugins"` // 每个插件的号的模型清单状态（不带清单本身）
	Usage     []usageItem      `json:"usage"`   // 每个号每个额度窗口的最新用量；数据库读不了时为空，日志里记 Warn
}

// usageItem 是一个号一个额度窗口的最新用量。
type usageItem struct {
	Account     string  `json:"account"`
	Scope       string  `json:"scope"`          // 管哪些模型：空是整个号；例 Antigravity 的“Gemini Models”、一个模型名
	Window      int     `json:"window_minutes"` // 300 是 5 小时，10080 是每周；0 表示上游没说
	UsedPercent float64 `json:"used_percent"`
	ResetAt     string  `json:"reset_at"` // 北京时间；不知道时为空
	SeenAt      string  `json:"seen_at"`  // 从哪个时刻的回复里看到的，北京时间
}

type cooldownItem struct {
	Account string `json:"account"`
	Model   string `json:"model,omitempty"` // 只冷却这个模型时写模型名；整个号时为空
	Until   string `json:"until"`           // 北京时间，例如 2026-11-28 02:17:30
	Left    string `json:"left"`            // 还要等多久，例如 191h59m30s
	Reason  string `json:"reason"`
	Rule    string `json:"rule"`
}

// beijingTime 写成北京时间，例如 2026-11-28 02:17:30；零值写空串。
func beijingTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.In(beijing).Format(time.DateTime)
}

func (g *Gateway) status(w http.ResponseWriter, r *http.Request) {
	if _, msg, ok := authorized(g.roster(r.Context()), defaultKey(r)); !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": msg})
		return
	}
	st := g.Loader.Status()
	b := statusBody{Version: st.Version, LastError: st.LastError, Cooldowns: []cooldownItem{}, Plugins: g.Catalog.Reports(false), Usage: []usageItem{}}
	now := g.Pool.Now()
	for _, c := range g.Pool.Active() {
		b.Cooldowns = append(b.Cooldowns, cooldownItem{Account: c.Account, Model: c.Model, Until: beijingTime(c.Until),
			Left: c.Until.Sub(now).Round(time.Second).String(), Reason: string(c.Reason), Rule: c.Rule})
	}
	us, err := g.Store.Usage(r.Context())
	if err != nil {
		g.log.Warn("读不了数据库里的用量", "err", err)
	}
	for _, u := range us {
		b.Usage = append(b.Usage, usageItem{Account: u.Account, Scope: u.Scope, Window: u.Minutes, UsedPercent: u.UsedPercent,
			ResetAt: beijingTime(u.ResetAt), SeenAt: beijingTime(u.SeenAt)})
	}
	writeJSON(w, http.StatusOK, b)
}

// syncBody 是 POST /sync 的正文。
type syncBody struct {
	Plugins []catalog.Report `json:"plugins"` // 带每个号的完整模型清单
}

func (g *Gateway) sync(w http.ResponseWriter, r *http.Request) {
	if _, msg, ok := authorized(g.roster(r.Context()), defaultKey(r)); !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": msg})
		return
	}
	reps, err := g.Catalog.Sync(r.Context(), r.URL.Query().Get("plugin"))
	if err != nil { // 只有一种错：点名的插件不存在或不能同步
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, syncBody{Plugins: reps})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
