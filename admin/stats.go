package admin

// 统计接口：总览、仪表盘、按维度统计、可用率。数都从请求记录现算（store.CountRequests），不另存汇总表。
// 结局和可用率的口径见 store.Outcome。

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"rosetta/store"
)

// countsBody 是一段时间里的计数（contract 的 Counts）。
type countsBody struct {
	Requests int                   `json:"requests"`
	Outcomes map[store.Outcome]int `json:"outcomes"`     // 六种结局都在，没有的是 0
	Rate     *float64              `json:"success_rate"` // ok ÷ (ok + upstream_error + no_account)；分母为 0 时 null
	Tokens   tokensBody            `json:"tokens"`
}

// tokensBody 是 token 数和缓存命中率（contract 的 Tokens）。拿不到用量的请求不算进去。
type tokensBody struct {
	Input      int64    `json:"input"`       // 未缓存输入
	CacheRead  int64    `json:"cache_read"`  // 缓存读取
	CacheWrite int64    `json:"cache_write"` // 缓存写入
	Output     int64    `json:"output"`
	Total      int64    `json:"total"`    // 4 个数的和
	HitRate    *float64 `json:"hit_rate"` // 缓存命中率（store.Tokens.HitRate）；没有输入时 null
}

func newTokensBody(t store.Tokens) tokensBody {
	b := tokensBody{Input: t.Input, CacheRead: t.CacheRead, CacheWrite: t.CacheWrite, Output: t.Output,
		Total: t.Input + t.CacheRead + t.CacheWrite + t.Output}
	if r, ok := t.HitRate(); ok {
		b.HitRate = &r
	}
	return b
}

// tally 累加计数。
type tally struct {
	n      int
	by     map[store.Outcome]int
	millis int64
	last   time.Time
	tokens store.Tokens
}

func (t *tally) add(c store.RequestCount) {
	if t.by == nil {
		t.by = map[store.Outcome]int{}
	}
	t.n += c.N
	t.by[c.Outcome] += c.N
	t.millis += c.Millis
	t.tokens.Add(c.Tokens)
	if c.Last.After(t.last) {
		t.last = c.Last
	}
}

func (t *tally) merge(o tally) {
	t.n += o.n
	t.millis += o.millis
	t.tokens.Add(o.tokens)
	for k, v := range o.by {
		if t.by == nil {
			t.by = map[store.Outcome]int{}
		}
		t.by[k] += v
	}
	if o.last.After(t.last) {
		t.last = o.last
	}
}

// counted 是能算进可用率的请求数。
func (t *tally) counted() int {
	return t.by[store.OutcomeOK] + t.by[store.OutcomeUpstreamError] + t.by[store.OutcomeNoAccount]
}

// rate 是可用率；没有能算的请求时是 nil。
func (t *tally) rate() *float64 {
	n := t.counted()
	if n == 0 {
		return nil
	}
	r := float64(t.by[store.OutcomeOK]) / float64(n)
	return &r
}

func (t *tally) body() countsBody {
	b := countsBody{Requests: t.n, Outcomes: map[store.Outcome]int{}, Rate: t.rate(), Tokens: newTokensBody(t.tokens)}
	for _, o := range store.Outcomes {
		b.Outcomes[o] = t.by[o]
	}
	return b
}

// window 是一段统计时间：[from, to)，按 step 分段，第 0 段从 from 起。
type window struct {
	from, to time.Time
	step     time.Duration
}

// slots 是几段；最后一段不满也算一段。
func (w window) slots() int { return int((w.to.Sub(w.from) + w.step - 1) / w.step) }

// query 是这段时间按 by 分组的计数条件。
func (w window) query(f store.RequestFilter, by store.Dim) store.RequestCountQuery {
	f.From, f.To = w.from, w.to
	return store.RequestCountQuery{RequestFilter: f, Origin: w.from, Step: w.step, By: by}
}

// midnight 是 t 那天北京时间 0 点。
func midnight(t time.Time) time.Time {
	b := t.In(beijing)
	return time.Date(b.Year(), b.Month(), b.Day(), 0, 0, 0, 0, beijing)
}

