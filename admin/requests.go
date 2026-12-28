package admin

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"rosetta/store"
)

// requestItem 是 GET /api/requests 的一行，也是 GET /api/requests/{seq} 的正文。不含对话内容和令牌。
// 普通用户看时 account、platform 置空（不暴露号池）。插件只在插件页出现，这里给平台（用户 11-27 定）。
type requestItem struct {
	Seq          int64         `json:"seq"` // 序号：详情接口用它
	At           *string       `json:"at"`
	RequestID    string        `json:"request_id"`
	Key          string        `json:"key"`
	User         string        `json:"user"`    // 请求当时 key 的主人
	Harness      string        `json:"harness"` // 发请求的客户端（客户端目录里的名字，例 claude_code）；认不出是空串
	Model        string        `json:"model"`
	Platform     string        `json:"platform"` // 最后一次尝试的号的平台（例 deepseek）；没尝试时为空
	Account      string        `json:"account"`
	Attempts     int           `json:"attempts"`
	Status       int           `json:"status"` // 0 是客户端断开
	DurationMS   int64         `json:"duration_ms"`
	FirstTokenMS *int64        `json:"first_token_ms"` // 流式成功请求的首字耗时（毫秒）；非流式、失败、旧记录 null
	TPS          *float64      `json:"tps"`            // 端到端速度：output_tokens × 1000 ÷ duration_ms；没有输出或耗时 0 时 null
	DecodeTPS    *float64      `json:"decode_tps"`     // 首字后速度估算：output_tokens × 1000 ÷（duration_ms - first_token_ms）；输出不足 2 个、没有首字或首字后不足 50ms 时 null
	Outcome      store.Outcome `json:"outcome"`
	Tokens       *tokensBody   `json:"tokens"` // 拿不到用量时 null
	Test         bool          `json:"test"`   // 管理员测试连接发的（不是客户端的）
	// Transport 是客户端要的回复方式：http（一次回完）、sse（流式）（照 sub2api 的 request_type）。
	// UpstreamTransport 是最后一次尝试怎么连的上游：http、sse、ws；没发出去时为空；只给管理员。
	Transport         string `json:"transport"`
	UpstreamTransport string `json:"upstream_transport"`
	// Fail、Events 只在没正常完成时有，只给管理员：失败的原因（例 empty_body）、最后一次尝试收到的消息种类（空格隔开，不含内容）。
	Fail   string `json:"fail"`
	Events string `json:"events"`
}

func newRequestItem(x store.RequestRecord, admin bool) requestItem {
	it := requestItem{Seq: x.Seq, At: stamp(x.At), RequestID: x.RequestID, Key: x.Key, User: x.User, Model: x.Model, Platform: x.Platform,
		Account: x.Account, Attempts: x.Attempts, Status: x.Status, DurationMS: x.Millis, FirstTokenMS: x.FirstTokenMS, Outcome: x.Outcome, Test: x.Test,
		Transport: x.Transport, UpstreamTransport: x.UpstreamTransport, Fail: x.Fail, Events: x.Events, Harness: x.Harness}
	if x.Tokens != nil {
		tb := newTokensBody(*x.Tokens)
		it.Tokens = &tb
		if x.Outcome == store.OutcomeOK && x.Tokens.Output > 0 && x.Millis > 0 {
			tps := float64(x.Tokens.Output) * 1000 / float64(x.Millis)
			it.TPS = &tps
			if x.Tokens.Output >= 2 && x.FirstTokenMS != nil && x.Millis-*x.FirstTokenMS >= store.DecodeMinWindowMS {
				decode := float64(x.Tokens.Output) * 1000 / float64(x.Millis-*x.FirstTokenMS)
				it.DecodeTPS = &decode
			}
		}
	}
	if !admin {
		it.Account, it.Platform, it.UpstreamTransport, it.Fail, it.Events = "", "", "", "", ""
	}
	return it
}

// requestsBody 是 GET /api/requests 的正文。NextCursor 为 null 表示没有下一页。Summary 是整个筛选结果（不分页）的合计。
type requestsBody struct {
	Requests   []requestItem  `json:"requests"`
	NextCursor *string        `json:"next_cursor"`
	Summary    requestSummary `json:"summary"`
}

type requestSummary struct {
	Requests    int             `json:"requests"`
	SuccessRate *float64        `json:"success_rate"`    // 口径同 Counts
	AvgDuration *float64        `json:"avg_duration_ms"` // 平均总耗时（含失败请求）；没有请求时 null
	Performance performanceBody `json:"performance"`     // 成功请求的首字、耗时、速度（不含测试连接和本地数 token）
	Tokens      tokensBody      `json:"tokens"`          // 整个筛选结果的 token 合计和命中率
}

// maxPage 是一页最多几行。
const maxPage = 200

