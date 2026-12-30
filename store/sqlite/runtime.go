package sqlite

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"rosetta/store"
)

// SaveCooldown 见 store.Store。
func (d *DB) SaveCooldown(ctx context.Context, c store.Cooldown) error {
	err := mustAffect(d.db.ExecContext(ctx, `INSERT INTO cooldowns (account, model, until_at, reason, rule, level)
	SELECT id, ?, ?, ?, ?, ? FROM accounts WHERE id = ? AND (? = 0 OR generation = ?)
	ON CONFLICT (account, model) DO UPDATE SET until_at = excluded.until_at, reason = excluded.reason, rule = excluded.rule, level = excluded.level`,
		c.Model, millis(c.Until), c.Reason, c.Rule, c.Level, c.Account, c.Gen, c.Gen))
	if errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("账号 %s（世代 %d）：%w", c.Account, c.Gen, store.ErrNotFound)
	}
	return err
}

// ClearCooldowns 见 store.Store。
func (d *DB) ClearCooldowns(ctx context.Context, account string, gen uint64) error {
	_, err := d.db.ExecContext(ctx, `DELETE FROM cooldowns WHERE account = ? AND (? = 0 OR EXISTS (SELECT 1 FROM accounts WHERE id = ? AND generation = ?))`, account, gen, account, gen)
	return err
}