// rangeWindow 是 range 参数的时间：today 是今天 0 点起 24 段每小时；7d、30d 是到今天为止 7、30 天，每天一段（北京时间）。
func rangeWindow(rng string, now time.Time) (window, bool) {
	day := 24 * time.Hour
	m := midnight(now)
	switch rng {
	case "today":
		return window{m, m.Add(day), time.Hour}, true
	case "7d":
		return window{m.Add(-6 * day), m.Add(day), day}, true
	case "30d":
		return window{m.Add(-29 * day), m.Add(day), day}, true
	}
	return window{}, false
}

// viewer 是这个请求登录的用户和他是不是管理员。
func (a *Admin) viewer(w http.ResponseWriter, r *http.Request) (string, bool, bool) {
	name := currentUser(r)
	u, err := a.d.Store.User(r.Context(), name)
	if err != nil {
		a.storeError(w, "查询当前用户", err)
		return "", false, false
	}
	return name, u.Admin, true
}

// adminOnly 在当前用户不是管理员时回 403，返回 false。
func (a *Admin) adminOnly(w http.ResponseWriter, r *http.Request) bool {
	_, admin, ok := a.viewer(w, r)
	if ok && !admin {
		writeError(w, http.StatusForbidden, "仅管理员可查看")
		return false
	}
	return ok
}

// overviewBody 是 GET /api/overview 的正文。
type overviewBody struct {
	Accounts int `json:"accounts"` // 号数
	Enabled  int `json:"enabled"`  // 启用的号数
	Cooling  int `json:"cooling"`  // 在冷却的号数
	// Today 是今天（北京时间 0 点到现在）的请求数和失败数。失败是状态码不在 200 到 299 之间（含客户端断开的 0）。
	Today bucket `json:"today"`
	// Hourly 是最近 24 小时按小时的请求数和失败数，24 段，旧的在前；最后一段是当前这个小时（还没过完）。
	Hourly []bucket `json:"hourly"`
}

type bucket struct {
	From   *string `json:"from"`
	Total  int     `json:"total"`
	Failed int     `json:"failed"`
}

func (a *Admin) overview(w http.ResponseWriter, r *http.Request) {
	if !a.adminOnly(w, r) {
		return
	}
	ctx := r.Context()
	now := a.d.Now()
	accts, err := store.AccountStatuses(ctx, a.d.Store, now)
	if err != nil {
		a.storeError(w, "读取账号", err)
		return
	}
	b := overviewBody{Accounts: len(accts), Hourly: []bucket{}}
	for _, s := range accts {
		if s.Enabled {
			b.Enabled++
		}
		if s.Cooldown != nil {
			b.Cooling++
		}
	}
	m := midnight(now)
	hw := window{now.Truncate(time.Hour).Add(-23 * time.Hour), now.Truncate(time.Hour).Add(time.Hour), time.Hour}
	from := m
	if hw.from.Before(m) {
		from = hw.from
	}
	cs, err := a.d.Store.CountRequests(ctx, store.RequestCountQuery{RequestFilter: store.RequestFilter{From: from, To: hw.to},
		Origin: from, Step: time.Hour})
	if err != nil {
		a.storeError(w, "统计请求", err)
		return
	}
	b.Today.From = stamp(m)
	hours := make([]bucket, hw.slots())
	for i := range hours {
		hours[i].From = stamp(hw.from.Add(time.Duration(i) * time.Hour))
	}
	for _, c := range cs {
		at := from.Add(time.Duration(c.Slot) * time.Hour)
		failed := 0
		if c.Status < 200 || c.Status > 299 {
			failed = c.N
		}
		if !at.Before(m) {
			b.Today.Total += c.N
			b.Today.Failed += failed
		}
		if i := int(at.Sub(hw.from) / time.Hour); i >= 0 && i < len(hours) {
			hours[i].Total += c.N
			hours[i].Failed += failed
		}
	}
	b.Hourly = hours
	writeJSON(w, http.StatusOK, b)
}

// dashboardBody 是 GET /api/dashboard 的正文。
type dashboardBody struct {
	Range       string          `json:"range"`
	From        *string         `json:"from"`
	To          *string         `json:"to"`
	Accounts    dashAccounts    `json:"accounts"`
	Counts      countsBody      `json:"counts"`
	Previous    countsBody      `json:"previous"` // 上一段同样长的时间
	Models      dashModels      `json:"models"`
	Traffic     dashTraffic     `json:"traffic"`
	Performance performanceBody `json:"performance"` // 选中的时间范围里成功请求的性能
	Series      []seriesPoint   `json:"series"`      // today 每小时，7d、30d 每天
}

