package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
)

// baseVersion 是下面 migrations 第一项的版本号。更早的表结构（按插件编号记号的）不在这里升级：
// 用 scripts/v4convert 离线转换。
const baseVersion = 32

// migrations 是按序执行的表结构改动。第 i 项是版本 baseVersion+i。只往后加，不改已有的项。
//
// 写法照顾以后的 PostgreSQL：时刻存 BIGINT（unix 毫秒），布尔存 INTEGER（0、1），JSON 存 TEXT，
// 改写用 INSERT … ON CONFLICT … DO UPDATE，两边语义一样。
var migrations = []string{
	// 第 32 版：整份表结构。列的意思见 store 包里对应的类型。
	// 列名写 user_name 不写 user：user 在 PostgreSQL 里是保留字。
	`
CREATE TABLE revision (
	id INTEGER PRIMARY KEY CHECK (id = 1),
	n  BIGINT NOT NULL
);
INSERT INTO revision (id, n) VALUES (1, 0);

CREATE TABLE accounts (
 generation INTEGER PRIMARY KEY AUTOINCREMENT,
 id TEXT NOT NULL UNIQUE,
	platform        TEXT NOT NULL,
	auth            TEXT NOT NULL,
	format          TEXT NOT NULL,
	note            TEXT NOT NULL,
	proxy           TEXT NOT NULL,
	base_url        TEXT NOT NULL,
	options         TEXT NOT NULL,
	headers         TEXT NOT NULL,
	identity        TEXT NOT NULL,
	max_concurrency INTEGER NOT NULL,
	enabled         INTEGER NOT NULL,
	disabled_reason TEXT NOT NULL,
	disable_cooling INTEGER NOT NULL,
	created_at      BIGINT NOT NULL
);

CREATE TABLE credentials (
	account            TEXT PRIMARY KEY REFERENCES accounts (id) ON DELETE CASCADE,
	access_token       TEXT NOT NULL,
	refresh_token      TEXT NOT NULL,
	id_token           TEXT NOT NULL,
	account_id         TEXT NOT NULL,
	expires_at         BIGINT NOT NULL,
	state              TEXT NOT NULL,
	updated_at         BIGINT NOT NULL,
	version            BIGINT NOT NULL DEFAULT 0,
	project_id         TEXT NOT NULL,
	email              TEXT NOT NULL,
	device_id          TEXT NOT NULL,
	organization_uuid  TEXT NOT NULL,
	organization_name  TEXT NOT NULL,
	refreshed_at       BIGINT NOT NULL DEFAULT 0,
	refresh_error      TEXT NOT NULL DEFAULT '',
	subscription_until BIGINT NOT NULL
);

CREATE TABLE refresh_leases (
	account  TEXT PRIMARY KEY REFERENCES accounts (id) ON DELETE CASCADE,
	holder   TEXT NOT NULL,
	until_at BIGINT NOT NULL
);

CREATE TABLE cooldowns (
	account  TEXT NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
	model    TEXT NOT NULL,
	until_at BIGINT NOT NULL,
	reason   TEXT NOT NULL,
	rule     TEXT NOT NULL,
	level    INTEGER NOT NULL,
	PRIMARY KEY (account, model)
);

CREATE TABLE account_models (
	account    TEXT PRIMARY KEY REFERENCES accounts (id) ON DELETE CASCADE,
	models     TEXT NOT NULL,
	fetched_at BIGINT NOT NULL,
	error      TEXT NOT NULL
);

CREATE TABLE usage (
	account        TEXT NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
	scope          TEXT NOT NULL,
	window_minutes INTEGER NOT NULL,
	used_percent   DOUBLE PRECISION NOT NULL,
	reset_at       BIGINT NOT NULL,
	seen_at        BIGINT NOT NULL,
	PRIMARY KEY (account, scope, window_minutes)
);

CREATE TABLE credits (
	account    TEXT PRIMARY KEY REFERENCES accounts (id) ON DELETE CASCADE,
	cards      TEXT NOT NULL,
	cards_at   BIGINT NOT NULL,
	balance    DOUBLE PRECISION,
	currency   TEXT NOT NULL,
	balance_at BIGINT NOT NULL
);

CREATE TABLE plans (
	account TEXT PRIMARY KEY REFERENCES accounts (id) ON DELETE CASCADE,
	name    TEXT NOT NULL,
	seen_at BIGINT NOT NULL
);

CREATE TABLE requests (
	at                 BIGINT NOT NULL,
	request_id         TEXT NOT NULL,
	key_name           TEXT NOT NULL,
	user_name          TEXT NOT NULL,
	harness            TEXT NOT NULL,
	model              TEXT NOT NULL,
	platform           TEXT NOT NULL,
	account            TEXT NOT NULL,
	attempts           INTEGER NOT NULL,
	status             INTEGER NOT NULL,
	stream_failed      INTEGER NOT NULL,
	duration_ms        BIGINT NOT NULL,
	first_token_ms     BIGINT,
	input_tokens       BIGINT,
	cache_read_tokens  BIGINT,
	cache_write_tokens BIGINT,
	output_tokens      BIGINT,
	test               INTEGER NOT NULL,
	transport          TEXT NOT NULL,
	upstream_transport TEXT NOT NULL,
	fail               TEXT NOT NULL,
	events             TEXT NOT NULL
);
CREATE INDEX requests_at ON requests (at);
CREATE INDEX requests_platform_at ON requests (platform, at);

CREATE TABLE users (
	name          TEXT PRIMARY KEY,
	admin         INTEGER NOT NULL,
	enabled       INTEGER NOT NULL,
	note          TEXT NOT NULL,
	password_hash TEXT NOT NULL,
	failed        INTEGER NOT NULL,
	locked_until  BIGINT NOT NULL,
	password_at   BIGINT NOT NULL,
	created_at    BIGINT NOT NULL
);

CREATE TABLE user_sessions (
	token_sha256 TEXT PRIMARY KEY,
	user_name    TEXT NOT NULL REFERENCES users (name) ON DELETE CASCADE,
	created_at   BIGINT NOT NULL,
	expires_at   BIGINT NOT NULL
);
CREATE INDEX user_sessions_user ON user_sessions (user_name);

CREATE TABLE keys (
	name       TEXT PRIMARY KEY,
	sha256     TEXT NOT NULL UNIQUE,
	user_name  TEXT NOT NULL REFERENCES users (name) ON DELETE CASCADE,
	created_at BIGINT NOT NULL
);
CREATE INDEX keys_user ON keys (user_name);

CREATE TABLE oauth_logins (
	state      TEXT PRIMARY KEY,
	platform   TEXT NOT NULL,
	account    TEXT NOT NULL,
	relogin    INTEGER NOT NULL,
	verifier   TEXT NOT NULL,
	user_name  TEXT NOT NULL,
	settings   TEXT NOT NULL,
	proxy      TEXT NOT NULL,
	created_at BIGINT NOT NULL,
	expires_at BIGINT NOT NULL
);

CREATE TABLE routing_rules (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	pattern      TEXT NOT NULL UNIQUE,
	enabled      INTEGER NOT NULL,
	position     INTEGER NOT NULL,
	stages       TEXT NOT NULL,
	strategy     TEXT NOT NULL,
	rebind_on    TEXT NOT NULL,
	on_exhausted TEXT NOT NULL,
	note         TEXT NOT NULL,
	updated_at   BIGINT NOT NULL
);
`,
	// 第 33 版：账号计费方式和产品预设；平台改名（bailian→aliyun、kimi→moonshot、zhipu→zai）；凭据加可选查询凭据列。
	`
ALTER TABLE accounts ADD COLUMN preset TEXT NOT NULL DEFAULT '';
ALTER TABLE accounts ADD COLUMN billing TEXT NOT NULL DEFAULT '';
ALTER TABLE credentials ADD COLUMN query_access_key_id TEXT NOT NULL DEFAULT '';
ALTER TABLE credentials ADD COLUMN query_secret_access_key TEXT NOT NULL DEFAULT '';

UPDATE accounts SET platform = CASE platform
	WHEN 'bailian' THEN 'aliyun'
	WHEN 'kimi' THEN 'moonshot'
	WHEN 'zhipu' THEN 'zai'
	ELSE platform END;

-- 默认先保守设为按量；订阅入口按旧地址/Key 证据识别，认不出的不猜成订阅。
UPDATE accounts SET billing = 'subscription' WHERE billing = '' AND auth = 'oauth';
UPDATE accounts SET billing = 'metered' WHERE billing = '';
UPDATE accounts SET preset = 'claude_sub' WHERE preset = '' AND platform = 'anthropic' AND auth = 'oauth';
UPDATE accounts SET preset = 'anthropic_api' WHERE preset = '' AND platform = 'anthropic' AND auth <> 'oauth';
UPDATE accounts SET preset = 'chatgpt_codex' WHERE preset = '' AND platform = 'openai' AND auth = 'oauth';
UPDATE accounts SET preset = 'antigravity' WHERE preset = '' AND platform = 'google' AND auth = 'oauth';
UPDATE accounts SET preset = 'deepseek_api' WHERE preset = '' AND platform = 'deepseek';

UPDATE accounts SET billing = 'subscription', preset = 'bailian_token_plan'
	WHERE preset = '' AND platform = 'aliyun' AND lower(base_url) LIKE '%token-plan.%maas.aliyuncs.com%';
UPDATE accounts SET billing = 'subscription', preset = 'qianwen_token_plan'
	WHERE preset = '' AND platform = 'aliyun' AND lower(base_url) LIKE '%token-plan.maas.qianwenaiapi.com%';
UPDATE accounts SET billing = 'subscription', preset = 'qwencloud_token_plan'
	WHERE preset = '' AND platform = 'aliyun' AND lower(base_url) LIKE '%token-plan.maas.qwencloudapi.com%';
UPDATE accounts SET preset = 'bailian_api'
	WHERE preset = '' AND platform = 'aliyun' AND lower(base_url) LIKE '%dashscope.aliyuncs.com%';

UPDATE accounts SET billing = 'subscription', preset = 'bailian_token_plan'
	WHERE preset = '' AND platform = 'aliyun' AND base_url = ''
		AND EXISTS (SELECT 1 FROM credentials c WHERE c.account = accounts.id AND c.access_token LIKE 'sk-sp-%');

UPDATE accounts SET preset = 'zai_api'
	WHERE preset = '' AND platform = 'zai' AND lower(base_url) LIKE '%/api/paas/v4%';
UPDATE accounts SET billing = 'subscription', preset = 'glm_coding_plan'
	WHERE preset = '' AND platform = 'zai' AND (
		base_url = '' OR
		lower(base_url) LIKE '%open.bigmodel.cn/api/coding/%' OR lower(base_url) LIKE '%open.bigmodel.cn/api/anthropic%' OR
		lower(base_url) LIKE '%open.bigmodel.cn/api/v1%' OR lower(base_url) LIKE '%api.z.ai/api/coding/%' OR
		lower(base_url) LIKE '%api.z.ai/api/anthropic%');
UPDATE accounts SET preset = 'moonshot_api'
	WHERE preset = '' AND platform = 'moonshot' AND (lower(base_url) LIKE '%api.moonshot.cn%' OR lower(base_url) LIKE '%api.moonshot.ai%');
UPDATE accounts SET billing = 'subscription', preset = 'kimi_code'
	WHERE preset = '' AND platform = 'moonshot' AND (base_url = '' OR lower(base_url) LIKE '%api.kimi.com/coding%'
		OR EXISTS (SELECT 1 FROM credentials c WHERE c.account = accounts.id AND c.access_token LIKE 'sk-kimi-%'));
UPDATE accounts SET billing = 'subscription', preset = 'minimax_token_plan'
	WHERE preset = '' AND platform = 'minimax' AND EXISTS (SELECT 1 FROM credentials c WHERE c.account = accounts.id AND c.access_token LIKE 'sk-cp-%');
UPDATE accounts SET preset = 'minimax_api'
	WHERE preset = '' AND platform = 'minimax';

UPDATE requests SET platform = CASE platform
	WHEN 'bailian' THEN 'aliyun'
	WHEN 'kimi' THEN 'moonshot'
	WHEN 'zhipu' THEN 'zai'
	ELSE platform END;

UPDATE oauth_logins SET platform = CASE platform
	WHEN 'bailian' THEN 'aliyun'
	WHEN 'kimi' THEN 'moonshot'
	WHEN 'zhipu' THEN 'zai'
	ELSE platform END;

`,
	// 第 34 版：额度查询凭据改成阿里云 OAuth 会话（删掉旧的直接配置列）。
	`
ALTER TABLE credentials DROP COLUMN query_access_key_id;
ALTER TABLE credentials DROP COLUMN query_secret_access_key;
ALTER TABLE credentials ADD COLUMN query_oauth_refresh_token TEXT NOT NULL DEFAULT '';
ALTER TABLE credentials ADD COLUMN query_oauth_access_token TEXT NOT NULL DEFAULT '';
ALTER TABLE credentials ADD COLUMN query_oauth_expires_at BIGINT NOT NULL DEFAULT 0;
`,
}

