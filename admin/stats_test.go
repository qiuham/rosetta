package admin_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"rosetta/store"
	"rosetta/testsupport/pluginids"
)

// 统计接口用的合成记录（北京时间 2026-11-20 10:30 是 now）。加上 newEnv 种的 4 行（old 昨天 ok；a 08:30 ok；
// b 09:30 429；c 10:29 ok，这 4 行没写插件、平台和主人；启动时按号补上平台 openai），今天一共 7 行：
//
//	ok 2（a、c）  quota 1（b）  upstream_error 2（d 502、g 流里出错）  no_account 1（e）  client_gone 1（f）
//
// 成功率 = 2 ÷ (2 + 2 + 1) = 0.4。平台 openai 10 点这一小时：ok 1（h）、upstream_error 2、no_account 1、client_gone 1。
func addStatsRecords(t *testing.T, e *env) {
	t.Helper()
	at := func(hm string) time.Time {
		x, err := time.Parse(time.RFC3339, "2026-11-20T"+hm+":00+08:00")
		must(t, err)
		return x
	}
	r := func(id, hm string, status, attempts int, user, account string, broken bool) store.RequestRecord {
		return store.RequestRecord{At: at(hm), RequestID: id, Key: "tester", User: user, Model: "gpt-6.1-sol", Plugin: pluginids.OpenAI,
			Platform: "openai", Account: account, Attempts: attempts, Status: status, StreamFailed: broken, Millis: 1000}
	}
	must(t, e.st.AddRequests(context.Background(), []store.RequestRecord{
		r("d", "10:00", 502, 1, "tester", "cx01", false),
		r("e", "10:10", 503, 0, "tester", "", false),
		r("f", "10:20", 0, 1, "bob", "cx01", false),
		r("g", "10:25", 200, 1, "bob", "cx01", true),
	}))
}

// addHourOK 加 10:05 的一个成功请求（上游 codex）：可用率的测试用，仪表盘的测试不用。
func addHourOK(t *testing.T, e *env) {
	t.Helper()
	at, _ := time.Parse(time.RFC3339, "2026-11-20T10:05:00+08:00")
	must(t, e.st.AddRequests(context.Background(), []store.RequestRecord{{At: at, RequestID: "h", Key: "tester", User: "tester",
		Model: "gpt-6.1-mini", Plugin: pluginids.OpenAI, Platform: "openai", Account: "cx01", Attempts: 1, Status: 200}}))
}

// userSession 给普通用户 name 开一个会话（登录只放管理员，这里直接写库），返回 cookie。
func userSession(t *testing.T, e *env, name string) string {
	t.Helper()
	token := "test-session-" + name
	must(t, e.st.StartSession(context.Background(), store.Session{SHA256: sha256.Sum256([]byte(token)), User: name,
		CreatedAt: start, ExpiresAt: start.Add(time.Hour)}))
	return token
}

type counts struct {
	Requests int
	Outcomes map[string]int
	Rate     *float64 `json:"success_rate"`
}

// String 写成“请求数 成功率 各结局”，比较用。例：7 0.4000 map[client_error:0 …]。
func (c counts) String() string { return fmt.Sprintf("%d %s %v", c.Requests, pct(c.Rate), c.Outcomes) }

// pct 把比例写成 4 位小数；null 写 null。
func pct(r *float64) string {
	if r == nil {
		return "null"
	}
	return fmt.Sprintf("%.4f", *r)
}

// same 比较两段文字，不一样时报错（不停）。
func same(t *testing.T, what, got, want string) {
	t.Helper()
	if got != want {
		t.Errorf("%s：\n得 %s\n要 %s", what, got, want)
	}
}

// line 把几个值用空格连起来。
func line(xs ...any) string { return strings.TrimSuffix(fmt.Sprintln(xs...), "\n") }

// status 发 GET，返回状态码。
func (e *env) status(path, session string) int {
	e.t.Helper()
	code, _ := e.do(http.MethodGet, path, session, "")
	return code
}

const outcomes7 = "map[client_error:0 client_gone:1 no_account:1 ok:2 quota:1 upstream_error:2]"

