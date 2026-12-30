package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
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

// 第 33 版：旧平台改名、按旧地址/Key 证据保守回填 billing/preset，路由规则和请求记录的旧平台名也改。
func TestMigration33BillingPresetAndRename(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "old.db")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx, migrations[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx, `CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at BIGINT NOT NULL);
		INSERT INTO schema_migrations VALUES (32, 1);
		INSERT INTO accounts (id, platform, auth, format, note, proxy, base_url, options, headers, identity, max_concurrency, enabled, disabled_reason, disable_cooling, created_at)
		VALUES ('z1','zhipu','apikey','', '', '', 'https://open.bigmodel.cn/api/anthropic', '', '{}', '{}', 0, 1, '', 0, 1),
		       ('z2','zhipu','apikey','', '', '', 'https://open.bigmodel.cn/api/paas/v4', '', '{}', '{}', 0, 1, '', 0, 2),
		       ('k1','kimi','apikey','', '', '', 'https://api.kimi.com/coding', '', '{}', '{}', 0, 1, '', 0, 3),
		       ('k2','kimi','apikey','', '', '', 'https://api.moonshot.cn/v1', '', '{}', '{}', 0, 1, '', 0, 4),
		       ('b1','bailian','apikey','', '', '', 'https://token-plan.cn-beijing.maas.aliyuncs.com/apps/anthropic', '', '{}', '{}', 0, 1, '', 0, 5),
		       ('b2','bailian','apikey','', '', '', 'https://dashscope.aliyuncs.com/compatible-mode/v1', '', '{}', '{}', 0, 1, '', 0, 6),
		       ('m1','minimax','apikey','', '', '', 'https://api.minimax.cn/anthropic', '', '{}', '{}', 0, 1, '', 0, 7),
		       ('m2','minimax','apikey','', '', '', '', '', '{}', '{}', 0, 1, '', 0, 7),
		       ('z3','zhipu','apikey','', '', '', '', '', '{}', '{}', 0, 1, '', 0, 7),
		       ('b3','bailian','apikey','', '', '', '', '', '{}', '{}', 0, 1, '', 0, 7),
		       ('b4','bailian','apikey','', '', '', '', '', '{}', '{}', 0, 1, '', 0, 7),
		       ('k3','kimi','apikey','', '', '', '', '', '{}', '{}', 0, 1, '', 0, 7),
		       ('k4','kimi','apikey','', '', '', '', '', '{}', '{}', 0, 1, '', 0, 7),
		       ('a1','anthropic','oauth','claude','', '', '', '', '{}', '{}', 0, 1, '', 0, 8);
		INSERT INTO credentials (account, access_token, refresh_token, id_token, account_id, expires_at, state, updated_at, version,
			project_id, email, device_id, organization_uuid, organization_name, subscription_until)
		VALUES ('m1','sk-cp-test','', '', '', 0, 'ok', 0, 0, '', '', '', '', '', 0),
		       ('m2','plain-key','', '', '', 0, 'ok', 0, 0, '', '', '', '', '', 0),
		       ('b3','sk-sp-test','', '', '', 0, 'ok', 0, 0, '', '', '', '', '', 0),
		       ('b4','plain-key','', '', '', 0, 'ok', 0, 0, '', '', '', '', '', 0),
		       ('k3','sk-kimi-test','', '', '', 0, 'ok', 0, 0, '', '', '', '', '', 0),
		       ('k4','plain-key','', '', '', 0, 'ok', 0, 0, '', '', '', '', '', 0);
		INSERT INTO requests (at, request_id, key_name, user_name, harness, model, platform, account, attempts, status, stream_failed, duration_ms, test, transport, upstream_transport, fail, events)
		VALUES (1, 'r1', 'k', 'u', '', 'm', 'bailian', 'b1', 1, 200, 0, 1, 0, 'http', 'http', '', '');
		INSERT INTO routing_rules (pattern, enabled, position, stages, strategy, rebind_on, on_exhausted, note, updated_at)
		VALUES ('glm-*', 1, 0, '[{"targets":[{"type":"platform","target_id":"zhipu","weight":1}]}]', '', '', 'stop', '', 1),
		       ('mix', 1, 1, '[{"targets":[{"type":"account","target_id":"kimi","weight":1},{"type":"platform","target_id":"kimi","weight":1}]}]', '', '', 'stop', '', 2);
		INSERT INTO oauth_logins VALUES ('s','kimi','k1',0,'v','u','{}','',0,9999999999999);`); err != nil {
		t.Fatal(err)
	}
	_ = raw.Close()
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	rows, err := db.db.QueryContext(ctx, `SELECT id, platform, billing, preset FROM accounts ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	got := map[string][3]string{}
	for rows.Next() {
		var id, platform, billing, preset string
		if err := rows.Scan(&id, &platform, &billing, &preset); err != nil {
			t.Fatal(err)
		}
		got[id] = [3]string{platform, billing, preset}
	}
	want := map[string][3]string{
		"a1": {"anthropic", "subscription", "claude_sub"},
		"b1": {"aliyun", "subscription", "bailian_token_plan"},
		"b2": {"aliyun", "metered", "bailian_api"},
		"k1": {"moonshot", "subscription", "kimi_code"},
		"k2": {"moonshot", "metered", "moonshot_api"},
		"m1": {"minimax", "subscription", "minimax_token_plan"},
		"z1": {"zai", "subscription", "glm_coding_plan"},
		"z2": {"zai", "metered", "zai_api"},
		"z3": {"zai", "subscription", "glm_coding_plan"},
		"b3": {"aliyun", "subscription", "bailian_token_plan"},
		"b4": {"aliyun", "metered", ""},
		"k3": {"moonshot", "subscription", "kimi_code"},
		"k4": {"moonshot", "subscription", "kimi_code"},
		"m2": {"minimax", "metered", "minimax_api"},
	}
	for id, w := range want {
		if got[id] != w {
			t.Errorf("%s：得 %v，要 %v", id, got[id], w)
		}
	}
	var reqPlatform, stages string
	if err := db.db.QueryRowContext(ctx, `SELECT platform FROM requests WHERE request_id='r1'`).Scan(&reqPlatform); err != nil || reqPlatform != "aliyun" {
		t.Errorf("请求记录平台：%q %v", reqPlatform, err)
	}
	if err := db.db.QueryRowContext(ctx, `SELECT stages FROM routing_rules WHERE pattern='glm-*'`).Scan(&stages); err != nil || !strings.Contains(stages, `"target_id":"zai"`) {
		t.Errorf("路由规则平台：%q %v", stages, err)
	}
	var mix string
	if err := db.db.QueryRowContext(ctx, `SELECT stages FROM routing_rules WHERE pattern='mix'`).Scan(&mix); err != nil {
		t.Fatal(err)
	}
	var stages2 []struct {
		Targets []struct {
			Type     string `json:"type"`
			TargetID string `json:"target_id"`
		} `json:"targets"`
	}
	if err := json.Unmarshal([]byte(mix), &stages2); err != nil || len(stages2) != 1 || len(stages2[0].Targets) != 2 ||
		stages2[0].Targets[0].Type != "account" || stages2[0].Targets[0].TargetID != "kimi" ||
		stages2[0].Targets[1].Type != "platform" || stages2[0].Targets[1].TargetID != "moonshot" {
		t.Errorf("路由规则只改平台目标：%q %v", mix, err)
	}
	var oauthPlatform string
	if err := db.db.QueryRowContext(ctx, `SELECT platform FROM oauth_logins WHERE state='s'`).Scan(&oauthPlatform); err != nil || oauthPlatform != "moonshot" {
		t.Errorf("登录记录平台：%q %v", oauthPlatform, err)
	}
}

// 第 34 版：删掉旧的直接配置列，加阿里云 OAuth 查询凭据三列。
func TestMigration34QueryOAuthColumns(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	rows, err := db.db.QueryContext(ctx, `PRAGMA table_info(credentials)`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	cols := map[string]bool{}
	for rows.Next() {
		var cid, notnull, pk int
		var name, typ string
		var dflt any
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			t.Fatal(err)
		}
		cols[name] = true
	}
	for _, gone := range []string{"query_access_key_id", "query_secret_access_key"} {
		if cols[gone] {
			t.Errorf("旧列 %s 还在", gone)
		}
	}
	for _, want := range []string{"query_oauth_refresh_token", "query_oauth_access_token", "query_oauth_expires_at"} {
		if !cols[want] {
			t.Errorf("缺列 %s", want)
		}
	}
}