// migrate 把表结构升到最新。每个版本一个事务；事务一开始就拿写锁（_txlock=immediate），
// 所以两个进程同时打开同一个文件时，后来的等前一个做完，再看版本号，不会重复执行。
func migrate(ctx context.Context, db *sql.DB) error {
	if _, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
	version    INTEGER PRIMARY KEY,
	applied_at BIGINT NOT NULL
)`); err != nil {
		return fmt.Errorf("建版本号表：%w", err)
	}
	var top int
	if err := db.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&top); err != nil {
		return err
	}
	latest := baseVersion + len(migrations) - 1
	if top > latest {
		return fmt.Errorf("表结构是第 %d 版，这个 rosetta 只认识到第 %d 版，换新的 rosetta", top, latest)
	}
	if top > 0 && top < baseVersion {
		return fmt.Errorf("表结构是第 %d 版，太旧，这个 rosetta 从第 %d 版起；先停掉服务，用 scripts/v4convert 转换", top, baseVersion)
	}
	for i, m := range migrations {
		if err := migrateOne(ctx, db, baseVersion+i, m); err != nil {
			return fmt.Errorf("升到表结构第 %d 版：%w", baseVersion+i, err)
		}
	}
	return nil
}

func migrateOne(ctx context.Context, db *sql.DB, version int, stmts string) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations WHERE version = ?`, version).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, stmts); err != nil {
		return err
	}
	if version == 33 {
		if err := renameRoutingPlatforms(ctx, tx); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)`, version, nowMillis()); err != nil {
		return err
	}
	return tx.Commit()
}

// renameRoutingPlatforms 把路由规则里平台目标的旧平台名换成新名（第 33 版平台改名）。
// 只改 type 是 platform 的目标，账号目标的名字不动。
func renameRoutingPlatforms(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `SELECT id, stages FROM routing_rules`)
	if err != nil {
		return fmt.Errorf("读路由规则：%w", err)
	}
	type update struct {
		id  int64
		txt string
	}
	var updates []update
	renames := map[string]string{"bailian": "aliyun", "kimi": "moonshot", "zhipu": "zai"}
	for rows.Next() {
		var id int64
		var stages string
		if err := rows.Scan(&id, &stages); err != nil {
			_ = rows.Close()
			return fmt.Errorf("读路由规则：%w", err)
		}
		dec := json.NewDecoder(strings.NewReader(stages))
		dec.UseNumber()
		var list []map[string]any
		if err := dec.Decode(&list); err != nil {
			_ = rows.Close()
			return fmt.Errorf("路由规则 %d 的 stages 读不懂：%w", id, err)
		}
		changed := false
		for _, st := range list {
			targets, _ := st["targets"].([]any)
			for _, t := range targets {
				m, _ := t.(map[string]any)
				if m == nil || m["type"] != "platform" {
					continue
				}
				if idv, ok := m["target_id"].(string); ok {
					if nv, ok := renames[idv]; ok {
						m["target_id"] = nv
						changed = true
					}
				}
			}
		}
		if !changed {
			continue
		}
		out, err := json.Marshal(list)
		if err != nil {
			_ = rows.Close()
			return fmt.Errorf("路由规则 %d 写不回去：%w", id, err)
		}
		updates = append(updates, update{id, string(out)})
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("读路由规则：%w", err)
	}
	_ = rows.Close()
	for _, u := range updates {
		if _, err := tx.ExecContext(ctx, `UPDATE routing_rules SET stages = ? WHERE id = ?`, u.txt, u.id); err != nil {
			return fmt.Errorf("改路由规则 %d：%w", u.id, err)
		}
	}
	return nil
}