type dashAccounts struct {
	Total   int `json:"total"`
	Enabled int `json:"enabled"`
	// Problem 是有问题的号：凭据不是 ok，或在冷却，或最近 1 小时失败（upstream_error、quota）过半。
	Problem int `json:"problem"`
}

type dashModels struct {
	Listed int `json:"listed"` // 各号模型清单的并集有几个模型
	Used   int `json:"used"`   // 这段时间用到几个（按客户端要的模型名）
}

type dashTraffic struct {
	RequestsPerMin float64 `json:"requests_per_min"` // 最近 1 小时平均每分钟几个请求
	TokensPerMin   float64 `json:"tokens_per_min"`   // 最近 1 小时平均每分钟多少 token（输入、输出、缓存读写合计）
}

type seriesPoint struct {
	From        *string         `json:"from"`
	Counts      countsBody      `json:"counts"`
	Performance performanceBody `json:"performance"` // 这一段成功请求的性能
}

// apiError 是要原样回给客户端的错误：状态码和说明。别的错误按读写数据库出错回（storeError）。
type apiError struct {
	status int
	msg    string
}

func (e *apiError) Error() string { return e.msg }

func badRequest(msg string) error { return &apiError{http.StatusBadRequest, msg} }

// reply 回正文 b；err 不为空时回错误。what 是在做什么，进日志。
func (a *Admin) reply(w http.ResponseWriter, what string, b any, err error) {
	var ae *apiError
	switch {
	case errors.As(err, &ae):
		writeError(w, ae.status, ae.msg)
	case err != nil:
		a.storeError(w, what, err)
	default:
		writeJSON(w, http.StatusOK, b)
	}
}

// sum 把几组计数加起来。
func sum(cs []store.RequestCount) tally {
	var t tally
	for _, c := range cs {
		t.add(c)
	}
	return t
}

func (a *Admin) dashboard(w http.ResponseWriter, r *http.Request) {
	if !a.adminOnly(w, r) {
		return
	}
	b, err := a.dashboardOf(r, r.URL.Query().Get("range"))
	a.reply(w, "读取仪表盘", b, err)
}

func (a *Admin) dashboardOf(r *http.Request, rng string) (dashboardBody, error) {
	ctx, now := r.Context(), a.d.Now()
	win, ok := rangeWindow(rng, now)
	if !ok {
		return dashboardBody{}, badRequest("range 要写 today、7d 或 30d")
	}
	b := dashboardBody{Range: rng, From: stamp(win.from), To: stamp(win.to)}
	cur, err := a.d.Store.CountRequests(ctx, win.query(store.RequestFilter{}, store.DimModel))
	if err != nil {
		return b, err
	}
	total := sum(cur)
	b.Counts, b.Models.Used = total.body(), len(groupSlots(cur, win.slots()))
	series := make([]tally, win.slots())
	for _, c := range cur {
		series[c.Slot].add(c)
	}
	metrics, err := a.d.Store.RequestMetrics(ctx, store.RequestMetricsQuery{RequestFilter: store.RequestFilter{From: win.from, To: win.to},
		Origin: win.from, Step: win.step})
	if err != nil {
		return b, err
	}
	seriesPerf := make([]performanceBody, win.slots())
	for i := range metrics.Groups {
		if m := &metrics.Groups[i]; m.Slot >= 0 && m.Slot < len(seriesPerf) {
			seriesPerf[m.Slot] = newPerformanceBody(m)
		}
	}
	for i, s := range series {
		b.Series = append(b.Series, seriesPoint{From: stamp(win.from.Add(time.Duration(i) * win.step)), Counts: s.body(), Performance: seriesPerf[i]})
	}
	b.Performance = newPerformanceBody(metrics.Total)
	span := win.to.Sub(win.from)
	prev, err := a.d.Store.CountRequests(ctx, store.RequestCountQuery{RequestFilter: store.RequestFilter{From: win.from.Add(-span), To: win.from}})
	if err != nil {
		return b, err
	}
	pt := sum(prev)
	b.Previous = pt.body()
	if b.Accounts, b.Traffic, err = a.lastHour(r, now); err != nil {
		return b, err
	}
	b.Models.Listed = a.listedModels()
	return b, nil
}