// 仪表盘：今天的合计按结局分对、成功率按口径算、上一段是昨天、24 段每小时、用到的模型、最近 1 小时每分钟请求数；
// 有问题的号：cx02 在冷却，cx01 最近 1 小时失败过半。range 写错回 400；普通用户回 403。
func TestDashboard(t *testing.T) {
	e := newEnv(t, nil)
	addStatsRecords(t, e)
	var d struct {
		Range, From, To string
		Accounts        struct{ Total, Enabled, Problem int }
		Counts          counts
		Previous        counts
		Models          struct{ Listed, Used int }
		Traffic         struct {
			PerMin float64 `json:"requests_per_min"`
		}
		Series []struct {
			From   string
			Counts counts
		}
	}
	e.get("/api/dashboard?range=today", &d)
	same(t, "今天", fmt.Sprint(d.From, " ", d.To, " ", d.Counts), "2026-11-20T00:00:00+08:00 2026-11-21T00:00:00+08:00 7 0.4000 "+outcomes7)
	same(t, "上一段（昨天）", d.Previous.String(), "1 1.0000 map[client_error:0 client_gone:0 no_account:0 ok:1 quota:0 upstream_error:0]")
	same(t, "趋势", line(len(d.Series), d.Series[10].From, d.Series[8].Counts.Requests, d.Series[9].Counts.Outcomes["quota"],
		d.Series[10].Counts.Requests, pct(d.Series[11].Counts.Rate)), "24 2026-11-20T10:00:00+08:00 1 1 5 null")
	same(t, "模型、流量、号", fmt.Sprintf("%+v %.2f %+v", d.Models, d.Traffic.PerMin, d.Accounts),
		"{Listed:0 Used:2} 0.10 {Total:2 Enabled:2 Problem:2}")
	e.get("/api/dashboard?range=7d", &d)
	same(t, "7 天", fmt.Sprint(len(d.Series), d.Series[5].Counts.Requests, d.Series[6].Counts.Requests, d.Previous.Requests), "7 1 7 0")
	same(t, "range 写错", fmt.Sprint(e.status("/api/dashboard?range=1y", e.admin)), "400")
	same(t, "普通用户", fmt.Sprint(e.status("/api/dashboard?range=today", userSession(t, e, "tester"))), "403")
}

type statsBody struct {
	By, From, To string
	Rows         []struct {
		Key      string
		Counts   counts
		LastUsed *string `json:"last_used_at"`
	}
	Others *counts
	Total  counts
}

// rows 写成“key=请求数”，空格分开。
func (s statsBody) rows() string {
	var out []string
	for _, r := range s.Rows {
		out = append(out, fmt.Sprintf("%s=%d", r.Key, r.Counts.Requests))
	}
	return strings.Join(out, " ")
}

// 统计：按模型分、按请求数倒序、limit 以外进 others；按小时、按天分时每段一行；过滤；普通用户只看自己的、不能按 user 分；参数写错回 400。
func TestStats(t *testing.T) {
	e := newEnv(t, nil)
	addStatsRecords(t, e)
	get := func(q string) statsBody {
		var s statsBody
		e.get("/api/stats?"+q, &s)
		return s
	}
	s := get("range=today&by=model")
	same(t, "按模型", fmt.Sprint(s.rows(), " ", s.Others, " ", s.Total.Requests, " ", *s.Rows[0].LastUsed),
		"gpt-6.1-sol=6 gpt-6.1-mini=1 <nil> 7 2026-11-20T10:25:00+08:00")
	s = get("range=today&by=model&limit=1")
	same(t, "limit=1", fmt.Sprint(s.rows(), " ", s.Others.Requests, " ", s.Total.Requests), "gpt-6.1-sol=6 1 7")
	s = get("range=today&by=hour")
	same(t, "按小时", fmt.Sprint(len(s.Rows), " ", s.Rows[10].Key, " ", s.Rows[10].Counts.Requests), "24 2026-11-20T10:00:00+08:00 5")
	s = get("from=2026-11-19T00:00:00%2B08:00&to=2026-11-21T00:00:00%2B08:00&by=day")
	same(t, "按天", s.rows(), "2026-11-19T00:00:00+08:00=1 2026-11-20T00:00:00+08:00=7")
	s = get("from=2026-11-20T09:00:00%2B08:00&to=2026-11-20T11:00:00%2B08:00&by=day")
	same(t, "按天、from 不在 0 点", s.rows(), "2026-11-20T00:00:00+08:00=6")
	s = get("range=today&by=user&platform=openai")
	same(t, "按用户、只看平台 openai（没写主人的 3 行启动时按号补了平台）", s.rows(), "=3 bob=2 tester=2")
	s = get("range=today&by=platform")
	same(t, "按平台", s.rows(), "openai=7")
	user := userSession(t, e, "tester")
	code, b := e.do(http.MethodGet, "/api/stats?range=today&by=key", user, "")
	same(t, "普通用户只看自己的（d、e 两行）", fmt.Sprint(code, strings.Contains(b, `"total":{"requests":2,`)), "200 true")
	same(t, "普通用户按 user 分", fmt.Sprint(e.status("/api/stats?range=today&by=user", user)), "403")
	for _, q := range []string{"range=today&by=nope", "range=1y&by=model", "by=model", "by=day&from=2026-11-19T00:30:00%2B08:00&to=2026-11-20T00:00:00%2B08:00",
		"range=today&by=model&limit=0", "by=hour&from=2026-01-01T00:00:00%2B08:00&to=2026-11-20T00:00:00%2B08:00"} {
		same(t, q, fmt.Sprint(e.status("/api/stats?"+q, e.admin)), "400")
	}
}

