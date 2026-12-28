package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"rosetta/account"
	"rosetta/store"
)

// 第 1 版的库升到最新：已有的 key 归到用户 unassigned（普通用户、启用）。
func TestMigrateKeysToUnassigned(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "rosetta.db")
	raw, err := sql.Open("sqlite", path+"?_txlock=immediate")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx, `CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at BIGINT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if err := migrateOne(ctx, raw, 1, migrations[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx, `INSERT INTO keys (name, sha256, created_at) VALUES ('old', ?, 1)`,
		"0000000000000000000000000000000000000000000000000000000000000000"); err != nil {
		t.Fatal(err)
	}
	_ = raw.Close()
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	ks, err := db.Keys(ctx)
	if err != nil || len(ks) != 1 || ks[0].User != store.UnassignedUser || ks[0].Name != "old" {
		t.Fatalf("升级后的 key：%+v %v", ks, err)
	}
	u, err := db.User(ctx, store.UnassignedUser)
	if err != nil || u.Admin || !u.Enabled || u.CreatedAt.UnixMilli() != 1 {
		t.Fatalf("unassigned：%+v %v", u, err)
	}
}

// 第 2 版的库升到最新：已有的号凭据类型是 oauth。
func TestMigrateAccountAuth(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "rosetta.db")
	raw, err := sql.Open("sqlite", path+"?_txlock=immediate")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx, `CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at BIGINT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	for v := 1; v <= 2; v++ {
		if err := migrateOne(ctx, raw, v, migrations[v-1]); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := raw.ExecContext(ctx, `INSERT INTO accounts (id, upstream, headers, enabled, created_at) VALUES ('cx01', 'up-cx', '{}', 1, 1)`); err != nil {
		t.Fatal(err)
	}
	_ = raw.Close()
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	as, err := db.Accounts(ctx)
	if err != nil || len(as) != 1 || as[0].Auth != account.AuthOAuth {
		t.Fatalf("升级后的号：%+v %v", as, err)
	}
}