// lastHour 是号数、有问题的号数（按最近 1 小时的失败算）和最近 1 小时每分钟的请求数。
func (a *Admin) lastHour(r *http.Request, now time.Time) (dashAccounts, dashTraffic, error) {
	var ac dashAccounts
	var tr dashTraffic
	hour, err := a.d.Store.CountRequests(r.Context(), store.RequestCountQuery{RequestFilter: store.RequestFilter{From: now.Add(-time.Hour),
		To: now.Add(time.Millisecond)}, By: store.DimAccount})
	if err != nil {
		return ac, tr, err
	}
	failed, done := map[string]int{}, map[string]int{}
	lt := sum(hour)
	tr.RequestsPerMin = float64(lt.n) / 60
	// 每分钟 token：沿用统计里 token 的四类合计（输入、输出、缓存读写），和 Counts.tokens.total 同口径。
	tr.TokensPerMin = float64(lt.tokens.Input+lt.tokens.CacheRead+lt.tokens.CacheWrite+lt.tokens.Output) / 60
	for _, c := range hour {
		switch c.Outcome {
		case store.OutcomeUpstreamError, store.OutcomeQuota:
			failed[c.Group] += c.N
			done[c.Group] += c.N
		case store.OutcomeOK:
			done[c.Group] += c.N
		}
	}
	accts, err := store.AccountStatuses(r.Context(), a.d.Store, now)
	if err != nil {
		return ac, tr, err
	}
	for _, s := range accts {
		ac.Total++
		if s.Enabled {
			ac.Enabled++
		}
		if s.CredState != store.StateOK || s.Cooldown != nil || 2*failed[s.ID] > done[s.ID] {
			ac.Problem++
		}
	}
	return ac, tr, nil
}

// listedModels 是各号模型清单的并集有几个模型。
func (a *Admin) listedModels() int {
	listed := map[string]bool{}
	for _, rep := range a.d.Catalog.Reports(true) {
		for _, ar := range rep.Accounts {
			for _, m := range ar.Models {
				listed[m.Slug] = true
			}
		}
	}
	return len(listed)
}

// statsBody 是 GET /api/stats 的正文。
type statsBody struct {
	By          string           `json:"by"`
	From        *string          `json:"from"`
	To          *string          `json:"to"`
	Rows        []statsRow       `json:"rows"`
	Others      *countsBody      `json:"others"` // limit 以外的合计；没有时 null
	Total       countsBody       `json:"total"`
	Performance *performanceBody `json:"performance,omitempty"` // 只在 metrics=1 时给（整段成功请求的性能）
}

type statsRow struct {
	Key         string           `json:"key"` // 按时间分时是那一段开始的时刻（RFC 3339）
	Counts      countsBody       `json:"counts"`
	LastUsed    *string          `json:"last_used_at"`
	Performance *performanceBody `json:"performance,omitempty"` // 只在 metrics=1 时给
}

// statsDims 是 by 参数能写的分组列；hour、day 按时间分。
var statsDims = map[string]store.Dim{"platform": store.DimPlatform, "model": store.DimModel, "account": store.DimAccount,
	"user": store.DimUser, "key": store.DimKey, "hour": store.DimNone, "day": store.DimNone}

// 统计的上限：limit 默认 100、最多 1000；按小时分最多 31 天，按天分最多 400 天。
const (
	statsLimit    = 100
	statsMaxLimit = 1000
	maxHourSlots  = 31 * 24
	maxDaySlots   = 400
)

// stats 按一列分组统计请求。参数：range（today、7d、30d）或 from、to（RFC 3339，整点）；by；
// 过滤 platform、model、account、user、key；limit。普通用户只看自己的：强制 user=自己，不能按 user、account、platform 分，
// 写了 account、platform 过滤也不管。
func (a *Admin) stats(w http.ResponseWriter, r *http.Request) {
	me, admin, ok := a.viewer(w, r)
	if !ok {
		return
	}
	sq, err := parseStatsQuery(r, me, admin, a.d.Now())
	if err != nil {
		a.reply(w, "", nil, err)
		return
	}
	cs, err := a.d.Store.CountRequests(r.Context(), sq.q)
	if err != nil {
		a.reply(w, "统计请求", nil, err)
		return
	}
	b := sq.body(cs)
	if sq.metrics {
		res, err := a.d.Store.RequestMetrics(r.Context(), store.RequestMetricsQuery{RequestFilter: sq.q.RequestFilter,
			Origin: sq.q.Origin, Step: sq.q.Step, By: sq.q.By})
		if err != nil {
			a.reply(w, "统计请求性能", nil, err)
			return
		}
		sq.attachPerformance(&b, res.Groups)
		p := newPerformanceBody(res.Total)
		b.Performance = &p
	}
	a.reply(w, "统计请求", b, nil)
}