type slot struct {
	From        string
	Counted, OK int
	Rate        *float64
	Level       string
	Quota       int
	ClientGone  int `json:"client_gone"`
	TopErrors   []struct {
		Code  string
		Count int
	} `json:"top_errors"`
}

func (s slot) String() string {
	return fmt.Sprintf("%s counted=%d ok=%d rate=%s %s quota=%d gone=%d %v", s.From, s.Counted, s.OK, pct(s.Rate), s.Level, s.Quota, s.ClientGone, s.TopErrors)
}

type availability struct {
	Span string
	Rows []struct {
		Platform string
		Rate     *float64
		Slots    []slot
		Models   []struct {
			Model string
			Rate  *float64
			Slots []slot
		}
	}
}

// 可用率：24 小时 24 根、90 天 90 根；openai 10 点这一根（c、d、e、g、h，f 断开不算）的可用率 2 ÷ 5、档位 down、主要错误按次数；
// newEnv 种的 old、a、b、c 启动时按号补了平台 openai，也算进来；
// 没请求的根是 none；带 platform 时有每个模型一行；没有的平台回 404。行只列有账号或有请求的平台（这里只有 openai）。
func TestAvailability(t *testing.T) {
	e := newEnv(t, nil)
	addStatsRecords(t, e)
	addHourOK(t, e)
	var a availability
	e.get("/api/availability?span=24h", &a)
	r := a.Rows[0]
	same(t, "24 小时", line(len(a.Rows), r.Platform, len(r.Slots), r.Models == nil, pct(r.Rate)), "1 openai 24 true 0.5000")
	same(t, "10 点这一根", r.Slots[23].String(), "2026-11-20T10:00:00+08:00 counted=5 ok=2 rate=0.4000 down quota=0 gone=1 [{502 1} {503 1} {stream_failed 1}]")
	same(t, "没请求的根", r.Slots[0].String(), "2026-11-19T11:00:00+08:00 counted=0 ok=0 rate=null none quota=0 gone=0 []")
	a = availability{}
	e.get("/api/availability?span=90d&platform=openai", &a)
	r = a.Rows[0]
	same(t, "90 天", fmt.Sprint(len(r.Slots), " ", r.Slots[89].From, " ", r.Slots[89].Counted), "90 2026-11-20T00:00:00+08:00 6")
	var models []string
	for _, m := range r.Models {
		models = append(models, fmt.Sprint(m.Model, "=", pct(m.Rate), "/", m.Slots[89].Level))
	}
	same(t, "按模型", strings.Join(models, " "), "gpt-6.1-mini=1.0000/ok gpt-6.1-sol=0.4000/down")
	same(t, "span 写错", fmt.Sprint(e.status("/api/availability?span=7d", e.admin)), "400")
	same(t, "没有的平台", fmt.Sprint(e.status("/api/availability?span=24h&platform=nope", e.admin)), "404")
}

// 按号的状态条（by=account，账号页的卡片用）：现在有的号都列、按名字排；没请求的号每根都是 none；整段的成功、失败数是各根的和。
func TestAvailabilityByAccount(t *testing.T) {
	e := newEnv(t, nil)
	addStatsRecords(t, e)
	addHourOK(t, e)
	var a struct {
		Rows     []json.RawMessage
		Accounts []struct {
			Account    string
			Rate       *float64
			OK, Failed int
			Slots      []slot
		}
	}
	e.get("/api/availability?span=24h&by=account", &a)
	var got []string
	for _, r := range a.Accounts {
		got = append(got, fmt.Sprint(r.Account, " ", pct(r.Rate), " ", r.OK, "/", r.Failed, " ", len(r.Slots), " ", r.Slots[23].Level))
	}
	same(t, "按号", fmt.Sprint(len(a.Rows), " ", strings.Join(got, "; ")), "0 cx01 0.6000 3/2 24 down; cx02 null 0/0 24 none")
}

type requestRow struct {
	Seq                                     int64
	RequestID                               string `json:"request_id"`
	User, Platform, Account, Model, Outcome string
	Status                                  int
}

