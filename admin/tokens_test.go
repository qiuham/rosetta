package admin_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"rosetta/store"
)

// tokens 是接口回的 token 数和命中率（contract 的 Tokens）。
type tokens struct {
	Input      int64
	CacheRead  int64 `json:"cache_read"`
	CacheWrite int64 `json:"cache_write"`
	Output     int64
	Total      int64
	HitRate    *float64 `json:"hit_rate"`
}

// String 写成“未缓存/读/写/输出 合计 命中率”。例：8000/90000/2000/500 100500 0.9000。
func (t tokens) String() string {
	return fmt.Sprintf("%d/%d/%d/%d %d %s", t.Input, t.CacheRead, t.CacheWrite, t.Output, t.Total, pct(t.HitRate))
}

// addTokenRecords 加今天 10 点的 3 行（北京时间）：
//
//	t1 模型 m-a、号 cx01、key laptop：未缓存 8000、读 90000、写 2000、输出 500（命中率 0.9）
//	t2 模型 m-a、号 cx02、key desk：  未缓存 1000、读 0、写 9000、输出 100（命中率 0）
//	t3 模型 m-b、号 cx01、key laptop：拿不到用量（中途断开），不算进 token
//
// 合计：9000/90000/11000/600，命中率 90000 ÷ 110000 = 0.8182。
func addTokenRecords(t *testing.T, e *env) {
	t.Helper()
	at, err := time.Parse(time.RFC3339, "2026-11-20T10:00:00+08:00")
	must(t, err)
	r := func(id, model, account, key string, tk *store.Tokens) store.RequestRecord {
		return store.RequestRecord{At: at, RequestID: id, Key: key, User: "tester", Model: model, Plugin: "openai", Account: account,
			Attempts: 1, Status: 200, Millis: 100, Tokens: tk}
	}
	must(t, e.st.AddRequests(context.Background(), []store.RequestRecord{
		r("t1", "m-a", "cx01", "laptop", &store.Tokens{Input: 8000, CacheRead: 90000, CacheWrite: 2000, Output: 500}),
		r("t2", "m-a", "cx02", "desk", &store.Tokens{Input: 1000, CacheWrite: 9000, Output: 100}),
		r("t3", "m-b", "cx01", "laptop", nil),
	}))
}

const tokensAll = "9000/90000/11000/600 110600 0.8182"

// 仪表盘：今天的合计、10 点那一段有 token 和命中率；没有 token 的段命中率是 null。
func TestDashboardTokens(t *testing.T) {
	e := newEnv(t, nil)
	addTokenRecords(t, e)
	var d struct {
		Counts struct{ Tokens tokens }
		Series []struct{ Counts struct{ Tokens tokens } }
	}
	e.get("/admin/api/dashboard?range=today", &d)
	same(t, "今天合计", d.Counts.Tokens.String(), tokensAll)
	same(t, "10 点、9 点", line(d.Series[10].Counts.Tokens, d.Series[9].Counts.Tokens), tokensAll+" 0/0/0/0 0 null")
}

// 统计：按模型、号、key、用户分组，每行都有 token 和命中率；合计也有。
func TestStatsTokens(t *testing.T) {
	e := newEnv(t, nil)
	addTokenRecords(t, e)
	var s struct {
		Rows []struct {
			Key    string
			Counts struct{ Tokens tokens }
		}
		Total struct{ Tokens tokens }
	}
	byKey := func(by string) string {
		e.get("/admin/api/stats?range=today&by="+by, &s)
		var out []string
		for _, r := range s.Rows {
			if r.Counts.Tokens.Total > 0 || r.Key == "m-b" {
				out = append(out, r.Key+"="+r.Counts.Tokens.String())
			}
		}
		return strings.Join(out, "; ")
	}
	same(t, "按模型", byKey("model"), "m-a=9000/90000/11000/600 110600 0.8182; m-b=0/0/0/0 0 null")
	same(t, "合计", s.Total.Tokens.String(), tokensAll)
	same(t, "按号", byKey("account"), "cx01=8000/90000/2000/500 100500 0.9000; cx02=1000/0/9000/100 10100 0.0000")
	same(t, "按 key（请求多的在前）", byKey("key"), "laptop=8000/90000/2000/500 100500 0.9000; desk=1000/0/9000/100 10100 0.0000")
	same(t, "按用户", byKey("user"), "tester="+tokensAll)
}

// 请求记录：每行、详情有 4 个数和命中率；拿不到用量的是 null；合计也有 token。
func TestRequestTokens(t *testing.T) {
	e := newEnv(t, nil)
	addTokenRecords(t, e)
	type row struct {
		Seq       int64
		RequestID string `json:"request_id"`
		Tokens    *tokens
	}
	var p struct {
		Requests []row
		Summary  struct{ Tokens tokens }
	}
	e.get("/admin/api/requests?from=2026-11-20T10:00:00%2B08:00&to=2026-11-20T10:01:00%2B08:00", &p)
	var got []string
	for _, r := range p.Requests {
		got = append(got, fmt.Sprint(r.RequestID, "=", r.Tokens))
	}
	same(t, "每行", strings.Join(got, "; "), "t3=<nil>; t2=1000/0/9000/100 10100 0.0000; t1=8000/90000/2000/500 100500 0.9000")
	same(t, "合计", p.Summary.Tokens.String(), tokensAll)
	var d row
	e.get(fmt.Sprint("/admin/api/requests/", p.Requests[2].Seq), &d)
	same(t, "详情", fmt.Sprint(d.RequestID, " ", d.Tokens), "t1 8000/90000/2000/500 100500 0.9000")
	_, b := e.do("GET", fmt.Sprint("/admin/api/requests/", p.Requests[0].Seq), e.admin, "")
	same(t, "拿不到用量的写 null", fmt.Sprint(strings.Contains(b, `"tokens":null`)), "true")
}
