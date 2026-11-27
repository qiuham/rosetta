package sqlite

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"rosetta/store"
)

// BenchmarkCountRequests 是仪表盘、统计、可用率用的分组计数在 10 万条记录上的耗时：
// 记录均匀撒在 90 天里，3 个上游、6 个模型、20 个号、10 个 key；成功的 6 成带 token 数（合计 token 也在这一遍里算）。
//
//	go test -run '^$' -bench CountRequests ./store/sqlite/
func BenchmarkCountRequests(b *testing.B) {
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(b.TempDir(), "bench.db"))
	if err != nil {
		b.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	end := time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC)
	const n = 100_000
	span := 90 * 24 * time.Hour
	rs := make([]store.RequestRecord, 0, 1000)
	for i := range n {
		status := []int{200, 200, 200, 200, 200, 200, 429, 502, 400, 0}[i%10]
		rs = append(rs, store.RequestRecord{At: end.Add(-span + time.Duration(i)*(span/n)), RequestID: fmt.Sprint(i),
			Key: fmt.Sprint("k", i%10), User: fmt.Sprint("u", i%4), Model: fmt.Sprint("m", i%6), Plugin: fmt.Sprint("up", i%3), Platform: fmt.Sprint("up", i%3),
			Account: fmt.Sprint("a", i%20), Attempts: 1, Status: status, Millis: int64(i % 3000)})
		if status == 200 { // 成功的请求带 token 数，别的记空（同真实情况）
			rs[len(rs)-1].Tokens = &store.Tokens{Input: int64(i % 5000), CacheRead: int64(i % 90000), CacheWrite: int64(i % 2000), Output: int64(i % 800)}
		}
		if len(rs) == cap(rs) {
			if err := db.AddRequests(ctx, rs); err != nil {
				b.Fatal(err)
			}
			rs = rs[:0]
		}
	}
	day := 24 * time.Hour
	cases := []struct {
		name string
		q    store.RequestCountQuery
	}{
		{"今天按小时", store.RequestCountQuery{RequestFilter: store.RequestFilter{From: end.Add(-day), To: end},
			Origin: end.Add(-day), Step: time.Hour}},
		{"30天按天", store.RequestCountQuery{RequestFilter: store.RequestFilter{From: end.Add(-30 * day), To: end},
			Origin: end.Add(-30 * day), Step: day}},
		{"30天按模型", store.RequestCountQuery{RequestFilter: store.RequestFilter{From: end.Add(-30 * day), To: end}, By: store.DimModel}},
		{"90天每平台按天", store.RequestCountQuery{RequestFilter: store.RequestFilter{From: end.Add(-span), To: end},
			Origin: end.Add(-span), Step: day, By: store.DimPlatform}},
		{"90天一个平台按模型按天", store.RequestCountQuery{RequestFilter: store.RequestFilter{From: end.Add(-span), To: end, Platform: "up1"},
			Origin: end.Add(-span), Step: day, By: store.DimModel}},
	}
	for _, c := range cases {
		cs, err := db.CountRequests(ctx, c.q)
		if err != nil {
			b.Fatal(err)
		}
		rows := 0
		for _, x := range cs {
			rows += x.N
		}
		b.Logf("%s：%d 条记录，%d 组", c.name, rows, len(cs))
		b.Run(c.name, func(b *testing.B) {
			for b.Loop() {
				if _, err := db.CountRequests(ctx, c.q); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