// 请求记录的新列和结局筛选、合计；单条详情：管理员看全部字段；普通用户只看自己的、看不到号和上游；没有的 404、写错的 400。
func TestRequestDetail(t *testing.T) {
	e := newEnv(t, nil)
	addStatsRecords(t, e)
	var p struct {
		Requests []requestRow
		Summary  struct {
			Requests int
			Rate     *float64 `json:"success_rate"`
			Avg      *float64 `json:"avg_duration_ms"`
		}
	}
	e.get("/api/requests?outcome=upstream_error", &p)
	g := p.Requests[0]
	same(t, "按结局筛", fmt.Sprintf("%d %s %s %d %s %s", len(p.Requests), g.RequestID, g.Outcome, p.Summary.Requests, pct(p.Summary.Rate), pct(p.Summary.Avg)),
		"2 g upstream_error 2 0.0000 1000.0000")
	same(t, "outcome 写错", fmt.Sprint(e.status("/api/requests?outcome=bad", e.admin)), "400")
	var d requestRow
	e.get(fmt.Sprint("/api/requests/", g.Seq), &d)
	same(t, "详情", fmt.Sprintf("%+v", d), fmt.Sprintf("%+v", requestRow{Seq: g.Seq, RequestID: "g", User: "bob", Platform: "openai", Account: "cx01",
		Model: "gpt-6.1-sol", Outcome: "upstream_error", Status: 200}))
	same(t, "没有的序号", fmt.Sprint(e.status("/api/requests/99999", e.admin)), "404")
	same(t, "序号写错", fmt.Sprint(e.status("/api/requests/x", e.admin)), "400")
	user := userSession(t, e, "tester")
	same(t, "普通用户看别人的", fmt.Sprint(e.status(fmt.Sprint("/api/requests/", g.Seq), user)), "403")
	e.get("/api/requests?outcome=no_account", &p)
	code, b := e.do(http.MethodGet, fmt.Sprint("/api/requests/", p.Requests[0].Seq), user, "")
	same(t, "普通用户看自己的", fmt.Sprint(code, strings.Contains(b, `"request_id":"e"`), strings.Contains(b, `"platform":"","account":""`)), "200 true true")
	code, b = e.do(http.MethodGet, "/api/requests?user=bob", user, "")
	same(t, "普通用户的列表只有自己的（d、e）", fmt.Sprint(code, strings.Contains(b, `"summary":{"requests":2,`)), "200 true")
}

// 测试连接发的请求：列表里有（标 test），详情也要能打开（以前详情的查询没带 Tests，回 404）。
func TestRequestDetailTest(t *testing.T) {
	e := newEnv(t, nil)
	at, _ := time.Parse(time.RFC3339, "2026-11-20T10:30:00+08:00")
	must(t, e.st.AddRequests(context.Background(), []store.RequestRecord{{At: at, RequestID: "t1", Model: "gpt-6.2-sol",
		Plugin: pluginids.OpenAI, Platform: "openai", Account: "cx01", Attempts: 1, Status: 200, Test: true}}))
	var p struct{ Requests []requestRow }
	e.get("/api/requests", &p)
	var seq int64
	for _, r := range p.Requests {
		if r.RequestID == "t1" {
			seq = r.Seq
		}
	}
	if seq == 0 {
		t.Fatalf("列表里没有测试请求 t1：%+v", p.Requests)
	}
	var d requestRow
	e.get(fmt.Sprint("/api/requests/", seq), &d)
	same(t, "测试请求的详情", d.RequestID, "t1")
}

// 选号前就失败的请求、本地数 token 的请求没有平台和账号：按平台/账号的分布不算它们，按模型等维度照常算。
func TestStatsSkipsNoPlatform(t *testing.T) {
	e := newEnv(t, nil)
	must(t, e.st.AddRequests(context.Background(), []store.RequestRecord{
		{At: start, RequestID: "p1", Key: "statstest", User: "tester", Model: "m1", Platform: "openai", Account: "cx01", Attempts: 1, Status: 200},
		{At: start, RequestID: "p2", Key: "statstest", User: "tester", Model: "m1", Attempts: 0, Status: 400},
	}))
	get := func(q string) statsBody {
		var s statsBody
		e.get("/api/stats?"+q, &s)
		return s
	}
	if s := get("range=today&by=platform&key=statstest"); s.rows() != "openai=1" || s.Total.Requests != 1 {
		t.Fatalf("按平台：%s total=%d", s.rows(), s.Total.Requests)
	}
	if s := get("range=today&by=account&key=statstest"); s.rows() != "cx01=1" || s.Total.Requests != 1 {
		t.Fatalf("按账号：%s total=%d", s.rows(), s.Total.Requests)
	}
	if s := get("range=today&by=model&key=statstest"); s.rows() != "m1=2" || s.Total.Requests != 2 {
		t.Fatalf("按模型照常算：%s total=%d", s.rows(), s.Total.Requests)
	}
}
