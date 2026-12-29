package sqlite

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
)

// 旧版的库（第 32 版以前）不在程序里升级：打开报错，说用哪个工具转换；不改库里的东西。比程序新的库也报错。
func TestOpenOtherVersions(t *testing.T) {
	for version, want := range map[int]string{31: "scripts/v4convert", baseVersion + len(migrations): "换新的 rosetta"} {
		ctx := context.Background()
		path := filepath.Join(t.TempDir(), "rosetta.db")
		raw, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = raw.Close() }()
		if _, err := raw.ExecContext(ctx, `CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at BIGINT NOT NULL);
			INSERT INTO schema_migrations VALUES (?, 1)`, version); err != nil {
			t.Fatal(err)
		}
		if db, err := Open(ctx, path); err == nil || !strings.Contains(err.Error(), want) {
			if db != nil {
				_ = db.Close()
			}
			t.Errorf("第 %d 版的库：%v，要“%s”", version, err, want)
		}
		var tables int
		if err := raw.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'table'`).Scan(&tables); err != nil || tables != 1 {
			t.Errorf("第 %d 版的库被改了：%d 张表 %v", version, tables, err)
		}
	}
}

// 空库建出最新的表结构：没有用户，修订号是 0。
func TestOpenEmpty(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "fresh.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if us, err := db.Users(ctx); err != nil || len(us) != 0 {
		t.Fatalf("空库不该有用户：%+v %v", us, err)
	}
	if n, err := db.Revision(ctx); err != nil || n != 0 {
		t.Fatalf("空库的修订号：%d %v", n, err)
	}
}
