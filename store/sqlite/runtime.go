package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"rosetta/store"
)

// SaveCooldown 见 store.Store。
func (d *DB) SaveCooldown(ctx context.Context, c store.Cooldown) error {
	_, err := d.db.ExecContext(ctx, `INSERT INTO cooldowns (account, until_at, reason, rule) VALUES (?, ?, ?, ?)
	ON CONFLICT (account) DO UPDATE SET until_at = excluded.until_at, reason = excluded.reason, rule = excluded.rule`,
		c.Account, millis(c.Until), c.Reason, c.Rule)
	return err
}

// Cooldowns 见 store.Store。
func (d *DB) Cooldowns(ctx context.Context, now time.Time) ([]store.Cooldown, error) {
	rows, err := d.db.QueryContext(ctx, `SELECT account, until_at, reason, rule FROM cooldowns WHERE until_at > ? ORDER BY account`,
		now.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []store.Cooldown
	for rows.Next() {
		var c store.Cooldown
		var until int64
		if err := rows.Scan(&c.Account, &until, &c.Reason, &c.Rule); err != nil {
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
	_, err := d.db.ExecContext(ctx, `INSERT INTO account_models (account, models, fetched_at, error) VALUES (?, ?, ?, ?)
	ON CONFLICT (account) DO UPDATE SET models = excluded.models, fetched_at = excluded.fetched_at, error = excluded.error`,
		m.Account, models, millis(m.FetchedAt), m.Error)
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

// SaveUsage 见 store.Store。一批在一个事务里写。
func (d *DB) SaveUsage(ctx context.Context, us []store.Usage) error {
	return d.inTx(ctx, func(tx *sql.Tx) error {
		st, err := tx.PrepareContext(ctx, `INSERT INTO usage (account, scope, window_minutes, used_percent, reset_at, seen_at)
	SELECT ?, ?, ?, ?, ?, ? WHERE EXISTS (SELECT 1 FROM accounts WHERE id = ?)
	ON CONFLICT (account, scope, window_minutes) DO UPDATE SET used_percent = excluded.used_percent,
		reset_at = excluded.reset_at, seen_at = excluded.seen_at
	WHERE excluded.seen_at >= usage.seen_at`)
		if err != nil {
			return err
		}
		defer func() { _ = st.Close() }()
		for _, u := range us {
			if _, err := st.ExecContext(ctx, u.Account, u.Scope, u.Minutes, u.UsedPercent, millis(u.ResetAt), millis(u.SeenAt), u.Account); err != nil {
				return err
			}
		}
		return nil
	})
}

// Usage 见 store.Store。
func (d *DB) Usage(ctx context.Context) ([]store.Usage, error) {
	rows, err := d.db.QueryContext(ctx, `SELECT account, scope, window_minutes, used_percent, reset_at, seen_at FROM usage
	ORDER BY account, scope, window_minutes`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []store.Usage
	for rows.Next() {
		var u store.Usage
		var reset, seen int64
		if err := rows.Scan(&u.Account, &u.Scope, &u.Minutes, &u.UsedPercent, &reset, &seen); err != nil {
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
	(at, request_id, key_name, user_name, model, plugin, platform, account, attempts, status, stream_failed, duration_ms,
	input_tokens, cache_read_tokens, cache_write_tokens, output_tokens, test, transport, upstream_transport, fail, events, harness)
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
			if _, err := st.ExecContext(ctx, millis(r.At), r.RequestID, r.Key, r.User, r.Model, r.Plugin, r.Platform, r.Account, r.Attempts, r.Status,
				boolInt(r.StreamFailed), r.Millis, in, cr, cw, out, boolInt(r.Test), r.Transport, r.UpstreamTransport, r.Fail, r.Events, r.Harness); err != nil {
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
	rows, err := d.db.QueryContext(ctx, `SELECT rowid, at, request_id, key_name, user_name, model, plugin, platform, account, attempts, status,
	stream_failed, duration_ms, `+outcomeSQL+`, input_tokens, cache_read_tokens, cache_write_tokens, output_tokens, test, transport, upstream_transport, fail, events, harness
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
		var in, cr, cw, ot sql.NullInt64
		if err := rows.Scan(&r.Seq, &at, &r.RequestID, &r.Key, &r.User, &r.Model, &r.Plugin, &r.Platform, &r.Account, &r.Attempts, &r.Status,
			&failed, &r.Millis, &r.Outcome, &in, &cr, &cw, &ot, &test, &r.Transport, &r.UpstreamTransport, &r.Fail, &r.Events, &r.Harness); err != nil {
			return nil, err
		}
		r.At, r.StreamFailed, r.Test = fromMillis(at), failed != 0, test != 0
		if in.Valid {
			r.Tokens = &store.Tokens{Input: in.Int64, CacheRead: cr.Int64, CacheWrite: cw.Int64, Output: ot.Int64}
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