// statsQuery 是读好的 /stats 参数。
type statsQuery struct {
	by      string
	q       store.RequestCountQuery
	win     window // 按 hour、day 分时 step 大于 0，from 是第 0 段的开始
	limit   int
	metrics bool // 带上 performance（成功请求的首字、耗时、速度）
}

func parseStatsQuery(r *http.Request, me string, admin bool, now time.Time) (statsQuery, error) {
	v := r.URL.Query()
	sq := statsQuery{by: v.Get("by"), limit: statsLimit}
	dim, ok := statsDims[sq.by]
	if !ok {
		return sq, badRequest("by 要写 platform、model、account、user、key、hour 或 day")
	}
	f := store.RequestFilter{Platform: v.Get("platform"), Model: v.Get("model"), Account: v.Get("account"), User: v.Get("user"), Key: v.Get("key")}
	if !admin {
		if dim == store.DimUser || dim == store.DimAccount || dim == store.DimPlatform {
			return sq, &apiError{http.StatusForbidden, "普通用户只能按 key、model、hour、day 看自己的"}
		}
		f.User, f.Account, f.Platform = me, "", ""
	}
	win, err := statsWindow(v.Get("range"), v.Get("from"), v.Get("to"), now)
	if err != nil {
		return sq, badRequest(err.Error())
	}
	if s := v.Get("limit"); s != "" {
		if sq.limit, err = strconv.Atoi(s); err != nil || sq.limit < 1 || sq.limit > statsMaxLimit {
			return sq, badRequest(fmt.Sprintf("limit 要写 1 到 %d", statsMaxLimit))
		}
	}
	switch v.Get("metrics") {
	case "":
	case "1":
		sq.metrics = true
	default:
		return sq, badRequest("metrics 要写 1")
	}
	sq.q = store.RequestCountQuery{RequestFilter: f, By: dim}
	sq.q.From, sq.q.To = win.from, win.to
	maxSlots := map[string]int{"hour": maxHourSlots, "day": maxDaySlots}[sq.by]
	switch sq.by {
	case "hour":
		win.step = time.Hour
	case "day":
		win.step = 24 * time.Hour
		win.from = midnight(win.from) // 按北京时间的天分；第 0 段从 from 那天 0 点起
	}
	if win.step > 0 {
		if win.slots() > maxSlots {
			return sq, badRequest(fmt.Sprintf("时间太长：按小时最多 %d 天，按天最多 %d 天", maxHourSlots/24, maxDaySlots))
		}
		sq.q.Origin, sq.q.Step = win.from, win.step
	}
	if sq.metrics && win.to.Sub(win.from) > maxDaySlots*24*time.Hour {
		return sq, badRequest(fmt.Sprintf("metrics=1 时间最长 %d 天", maxDaySlots))
	}
	sq.win = win
	return sq, nil
}

