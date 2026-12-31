package sqlite

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
)

// 新库直接建第 37 版干净 schema：单凭据表 + 固定 account_quota_oauth + plans 带订阅到期。
func TestOpenEmptyCleanSchema(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "rosetta.db")
	st, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	var top int
	if err := st.db.QueryRowContext(ctx, `SELECT MAX(version) FROM schema_migrations`).Scan(&top); err != nil || top != 37 {
		t.Fatalf("表结构版本：%d %v", top, err)
	}
	cols := func(table string) map[string]bool {
		rows, err := st.db.QueryContext(ctx, `SELECT name FROM pragma_table_info(?)`, table)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rows.Close() }()
		out := map[string]bool{}
		for rows.Next() {
			var n string
			if err := rows.Scan(&n); err != nil {
				t.Fatal(err)
			}
			out[n] = true
		}
		return out
	}
	for _, c := range []string{"preset", "billing"} {
		if !cols("accounts")[c] {
			t.Fatalf("accounts 缺列 %s", c)
		}
	}
	cred := cols("credentials")
	for _, c := range []string{"subscription_until", "query_oauth_refresh_token", "slot"} {
		if cred[c] {
			t.Fatalf("credentials 不该有列 %s", c)
		}
	}
	if q := cols("account_quota_oauth"); !q["refresh_token"] || !q["lease_holder"] {
		t.Fatalf("account_quota_oauth 列：%v", q)
	}
	if p := cols("plans"); !p["subscription_until"] || p["source_slot"] {
		t.Fatalf("plans 列：%v", p)
	}
}

// 旧表结构（任何 v37 以前的库）直接拒绝，不做运行时迁移。
func TestOpenRejectsOldSchema(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at BIGINT NOT NULL); INSERT INTO schema_migrations VALUES (36, 1)`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	if _, err := Open(ctx, path); err == nil || !strings.Contains(err.Error(), "太旧") || !strings.Contains(err.Error(), "重建数据库") {
		t.Fatalf("旧库应拒绝：%v", err)
	}
}