// Cooldowns 见 store.Store。
func (d *DB) Cooldowns(ctx context.Context, now time.Time) ([]store.Cooldown, error) {
	rows, err := d.db.QueryContext(ctx, `SELECT c.account, a.generation, c.model, c.until_at, c.reason, c.rule, c.level
	FROM cooldowns c JOIN accounts a ON a.id = c.account WHERE c.until_at > ? ORDER BY c.account, c.model`,
		now.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []store.Cooldown
	for rows.Next() {
		var c store.Cooldown
		var until int64
		if err := rows.Scan(&c.Account, &c.Gen, &c.Model, &until, &c.Reason, &c.Rule, &c.Level); err != nil {
			return nil, err
		}
		c.Until = fromMillis(until)
		out = append(out, c)
	}
	return out, rows.Err()
}

// SaveAccountModels 见 store.Store。
func (d *DB) SaveAccountModels(ctx context.Context, m store.AccountModels) error {
	models := string(m.Models)
	if models == "" {
		models = "null"
	}
	_, err := d.db.ExecContext(ctx, `INSERT INTO account_models (account, models, fetched_at, error) SELECT id, ?, ?, ? FROM accounts WHERE id=? AND (?=0 OR generation=?)
	ON CONFLICT (account) DO UPDATE SET models = excluded.models, fetched_at = excluded.fetched_at, error = excluded.error`,
		models, millis(m.FetchedAt), m.Error, m.Account, m.Gen, m.Gen)
	return err
}

// AccountModels 见 store.Store。
func (d *DB) AccountModels(ctx context.Context) ([]store.AccountModels, error) {
	rows, err := d.db.QueryContext(ctx, `SELECT account, models, fetched_at, error FROM account_models ORDER BY account`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []store.AccountModels
	for rows.Next() {
		var m store.AccountModels
		var models string
		var fetched int64
		if err := rows.Scan(&m.Account, &models, &fetched, &m.Error); err != nil {
			return nil, err
		}
		m.Models, m.FetchedAt = []byte(models), fromMillis(fetched)
		out = append(out, m)
	}
	return out, rows.Err()
}

// SaveUsage 见 store.Store。一批在一个事务里写；来源槽位空按账号 inference 槽位。
func (d *DB) SaveUsage(ctx context.Context, us []store.Usage) error {
	return d.inTx(ctx, func(tx *sql.Tx) error {
		st, err := tx.PrepareContext(ctx, `INSERT INTO usage (account, source_slot, scope, window_minutes, used_percent, reset_at, seen_at)
	SELECT ?, ?, ?, ?, ?, ?, ? WHERE EXISTS (
		SELECT 1 FROM accounts a JOIN account_credentials c ON c.account = a.id AND c.slot = ?
		WHERE a.id = ? AND (? = 0 OR a.generation = ?))
	ON CONFLICT (account, source_slot, scope, window_minutes) DO UPDATE SET used_percent = excluded.used_percent,
		reset_at = excluded.reset_at, seen_at = excluded.seen_at
	WHERE excluded.seen_at >= usage.seen_at`)
		if err != nil {
			return err
		}
		defer func() { _ = st.Close() }()
		inference := map[string]string{}
		for _, u := range us {
			src := u.SourceSlot
			if src == "" {
				var ok bool
				if src, ok = inference[u.Account]; !ok {
					var s string
					err := tx.QueryRowContext(ctx, `SELECT inference_slot FROM accounts WHERE id = ? AND (? = 0 OR generation = ?)`, u.Account, u.Gen, u.Gen).Scan(&s)
					if errors.Is(err, sql.ErrNoRows) {
						continue
					}
					if err != nil {
						return err
					}
					inference[u.Account], src = s, s
				}
			}
			if _, err := st.ExecContext(ctx, u.Account, src, u.Scope, u.Minutes, u.UsedPercent, millis(u.ResetAt), millis(u.SeenAt), src, u.Account, u.Gen, u.Gen); err != nil {
				return err
			}
		}
		return nil
	})
}

// ReplaceQuota 见 store.Store：用量按来源槽位原子替换；套餐/到期按来源槽位写订阅快照，三态处理到期时刻。
func (d *DB) ReplaceQuota(ctx context.Context, q store.QuotaSnapshot) error {
	account, gen := q.Account, q.Gen
	usageSlot, planSlot := q.SourceSlot, q.PlanSourceSlot
	return d.inTx(ctx, func(tx *sql.Tx) error {
		var inference string
		err := tx.QueryRowContext(ctx, `SELECT inference_slot FROM accounts WHERE id = ? AND (? = 0 OR generation = ?)`, account, gen, gen).Scan(&inference)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if usageSlot == "" {
			usageSlot = inference
		}
		if planSlot == "" {
			planSlot = usageSlot
		}
		// 用量来源必须还有对应槽位凭据；槽位已解除/预设已换时不把旧查询结果写回。
		var has int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM account_credentials WHERE account = ? AND slot = ?`, account, usageSlot).Scan(&has); err != nil {
			return err
		}
		if has == 0 {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM usage WHERE account = ? AND source_slot = ?`, account, usageSlot); err != nil {
			return err
		}
		st, err := tx.PrepareContext(ctx, `INSERT INTO usage (account, source_slot, scope, window_minutes, used_percent, reset_at, seen_at) VALUES (?, ?, ?, ?, ?, ?, ?)`)
		if err != nil {
			return err
		}
		defer func() { _ = st.Close() }()
		for _, u := range q.Usage {
			if u.Account != "" && u.Account != account {
				return fmt.Errorf("用量快照里的账号 %q 和要替换的账号 %q 不一致", u.Account, account)
			}
			if _, err := st.ExecContext(ctx, account, usageSlot, u.Scope, u.Minutes, u.UsedPercent, millis(u.ResetAt), millis(u.SeenAt)); err != nil {
				return err
			}
		}
		if !q.PlanKnown && !q.UntilKnown {
			return nil
		}
		// 套餐来源槽位已解除时：用量已经写入，这次套餐结果丢弃（保留库里原样）。
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM account_credentials WHERE account = ? AND slot = ?`, account, planSlot).Scan(&has); err != nil {
			return err
		}
		if has == 0 {
			return nil
		}
		var exSource, exName string
		var exUntil, exSeen int64
		exists := true
		if err := tx.QueryRowContext(ctx, `SELECT source_slot, name, subscription_until, seen_at FROM plans WHERE account = ?`, account).Scan(&exSource, &exName, &exUntil, &exSeen); errors.Is(err, sql.ErrNoRows) {
			exists = false
		} else if err != nil {
			return err
		}
		if exists && exSeen > millis(q.SeenAt) {
			return nil
		}
		name := q.Plan
		if !q.PlanKnown {
			if exists && exSource == planSlot {
				name = exName
			} else {
				name = ""
			}
		}
		until := millis(q.SubscriptionUntil)
		if !q.UntilKnown {
			if exists && exSource == planSlot {
				until = exUntil
			} else {
				until = 0
			}
		}
		if exists {
			_, err = tx.ExecContext(ctx, `UPDATE plans SET source_slot = ?, name = ?, subscription_until = ?, seen_at = ? WHERE account = ?`,
				planSlot, name, until, millis(q.SeenAt), account)
		} else {
			_, err = tx.ExecContext(ctx, `INSERT INTO plans (account, source_slot, name, subscription_until, seen_at) VALUES (?, ?, ?, ?, ?)`,
				account, planSlot, name, until, millis(q.SeenAt))
		}
		return err
	})
}

// Usage 见 store.Store。
func (d *DB) Usage(ctx context.Context) ([]store.Usage, error) {
	rows, err := d.db.QueryContext(ctx, `SELECT account, source_slot, scope, window_minutes, used_percent, reset_at, seen_at FROM usage
	ORDER BY account, source_slot, scope, window_minutes`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []store.Usage
	for rows.Next() {
		var u store.Usage
		var reset, seen int64
		if err := rows.Scan(&u.Account, &u.SourceSlot, &u.Scope, &u.Minutes, &u.UsedPercent, &reset, &seen); err != nil {
			return nil, err
		}
		u.ResetAt, u.SeenAt = fromMillis(reset), fromMillis(seen)
		out = append(out, u)
	}
	return out, rows.Err()
}

// AddRequests 见 store.Store。一批在一个事务里写。
func (d *DB) AddRequests(ctx context.Context, rs []store.RequestRecord) error {
	return d.inTx(ctx, func(tx *sql.Tx) error {
		st, err := tx.PrepareContext(ctx, `INSERT INTO requests
	(at, request_id, key_name, user_name, model, platform, account, attempts, status, stream_failed, duration_ms,
	input_tokens, cache_read_tokens, cache_write_tokens, output_tokens, test, transport, upstream_transport, fail, events, harness,
	first_token_ms)
	VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
		if err != nil {
			return err
		}
		defer func() { _ = st.Close() }()
		for _, r := range rs {
			var in, cr, cw, out sql.NullInt64
			if t := r.Tokens; t != nil {
				in, cr, cw, out = sql.NullInt64{Int64: t.Input, Valid: true}, sql.NullInt64{Int64: t.CacheRead, Valid: true},
					sql.NullInt64{Int64: t.CacheWrite, Valid: true}, sql.NullInt64{Int64: t.Output, Valid: true}
			}
			var first sql.NullInt64
			if r.FirstTokenMS != nil {
				first = sql.NullInt64{Int64: *r.FirstTokenMS, Valid: true}
			}
			if _, err := st.ExecContext(ctx, millis(r.At), r.RequestID, r.Key, r.User, r.Model, r.Platform, r.Account, r.Attempts, r.Status,
				boolInt(r.StreamFailed), r.Millis, in, cr, cw, out, boolInt(r.Test), r.Transport, r.UpstreamTransport, r.Fail, r.Events, r.Harness,
				first); err != nil {
				return err
			}
		}
		return nil
	})
}

// outcomeSQL 按 store.Outcome 的口径从一行算出结局。
const outcomeSQL = `CASE
	WHEN status = 0 THEN 'client_gone'
	WHEN stream_failed <> 0 THEN 'upstream_error'
	WHEN status < 400 THEN 'ok'
	WHEN status = 429 THEN 'quota'
	WHEN status < 500 THEN 'client_error'
	WHEN attempts = 0 THEN 'no_account'
	ELSE 'upstream_error' END`

// Requests 见 store.Store。序号用 SQLite 的 rowid。
func (d *DB) Requests(ctx context.Context, q store.RequestQuery) ([]store.RequestRecord, error) {
	conds, args := filterConds(q.RequestFilter)
	if q.Seq != 0 {
		conds, args = append(conds, "rowid = ?"), append(args, q.Seq)
	}
	if c := q.Before; c != nil {
		conds, args = append(conds, "(at < ? OR (at = ? AND rowid < ?))"), append(args, millis(c.At), millis(c.At), c.Seq)
	}
	if q.Limit <= 0 {
		q.Limit = 50
	}
	rows, err := d.db.QueryContext(ctx, `SELECT rowid, at, request_id, key_name, user_name, model, platform, account, attempts, status,
	stream_failed, duration_ms, `+outcomeSQL+`, input_tokens, cache_read_tokens, cache_write_tokens, output_tokens, test, transport, upstream_transport, fail, events, harness,
	first_token_ms
	FROM requests`+where(conds)+` ORDER BY at DESC, rowid DESC LIMIT ?`, append(args, q.Limit)...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []store.RequestRecord
	for rows.Next() {
		var r store.RequestRecord
		var at int64
		var failed, test int
		var in, cr, cw, ot, first sql.NullInt64
		if err := rows.Scan(&r.Seq, &at, &r.RequestID, &r.Key, &r.User, &r.Model, &r.Platform, &r.Account, &r.Attempts, &r.Status,
			&failed, &r.Millis, &r.Outcome, &in, &cr, &cw, &ot, &test, &r.Transport, &r.UpstreamTransport, &r.Fail, &r.Events, &r.Harness,
			&first); err != nil {
			return nil, err
		}
		r.At, r.StreamFailed, r.Test = fromMillis(at), failed != 0, test != 0
		if in.Valid {
			r.Tokens = &store.Tokens{Input: in.Int64, CacheRead: cr.Int64, CacheWrite: cw.Int64, Output: ot.Int64}
		}
		if first.Valid {
			v := first.Int64
			r.FirstTokenMS = &v
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// dimColumn 是分组计数的每一列对应的表列。
var dimColumn = map[store.Dim]string{
	store.DimNone: "''", store.DimPlatform: "platform", store.DimModel: "model", store.DimAccount: "account",
	store.DimUser: "user_name", store.DimKey: "key_name",
}

// CountRequests 见 store.Store。
func (d *DB) CountRequests(ctx context.Context, q store.RequestCountQuery) ([]store.RequestCount, error) {
	col, ok := dimColumn[q.By]
	if !ok {
		return nil, fmt.Errorf("分组计数：不能按 %q 分", q.By)
	}
	if q.Step < 0 || (q.Step > 0 && (q.From.IsZero() || q.Origin.After(q.From))) {
		return nil, fmt.Errorf("分组计数：按时间分段要写 From，Origin 不能晚于 From（%v %v %v）", q.Origin, q.From, q.Step)
	}
	slot, sargs := "0", []any(nil)
	if q.Step > 0 {
		slot, sargs = "(at - ?) / ?", []any{q.Origin.UnixMilli(), q.Step.Milliseconds()}
	}
	conds, args := filterConds(q.RequestFilter)
	rows, err := d.db.QueryContext(ctx, `SELECT `+slot+` AS s, `+col+` AS g, `+outcomeSQL+` AS o, status,
	COUNT(*), SUM(duration_ms), MAX(at), COALESCE(SUM(input_tokens), 0), COALESCE(SUM(cache_read_tokens), 0),
	COALESCE(SUM(cache_write_tokens), 0), COALESCE(SUM(output_tokens), 0)
	FROM requests`+where(conds)+` GROUP BY s, g, o, status`, append(sargs, args...)...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []store.RequestCount
	for rows.Next() {
		var c store.RequestCount
		var last int64
		if err := rows.Scan(&c.Slot, &c.Group, &c.Outcome, &c.Status, &c.N, &c.Millis, &last,
			&c.Tokens.Input, &c.Tokens.CacheRead, &c.Tokens.CacheWrite, &c.Tokens.Output); err != nil {
			return nil, err
		}
		c.Last = fromMillis(last)
		out = append(out, c)
	}
	return out, rows.Err()
}

// RequestMetrics 见 store.Store。只读成功请求（outcomeSQL 的口径）；分位在 Go 里算（线性插值，和 PostgreSQL 的
// percentile_cont 一致）。一次扫描同时累计各分组和整个筛选范围的合计，不在 SQLite 里逐组重复解析百分位。
func (d *DB) RequestMetrics(ctx context.Context, q store.RequestMetricsQuery) (store.RequestMetricsResult, error) {
	col, ok := dimColumn[q.By]
	if !ok {
		return store.RequestMetricsResult{}, fmt.Errorf("性能统计：不能按 %q 分", q.By)
	}
	if q.Step < 0 || (q.Step > 0 && (q.From.IsZero() || q.Origin.After(q.From))) {
		return store.RequestMetricsResult{}, fmt.Errorf("性能统计：按时间分段要写 From，Origin 不能晚于 From（%v %v %v）", q.Origin, q.From, q.Step)
	}
	slot, sargs := "0", []any(nil)
	if q.Step > 0 {
		slot, sargs = "(at - ?) / ?", []any{q.Origin.UnixMilli(), q.Step.Milliseconds()}
	}
	conds, args := filterConds(q.RequestFilter)
	conds = append(conds, outcomeSQL+" = 'ok'", "test = 0", "transport <> ''") // 不算测试连接请求、本地数 token（没有 transport）
	rows, err := d.db.QueryContext(ctx, `SELECT `+slot+` AS s, `+col+` AS g, duration_ms, first_token_ms, output_tokens
	FROM requests`+where(conds), append(sargs, args...)...)
	if err != nil {
		return store.RequestMetricsResult{}, err
	}
	defer func() { _ = rows.Close() }()
	type groupKey struct {
		slot  int
		group string
	}
	type acc struct {
		key      groupKey
		duration []int64
		ttft     []int64
		speedOut int64
		speedDur int64
	}
	add := func(a *acc, dur int64, first, out sql.NullInt64) {
		a.duration = append(a.duration, dur)
		if first.Valid {
			a.ttft = append(a.ttft, first.Int64)
		}
		if out.Valid && out.Int64 >= 2 && first.Valid && dur-first.Int64 >= store.SpeedMinWindowMS {
			a.speedOut += out.Int64
			a.speedDur += dur - first.Int64
		}
	}
	build := func(a *acc) store.RequestMetrics {
		m := store.RequestMetrics{Slot: a.key.slot, Group: a.key.group, Duration: latencyStats(a.duration), TTFT: latencyStats(a.ttft)}
		if a.speedDur > 0 && a.speedOut > 0 {
			v := float64(a.speedOut) * 1000 / float64(a.speedDur)
			m.TPSAvg = &v
		}
		return m
	}
	groups := map[groupKey]*acc{}
	needTotal := !(q.By == store.DimNone && q.Step == 0)
	total := &acc{}
	skipEmpty := q.By == store.DimPlatform || q.By == store.DimAccount
	for rows.Next() {
		var k groupKey
		var dur int64
		var first, out sql.NullInt64
		if err := rows.Scan(&k.slot, &k.group, &dur, &first, &out); err != nil {
			return store.RequestMetricsResult{}, err
		}
		if skipEmpty && k.group == "" { // 和 /stats 的平台/账号分布一样不算空分组
			continue
		}
		a := groups[k]
		if a == nil {
			a = &acc{key: k}
			groups[k] = a
		}
		add(a, dur, first, out)
		if needTotal {
			add(total, dur, first, out)
		}
	}
	if err := rows.Err(); err != nil {
		return store.RequestMetricsResult{}, err
	}
	out := make([]store.RequestMetrics, 0, len(groups))
	for _, a := range groups {
		out = append(out, build(a))
	}
	slices.SortFunc(out, func(a, b store.RequestMetrics) int {
		return cmp.Or(cmp.Compare(a.Slot, b.Slot), cmp.Compare(a.Group, b.Group))
	})
	res := store.RequestMetricsResult{Groups: out}
	switch {
	case !needTotal && len(out) > 0:
		m := out[0]
		res.Total = &m
	case needTotal && len(total.duration) > 0:
		m := build(total)
		res.Total = &m
	}
	return res, nil
}

// latencyStats 算一组毫秒值的平均、p50、p95；没有样本时各字段为 nil。会排序 xs。
func latencyStats(xs []int64) store.LatencyStats {
	if len(xs) == 0 {
		return store.LatencyStats{}
	}
	slices.Sort(xs)
	var sum int64
	for _, x := range xs {
		sum += x
	}
	avg := float64(sum) / float64(len(xs))
	p50, p95 := quantile(xs, 0.50), quantile(xs, 0.95)
	return store.LatencyStats{AvgMS: &avg, P50MS: &p50, P95MS: &p95, Samples: len(xs)}
}

// quantile 用线性插值算分位（postgres percentile_cont 同口径），四舍五入到整数毫秒。xs 要排好序且非空。
func quantile(xs []int64, p float64) int64 {
	if len(xs) == 1 {
		return xs[0]
	}
	pos := p * float64(len(xs)-1)
	lo, hi := int(math.Floor(pos)), int(math.Ceil(pos))
	if lo == hi {
		return xs[lo]
	}
	return int64(math.Round(float64(xs[lo]) + (pos-float64(lo))*float64(xs[hi]-xs[lo])))
}

// filterConds 把筛选条件写成 WHERE 的几个条件和参数。
func filterConds(f store.RequestFilter) ([]string, []any) {
	var conds []string
	var args []any
	add := func(cond string, vals ...any) {
		conds = append(conds, cond)
		args = append(args, vals...)
	}
	if !f.From.IsZero() {
		add("at >= ?", f.From.UnixMilli())
	}
	if !f.To.IsZero() {
		add("at < ?", f.To.UnixMilli())
	}
	for _, c := range []struct{ col, v string }{{"key_name", f.Key}, {"user_name", f.User}, {"platform", f.Platform},
		{"account", f.Account}, {"model", f.Model}, {"transport", f.Transport}} {
		if c.v != "" {
			add(c.col+" = ?", c.v)
		}
	}
	if f.Status != nil {
		add("status = ?", *f.Status)
	}
	if f.Outcome != "" {
		add(outcomeSQL+" = ?", string(f.Outcome))
	}
	return conds, args
}

// where 把几个条件写成 WHERE 子句；没有条件时是空串。
func where(conds []string) string {
	if len(conds) == 0 {
		return ""
	}
	return " WHERE " + strings.Join(conds, " AND ")
}