// body 把计数写成 /stats 的正文。按时间分：每段一行，没有请求的段也在，按时间先后，不截；
// 按列分：按请求数倒序（一样多按名字），limit 以外的合进 others。
func (sq statsQuery) body(cs []store.RequestCount) statsBody {
	// 分成平台、账号时，选号前就失败的请求、本地数 token 的请求没有平台和账号，不算进这两个分布（可用性状态条也是这个口径）。
	if sq.q.By == store.DimPlatform || sq.q.By == store.DimAccount {
		cs = slices.DeleteFunc(cs, func(c store.RequestCount) bool { return c.Group == "" })
	}
	b := statsBody{By: sq.by, From: stamp(sq.q.From), To: stamp(sq.q.To), Rows: []statsRow{}}
	total := sum(cs)
	b.Total = total.body()
	groups := map[string]*tally{}
	var keys []string
	key := func(c store.RequestCount) string { return c.Group }
	if sq.win.step > 0 {
		for i := range sq.win.slots() {
			keys = append(keys, *stamp(sq.win.from.Add(time.Duration(i) * sq.win.step)))
			groups[keys[i]] = &tally{}
		}
		slotKeys := slices.Clone(keys)
		key = func(c store.RequestCount) string { return slotKeys[c.Slot] }
	}
	for _, c := range cs {
		k := key(c)
		if groups[k] == nil {
			groups[k] = &tally{}
			keys = append(keys, k)
		}
		groups[k].add(c)
	}
	if sq.win.step == 0 {
		slices.SortFunc(keys, func(x, y string) int { return cmp.Or(groups[y].n-groups[x].n, cmp.Compare(x, y)) })
		if len(keys) > sq.limit {
			var o tally
			for _, k := range keys[sq.limit:] {
				o.merge(*groups[k])
			}
			ob := o.body()
			b.Others, keys = &ob, keys[:sq.limit]
		}
	}
	for _, k := range keys {
		b.Rows = append(b.Rows, statsRow{Key: k, Counts: groups[k].body(), LastUsed: stamp(groups[k].last)})
	}
	return b
}

// attachPerformance 把 RequestMetrics 按分组/时间槽挂到 /stats 的行上。平台、账号维度和 Counts 一样跳过空分组；
// 没有成功请求的行不挂（前端显示 —）。limit 以外的 others 不挂性能（分位不能从各组再合并）。
func (sq statsQuery) attachPerformance(b *statsBody, ms []store.RequestMetrics) {
	byKey := map[string]performanceBody{}
	for i := range ms {
		m := ms[i]
		if (sq.q.By == store.DimPlatform || sq.q.By == store.DimAccount) && m.Group == "" {
			continue
		}
		key := m.Group
		if sq.win.step > 0 {
			if m.Slot < 0 || m.Slot >= sq.win.slots() {
				continue
			}
			key = *stamp(sq.win.from.Add(time.Duration(m.Slot) * sq.win.step))
		}
		byKey[key] = newPerformanceBody(&m)
	}
	for i := range b.Rows {
		if p, ok := byKey[b.Rows[i].Key]; ok {
			pp := p
			b.Rows[i].Performance = &pp
		}
	}
}

// statsWindow 读统计的时间：写 range 用 range；否则 from、to 都要写，是整点，from 早于 to。
func statsWindow(rng, from, to string, now time.Time) (window, error) {
	if rng != "" {
		w, ok := rangeWindow(rng, now)
		if !ok {
			return w, errors.New("range 要写 today、7d 或 30d")
		}
		w.step = 0
		return w, nil
	}
	f, err := parseTime(from)
	if err != nil {
		return window{}, fmt.Errorf("from %w", err)
	}
	t, err := parseTime(to)
	if err != nil {
		return window{}, fmt.Errorf("to %w", err)
	}
	if f.IsZero() || t.IsZero() || !t.After(f) || !f.Truncate(time.Hour).Equal(f) || !t.Truncate(time.Hour).Equal(t) {
		return window{}, errors.New("要写 range，或者 from、to 都写（整点，from 早于 to）")
	}
	return window{from: f, to: t}, nil
}

// availabilityBody 是 GET /api/availability 的正文。
type availabilityBody struct {
	Span string            `json:"span"`
	Rows []availabilityRow `json:"rows"`
	// Accounts 只在 by=account 时有（这时 Rows 是空的）：每个号一行，账号页的卡片画状态条（用户 11-29 定，照 CPA 账号卡片的“请求”）。
	Accounts []accountSlots `json:"accounts,omitempty"`
}

type accountSlots struct {
	Account string     `json:"account"`
	Rate    *float64   `json:"rate"`
	OK      int        `json:"ok"`     // 整段成功的请求数
	Failed  int        `json:"failed"` // 整段算进可用率、没成功的请求数
	Slots   []slotBody `json:"slots"`
}

type availabilityRow struct {
	Platform string       `json:"platform"`
	Rate     *float64     `json:"rate"`
	Slots    []slotBody   `json:"slots"`
	Models   []modelSlots `json:"models,omitempty"` // 只在带 platform 参数时有
}