// 空库升到最新：不建 unassigned。
func TestMigrateEmpty(t *testing.T) {
	ctx := context.Background()
	fresh, err := Open(ctx, filepath.Join(t.TempDir(), "fresh.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = fresh.Close() }()
	if us, err := fresh.Users(ctx); err != nil || len(us) != 0 {
		t.Fatalf("空库不该有用户：%+v %v", us, err)
	}
}

// 第 9 版的库升到最新：已有的请求记录按现在的号、key 补上游和主人；号、key 已删的留空。
func TestMigrateRequestUpstreamUser(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "rosetta.db")
	raw, err := sql.Open("sqlite", path+"?_txlock=immediate")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx, `CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at BIGINT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	for v := 1; v <= 9; v++ {
		if err := migrateOne(ctx, raw, v, migrations[v-1]); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{
		`INSERT INTO accounts (id, upstream, headers, enabled, created_at) VALUES ('cx01', 'up-cx', '{}', 1, 1)`,
		`INSERT INTO users (name, admin, enabled, note, password_hash, failed, locked_until, password_at, created_at) VALUES ('bob', 0, 1, '', '', 0, 0, 0, 1)`,
		`INSERT INTO keys (name, sha256, user_name, created_at) VALUES ('laptop', 'aa', 'bob', 1)`,
		`INSERT INTO requests (at, request_id, key_name, model, account, attempts, status, duration_ms) VALUES (1, 'r1', 'laptop', 'm', 'cx01', 1, 200, 5)`,
		`INSERT INTO requests (at, request_id, key_name, model, account, attempts, status, duration_ms) VALUES (2, 'r2', 'gone', 'm', 'cx09', 1, 502, 5)`,
	} {
		if _, err := raw.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	_ = raw.Close()
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	rs, err := db.Requests(ctx, store.RequestQuery{Limit: 10})
	if err != nil || len(rs) != 2 {
		t.Fatalf("%+v %v", rs, err)
	}
	got := fmt.Sprintf("%s/%s/%s %s/%s/%s", rs[1].Plugin, rs[1].User, rs[1].Outcome, rs[0].Plugin, rs[0].User, rs[0].Outcome)
	if want := "up-cx/bob/ok //upstream_error"; got != want {
		t.Fatalf("补上的上游、主人（号、key 已删的留空）：得 %s，要 %s", got, want)
	}
	// 第 12 版加的 token 数、第 28 版加的首字耗时：旧行不知道，读回 nil（不是 0）
	if rs[0].Tokens != nil || rs[1].Tokens != nil || rs[0].FirstTokenMS != nil || rs[1].FirstTokenMS != nil {
		t.Fatalf("旧行的 token 数和首字耗时应为空：%+v %+v", rs[0], rs[1])
	}
}

// openFrom 建一个表结构第 version 版的库，跑 inserts，再用 Open 升到最新。测试结束时关掉。
func openFrom(t *testing.T, version int, inserts ...string) *DB {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "rosetta.db")
	raw, err := sql.Open("sqlite", path+"?_txlock=immediate")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx, `CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at BIGINT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	for v := 1; v <= version; v++ {
		if err := migrateOne(ctx, raw, v, migrations[v-1]); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range inserts {
		if _, err := raw.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	_ = raw.Close()
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// 第 10 版的库升到最新（第 11 版：去掉上游，号记用哪个插件）：号原来的上游名挪进 Legacy，插件先空着，新字段是零值；
// 请求记录的上游列改叫插件，旧值照留。迁移以后能用 MigrateAccount 写上插件，只能写一次。
func TestMigrateAccountPlugin(t *testing.T) {
	ctx := context.Background()
	db := openFrom(t, 10,
		`INSERT INTO accounts (id, upstream, headers, enabled, created_at, max_concurrency) VALUES ('ds01', 'deepseek', '{"X-A":"1"}', 1, 1, 3)`,
		`INSERT INTO requests (at, request_id, key_name, model, account, attempts, status, duration_ms, upstream) VALUES (1, 'r1', 'k', 'm', 'ds01', 1, 200, 5, 'deepseek')`)
	one := func() string {
		t.Helper()
		as, err := db.Accounts(ctx)
		if err != nil || len(as) != 1 {
			t.Fatalf("%+v %v", as, err)
		}
		a := as[0]
		return fmt.Sprintf("%q %q %d %q %q %q %d %v", a.Plugin, a.Legacy, a.Priority, a.BaseURL, a.Format, a.Options, a.MaxConcurrency, a.Headers)
	}
	if got, want := one(), `"" "deepseek" 0 "" "" "" 3 map[X-A:1]`; got != want {
		t.Fatalf("升级后的号：得 %s，要 %s", got, want)
	}
	rs, err := db.Requests(ctx, store.RequestQuery{Limit: 10})
	if err != nil || len(rs) != 1 || rs[0].Plugin != "deepseek" {
		t.Fatalf("请求记录的上游列改叫插件，旧值照留：%+v %v", rs, err)
	}
	base, format := "https://api.deepseek.com/anthropic", "claude"
	if err := db.MigrateAccount(ctx, "ds01", "compatible", store.AccountChange{BaseURL: &base, Format: &format}); err != nil {
		t.Fatal(err)
	}
	if got, want := one(), `"compatible" "" 0 "https://api.deepseek.com/anthropic" "claude" "" 3 map[X-A:1]`; got != want {
		t.Fatalf("迁移后的号：得 %s，要 %s", got, want)
	}
	if err := db.MigrateAccount(ctx, "ds01", "anthropic", store.AccountChange{}); err == nil {
		t.Fatal("已有插件的号再迁移应报错（插件建号后不能改）")
	}
	if err := db.MigrateAccount(ctx, "nope", "anthropic", store.AccountChange{}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("没有的号：%v", err)
	}
}

// 第 13 版：预置插件改名，号和请求记录一起改；别的插件不动。
func TestMigratePluginRename(t *testing.T) {
	ctx := context.Background()
	var ins []string
	for i, p := range []string{"claude", "codex", "antigravity", "compatible"} {
		ins = append(ins,
			fmt.Sprintf(`INSERT INTO accounts (id, legacy_upstream, plugin, headers, enabled, created_at) VALUES ('a%d', '', '%s', '{}', 1, %d)`, i, p, i),
			fmt.Sprintf(`INSERT INTO requests (at, request_id, key_name, model, account, attempts, status, duration_ms, plugin) VALUES (%d, 'r%d', 'k', 'm', 'a%d', 1, 200, 5, '%s')`, i+1, i, i, p))
	}
	db := openFrom(t, 12, ins...)
	as, err := db.Accounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, a := range as {
		got = append(got, a.Plugin)
	}
	if s := strings.Join(got, ","); s != "anthropic,openai,google,compatible" {
		t.Fatalf("号的插件：%s", s)
	}
	rs, err := db.Requests(ctx, store.RequestQuery{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	got = got[:0]
	for _, r := range rs {
		got = append(got, r.Plugin)
	}
	if s := strings.Join(got, ","); s != "compatible,google,openai,anthropic" {
		t.Fatalf("请求记录的插件：%s", s)
	}
}

// 第 15 版：额度窗口加 scope，主键改成 (account, scope, window_minutes)；旧行的 scope 是空串，值都留着。
func TestMigrateUsageScope(t *testing.T) {
	ctx := context.Background()
	db := openFrom(t, 14,
		`INSERT INTO accounts (id, legacy_upstream, plugin, headers, enabled, created_at) VALUES ('cx01', '', 'openai', '{}', 1, 1)`,
		`INSERT INTO usage (account, window_minutes, used_percent, reset_at, seen_at) VALUES ('cx01', 300, 12.5, 5000, 4000)`)
	us, err := db.Usage(ctx)
	if err != nil || len(us) != 1 || us[0].Scope != "" || us[0].Minutes != 300 || us[0].UsedPercent != 12.5 ||
		us[0].ResetAt.UnixMilli() != 5000 || us[0].SeenAt.UnixMilli() != 4000 {
		t.Fatalf("升级后的额度：%+v %v", us, err)
	}
}
