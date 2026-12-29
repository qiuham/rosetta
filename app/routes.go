package app

import (
	"encoding/json"
	"net/http"
	"sort"
	"strconv"
	"time"

	"rosetta/catalog"
	"rosetta/core"
	"rosetta/sdk/convert"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/tokens"
)

// routes 是网关自己的地址：healthz、status、sync（应用路由：不发上游，不走尝试循环）。模型的入口、模型列表的地址由客户端
// 设置，在当前快照里（site）。这几个地址客户端不能占（reservedPaths）。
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

// localCount 在本阶段没有能转发计数请求的节点时执行。只用选中节点的模型映射和系统提示，
// 由核心统一处理鉴权、请求记录和错误回复，本地估算不占账号名额。
func localCount(en core.Client[ir.Request, ir.Event], nodes map[string]nodeInfo) core.LocalHandler {
	return func(req *core.Req, key, id string, out core.Out) (string, *core.Failure) {
		node := nodes[id]
		m, err := en.Decode(req)
		if err != nil {
			return key, &core.Failure{Status: http.StatusBadRequest, Code: core.CodeInvalidRequest, Message: err.Error()}
		}
		r := m.Clone()
		r.Model, _ = node.scope.Resolve(key)
		ir.ApplySystem(r, node.node.Opts.(interface{ CommonOptions() *llm.Common }).CommonOptions())
		n, err := tokens.Count(r)
		if err != nil {
			return r.Model, &core.Failure{Status: http.StatusServiceUnavailable, Code: core.CodeAPI, Message: "本地数 token 失败：" + err.Error()}
		}
		body := tokenCountBody(n)
		out.Head(http.StatusOK, core.Header{{Name: "Content-Type", Value: "application/json"}, {Name: "Content-Length", Value: strconv.Itoa(len(body))}})
		_ = out.Write(body)
		return r.Model, nil
	}
}

// models 是模型列表的地址（客户端设置的 models_paths，例 GET /v1/models；docs/plan-features.md 7.6）：要 key，不发上游。
// 几个客户端写了同一个地址时，按请求认是哪个客户端（convert.ModelLister.Match，例：带 anthropic-version 头是 Claude Code），
// 都不认时用声明的默认列表格式；写法、读密钥的位置都照它。
// 列表由规则允许的账号清单、白名单和精确别名合并，去重、按名字排；不列通配符。
func (g *Gateway) models(w http.ResponseWriter, r *http.Request, mcs []modelClient, t *entryTable) {
	mc := modelClientFor(mcs, core.HeaderOf(r.Header))
	key, _ := keyOf(r, mc.common)
	if _, msg, ok := authorized(g.roster(r.Context()), key); !ok {
		reject(w, mc.client, core.Failure{Status: http.StatusUnauthorized, Code: core.CodeAuth, Message: msg})
		return
	}
	seen := map[string]time.Time{}
	entry := ""
	for _, e := range t.entries {
		if e.Client == mc.name && t.ops[e.Path] == "" {
			entry = e.Path
			break
		}
	}
	caller := core.Caller{Harness: mc.name}
	for id, n := range t.nodes {
		if n.acct.Paused {
			continue
		}
		x, _ := n.node.Opts.(llm.RouteKeyExpander)
		for _, item := range n.scope.ListFor(mc.name, x) {
			if at, ok := seen[item.ID]; ok && !item.Created.After(at) {
				continue
			}
			rt, resolved, ok := t.view.MatchRoute(entry, caller, core.Inspect{RouteKey: item.ID})
			if ok && t.view.Accepts(rt, resolved, id) {
				seen[item.ID] = item.Created
			}
		}
	}
	list := make([]convert.Model, 0, len(seen))
	for id, at := range seen {
		list = append(list, convert.Model{ID: id, Created: at})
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
	Platforms []catalog.Report `json:"platforms"` // 每个平台的号的模型清单状态（不带清单本身）
	Usage     []usageItem      `json:"usage"`     // 每个号每个额度窗口的最新用量；数据库读不了时为空，日志里记 Warn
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
	b := statusBody{Version: st.Version, LastError: st.LastError, Cooldowns: []cooldownItem{}, Platforms: g.Catalog.Reports(false), Usage: []usageItem{}}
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
	Platforms []catalog.Report `json:"platforms"` // 带每个号的完整模型清单
}

func (g *Gateway) sync(w http.ResponseWriter, r *http.Request) {
	if _, msg, ok := authorized(g.roster(r.Context()), defaultKey(r)); !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": msg})
		return
	}
	reps, err := g.Catalog.Sync(r.Context(), r.URL.Query().Get("platform"))
	if err != nil { // 只有一种错：点名的平台不存在或不能同步
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, syncBody{Platforms: reps})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