type modelSlots struct {
	Model string     `json:"model"`
	Rate  *float64   `json:"rate"`
	Slots []slotBody `json:"slots"`
}

// slotBody 是状态条的一根。
type slotBody struct {
	From       *string      `json:"from"`
	Counted    int          `json:"counted"` // 能算进可用率的请求数
	OK         int          `json:"ok"`
	Rate       *float64     `json:"rate"`
	Level      string       `json:"level"` // ok（≥99%）、degraded（95% 到 99%）、down（<95%）、none（没有能算的请求）
	Quota      int          `json:"quota"`
	ClientGone int          `json:"client_gone"`
	TopErrors  []errorCount `json:"top_errors"`
}

// errorCount 是一种错误的次数。code 是回给客户端的状态码（例 502、503）；流开始后上游出错写 stream_failed。
type errorCount struct {
	Code  string `json:"code"`
	Count int    `json:"count"`
}

// level 是状态条的颜色档，阈值照 contract（web-v2 10.5）。
func level(rate *float64) string {
	switch {
	case rate == nil:
		return "none"
	case *rate >= 0.99:
		return "ok"
	case *rate >= 0.95:
		return "degraded"
	}
	return "down"
}

// availability 是每个平台的可用率状态条（按请求记录里最后一次尝试的号的平台分；用户 11-27 定：插件只在插件页出现）。
// span=90d：90 根，每根一天（北京时间），最右边是今天；span=24h：24 根，每根一小时，最右边是现在这个小时。
// 带 platform 时只回这个平台，models 是它这段时间用过的每个模型。只用真实请求算，不发探测；口径见 store.Outcome。
// 行是本程序加载了的插件的平台里、现在有号或这段时间有请求的那些，按插件的 Order、插件里平台的先后排。
// 没有号可用（一次都没试）的请求没有平台，不算在任何一行里。
func (a *Admin) availability(w http.ResponseWriter, r *http.Request) {
	if !a.adminOnly(w, r) {
		return
	}
	b, err := a.availabilityOf(r)
	a.reply(w, "统计可用性", b, err)
}

func (a *Admin) availabilityOf(r *http.Request) (availabilityBody, error) {
	v := r.URL.Query()
	b := availabilityBody{Span: v.Get("span"), Rows: []availabilityRow{}}
	win, err := spanWindow(b.Span, a.d.Now())
	if err != nil {
		return b, err
	}
	if v.Get("by") == "account" {
		return a.accountAvailability(r.Context(), b, win)
	}
	only := v.Get("platform")
	pfs := a.catalog()
	if only != "" && !slices.ContainsFunc(pfs, func(p PlatformDoc) bool { return p.Name == only }) {
		return b, &apiError{http.StatusNotFound, "平台 " + only + " 不存在"}
	}
	cs, err := a.d.Store.CountRequests(r.Context(), win.query(store.RequestFilter{Platform: only}, store.DimPlatform))
	if err != nil {
		return b, err
	}
	byPlatform := groupSlots(cs, win.slots())
	shown, err := a.shownPlatforms(r.Context(), pfs, only, byPlatform)
	if err != nil {
		return b, err
	}
	for _, p := range shown {
		row := availabilityRow{Platform: p}
		row.Rate, row.Slots = slotsBody(byPlatform[p], win)
		b.Rows = append(b.Rows, row)
	}
	if only == "" {
		return b, nil
	}
	cs, err = a.d.Store.CountRequests(r.Context(), win.query(store.RequestFilter{Platform: only}, store.DimModel))
	if err != nil {
		return b, err
	}
	byModel := groupSlots(cs, win.slots())
	b.Rows[0].Models = []modelSlots{}
	for _, m := range slices.Sorted(maps.Keys(byModel)) {
		ms := modelSlots{Model: m}
		ms.Rate, ms.Slots = slotsBody(byModel[m], win)
		b.Rows[0].Models = append(b.Rows[0].Models, ms)
	}
	return b, nil
}