// requests 查请求记录，按时间倒序。参数都可选：from、to（RFC 3339，左闭右开）、key、user、platform、account、model、
// status（状态码）、outcome、transport（http、sse、ws）、limit（默认 50，最多 200）、cursor（上一页回的 next_cursor）。
// 普通用户只看自己的：强制 user=自己，写了 user、account、platform 也不管。
func (a *Admin) requests(w http.ResponseWriter, r *http.Request) {
	me, admin, ok := a.viewer(w, r)
	if !ok {
		return
	}
	q, withSummary, err := parseRequestQuery(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !admin {
		q.User, q.Account, q.Platform = me, "", ""
	}
	ctx := r.Context()
	rows, err := a.d.Store.Requests(ctx, q)
	if err != nil {
		a.storeError(w, "读取请求记录", err)
		return
	}
	b := requestsBody{Requests: []requestItem{}}
	if withSummary {
		cs, err := a.d.Store.CountRequests(ctx, store.RequestCountQuery{RequestFilter: q.RequestFilter})
		if err != nil {
			a.storeError(w, "统计请求记录", err)
			return
		}
		ms, err := a.d.Store.RequestMetrics(ctx, store.RequestMetricsQuery{RequestFilter: q.RequestFilter})
		if err != nil {
			a.storeError(w, "统计请求性能", err)
			return
		}
		var t tally
		for _, c := range cs {
			t.add(c)
		}
		b.Summary = requestSummary{Requests: t.n, SuccessRate: t.rate(), Performance: newPerformanceBody(ms.Total), Tokens: newTokensBody(t.tokens)}
		if t.n > 0 {
			avg := float64(t.millis) / float64(t.n)
			b.Summary.AvgDuration = &avg
		}
	}
	for _, x := range rows {
		b.Requests = append(b.Requests, newRequestItem(x, admin))
	}
	if len(rows) == q.Limit {
		last := rows[len(rows)-1]
		c := fmt.Sprintf("%d.%d", last.At.UnixMilli(), last.Seq)
		b.NextCursor = &c
	}
	writeJSON(w, http.StatusOK, b)
}

// request 是一条请求记录的详情（GET /api/requests/{seq}）：同列表的一行，记录里没有的东西不回。
// 普通用户只能看自己的，看别人的回 403。
func (a *Admin) request(w http.ResponseWriter, r *http.Request) {
	me, admin, ok := a.viewer(w, r)
	if !ok {
		return
	}
	seq, err := strconv.ParseInt(r.PathValue("seq"), 10, 64)
	if err != nil || seq <= 0 {
		writeError(w, http.StatusBadRequest, "序号要写正整数")
		return
	}
	rows, err := a.d.Store.Requests(r.Context(), store.RequestQuery{Seq: seq, Limit: 1})
	switch {
	case err != nil:
		a.storeError(w, "读取请求记录", err)
	case len(rows) == 0:
		writeError(w, http.StatusNotFound, fmt.Sprintf("请求记录 %d 不存在", seq))
	case !admin && rows[0].User != me:
		writeError(w, http.StatusForbidden, "只能查看自己的请求")
	default:
		writeJSON(w, http.StatusOK, newRequestItem(rows[0], admin))
	}
}

// parseRequestQuery 读 GET /api/requests 的参数。写错的参数报错，说出是哪个。测试连接发的请求也列出来（行上标 test）。
// 返回 withSummary：summary=0 时不统计合计和性能（翻页时用，服务端不再全量重扫）。
func parseRequestQuery(r *http.Request) (store.RequestQuery, bool, error) {
	v := r.URL.Query()
	q := store.RequestQuery{RequestFilter: store.RequestFilter{Key: v.Get("key"), User: v.Get("user"), Platform: v.Get("platform"),
		Account: v.Get("account"), Model: v.Get("model"), Transport: v.Get("transport")}, Limit: 50}
	var err error
	if q.From, err = parseTime(v.Get("from")); err != nil {
		return q, false, fmt.Errorf("from %w", err)
	}
	if q.To, err = parseTime(v.Get("to")); err != nil {
		return q, false, fmt.Errorf("to %w", err)
	}
	if s := v.Get("status"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 0 || n > 999 {
			return q, false, fmt.Errorf("status 要写状态码，例如 429，不能写 %q", s)
		}
		q.Status = &n
	}
	if t := q.Transport; t != "" && t != "http" && t != "sse" && t != "ws" {
		return q, false, errors.New("transport 要写 http、sse 或 ws")
	}
	if q.Outcome = store.Outcome(v.Get("outcome")); q.Outcome != "" && !slices.Contains(store.Outcomes, q.Outcome) {
		return q, false, errors.New("outcome 要写 ok、upstream_error、no_account、quota、client_error 或 client_gone")
	}
	withSummary := true
	switch v.Get("summary") {
	case "", "1":
	case "0":
		withSummary = false
	default:
		return q, false, errors.New("summary 要写 1 或 0")
	}
	return q, withSummary, parsePage(v.Get("limit"), v.Get("cursor"), &q)
}

// parsePage 读翻页的参数 limit、cursor。
func parsePage(limit, cursor string, q *store.RequestQuery) error {
	if limit != "" {
		n, err := strconv.Atoi(limit)
		if err != nil || n < 1 || n > maxPage {
			return fmt.Errorf("limit 要写 1 到 %d", maxPage)
		}
		q.Limit = n
	}
	if cursor != "" {
		c, ok := parseCursor(cursor)
		if !ok {
			return fmt.Errorf("cursor 不对，用上一页回的 next_cursor")
		}
		q.Before = &c
	}
	return nil
}

// parseTime 读 RFC 3339 时刻；空串是零值。
func parseTime(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return t, fmt.Errorf("要写 RFC 3339 时刻，例如 2026-11-20T08:00:00+08:00，不能写 %q", s)
	}
	return t, nil
}

// parseCursor 读翻页位置：<unix 毫秒>.<序号>，例如 1763596800000.42。
func parseCursor(s string) (store.RequestCursor, bool) {
	ms, seq, ok := strings.Cut(s, ".")
	if !ok {
		return store.RequestCursor{}, false
	}
	m, err1 := strconv.ParseInt(ms, 10, 64)
	n, err2 := strconv.ParseInt(seq, 10, 64)
	if err1 != nil || err2 != nil {
		return store.RequestCursor{}, false
	}
	return store.RequestCursor{At: time.UnixMilli(m), Seq: n}, true
}