// accountAvailability 是每个号的状态条（by=account）：现在有的号都列，按名字排，按请求记录里最后一次尝试的号算。
func (a *Admin) accountAvailability(ctx context.Context, b availabilityBody, win window) (availabilityBody, error) {
	accts, err := a.d.Store.Accounts(ctx)
	if err != nil {
		return b, err
	}
	cs, err := a.d.Store.CountRequests(ctx, win.query(store.RequestFilter{}, store.DimAccount))
	if err != nil {
		return b, err
	}
	byAccount := groupSlots(cs, win.slots())
	b.Accounts = make([]accountSlots, 0, len(accts))
	for _, ac := range accts {
		row := accountSlots{Account: ac.ID}
		row.Rate, row.Slots = slotsBody(byAccount[ac.ID], win)
		for _, sl := range row.Slots {
			row.OK += sl.OK
			row.Failed += sl.Counted - sl.OK
		}
		b.Accounts = append(b.Accounts, row)
	}
	slices.SortFunc(b.Accounts, func(x, y accountSlots) int { return strings.Compare(x.Account, y.Account) })
	return b, nil
}

// shownPlatforms 是可用性列哪几个平台（照 pfs 的先后）：写了 only 只列它；否则列现在有号的、这段时间有请求的。
func (a *Admin) shownPlatforms(ctx context.Context, pfs []PlatformDoc, only string, counted map[string][][]store.RequestCount) ([]string, error) {
	accts, err := a.d.Store.Accounts(ctx)
	if err != nil {
		return nil, err
	}
	has := map[string]bool{}
	for _, ac := range accts {
		has[ac.Platform] = true
	}
	var out []string
	for _, p := range pfs {
		if (only != "" && p.Name == only) || (only == "" && (has[p.Name] || counted[p.Name] != nil)) {
			out = append(out, p.Name)
		}
	}
	return out, nil
}

// spanWindow 是 span 参数的时间：90d 是到今天为止 90 天，每天一段；24h 是到现在这个小时为止 24 小时，每小时一段。
func spanWindow(span string, now time.Time) (window, error) {
	switch span {
	case "90d":
		m := midnight(now)
		return window{m.Add(-89 * 24 * time.Hour), m.Add(24 * time.Hour), 24 * time.Hour}, nil
	case "24h":
		h := now.Truncate(time.Hour)
		return window{h.Add(-23 * time.Hour), h.Add(time.Hour), time.Hour}, nil
	}
	return window{}, badRequest("span 要写 90d 或 24h")
}

// groupSlots 把计数按组、按段分开：组 → 第几段 → 这一段的计数。
func groupSlots(cs []store.RequestCount, n int) map[string][][]store.RequestCount {
	out := map[string][][]store.RequestCount{}
	for _, c := range cs {
		if c.Slot < 0 || c.Slot >= n {
			continue
		}
		g := out[c.Group]
		if g == nil {
			g = make([][]store.RequestCount, n)
			out[c.Group] = g
		}
		g[c.Slot] = append(g[c.Slot], c)
	}
	return out
}

// slotsBody 把一组的每段计数写成状态条，返回整段的可用率和每一根。slots 为 nil 时每根都是 none。
func slotsBody(slots [][]store.RequestCount, win window) (*float64, []slotBody) {
	var all tally
	out := make([]slotBody, win.slots())
	for i := range out {
		var t tally
		errs := map[string]int{}
		if slots != nil {
			for _, c := range slots[i] {
				t.add(c)
				if c.Outcome == store.OutcomeUpstreamError || c.Outcome == store.OutcomeNoAccount {
					code := strconv.Itoa(c.Status)
					if c.Status < 400 {
						code = "stream_failed"
					}
					errs[code] += c.N
				}
			}
		}
		all.merge(t)
		rate := t.rate()
		out[i] = slotBody{From: stamp(win.from.Add(time.Duration(i) * win.step)), Counted: t.counted(), OK: t.by[store.OutcomeOK],
			Rate: rate, Level: level(rate), Quota: t.by[store.OutcomeQuota], ClientGone: t.by[store.OutcomeClientGone], TopErrors: topErrors(errs)}
	}
	return all.rate(), out
}

// topErrors 是次数最多的 3 种错误，多的在前。
func topErrors(errs map[string]int) []errorCount {
	out := []errorCount{}
	for c, n := range errs {
		out = append(out, errorCount{Code: c, Count: n})
	}
	slices.SortFunc(out, func(x, y errorCount) int { return cmp.Or(y.Count-x.Count, cmp.Compare(x.Code, y.Code)) })
	if len(out) > 3 {
		out = out[:3]
	}
	return out
}
