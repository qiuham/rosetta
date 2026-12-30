package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"rosetta/store/sqlite"
)

// oldVersion 是能转换的表结构版本。
const oldVersion = 31

// fileURI 是 SQLite 的 file: 写法；mode 是 ro 或 rw（都不会建新文件）。
func fileURI(path, mode string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return (&url.URL{Scheme: "file", Path: abs, RawQuery: "mode=" + mode}).String(), nil
}

// settle 查旧库没有别的进程开着，再把 WAL 并回数据库文件，备份一个文件就够。
// 切出 WAL 要独占整个库，别的进程还开着时 SQLite 回“database is locked”。数据不变；旧程序再打开时会切回 WAL。
func settle(ctx context.Context, path string) error {
	uri, err := fileURI(path, "rw")
	if err != nil {
		return err
	}
	db, err := sql.Open("sqlite", uri)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	var mode string
	if err := db.QueryRowContext(ctx, `PRAGMA journal_mode = DELETE`).Scan(&mode); err != nil {
		return fmt.Errorf("数据库 %s 占用不了，先停掉 rosetta：%w", path, err)
	}
	if mode != "delete" {
		return fmt.Errorf("数据库 %s 切不出 WAL，还是 %s", path, mode)
	}
	return nil
}

// copied 是两边列名一样、整张照搬的表。
// 不搬的：refresh_leases、oauth_logins（几分钟就过期，服务停着没有用）、upstream_versions（早就不用）、路由规则（写法不同）。
var copied = []string{"users", "keys", "user_sessions", "cooldowns", "account_models", "usage", "credits", "plans"}

// 旧叫法 → 新叫法。平台、客户端只有这几个改了名，别的（已经没有号的平台、不再认的客户端）在请求记录里照旧留着。
const (
	platformSQL = `CASE platform WHEN 'antigravity' THEN 'google' ELSE platform END`
	harnessSQL  = `CASE harness WHEN 'codex' THEN 'codex_cli' WHEN 'agy' THEN 'antigravity_cli' ELSE harness END`
)

// convertDB 按旧库 from（只读）建新库 to。新库的表结构由 store/sqlite 建。
func convertDB(ctx context.Context, from, to string, c *converter) error {
	st, err := sqlite.Open(ctx, to)
	if err != nil {
		return err
	}
	if err := st.Close(); err != nil {
		return err
	}
	db, err := sql.Open("sqlite", to+"?_pragma=foreign_keys(1)")
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1) // ATTACH 只对一个连接有效
	src, err := fileURI(from, "ro")
	if err != nil {
		return err
	}
	// 没有 -wal 就没有进程开着它：当成不变的文件读，不在旁边建 -wal、-shm（试跑不能往配置目录里写）。
	if _, err := os.Stat(from + "-wal"); errors.Is(err, fs.ErrNotExist) {
		src += "&immutable=1"
	}
	if _, err := db.ExecContext(ctx, `ATTACH DATABASE ? AS old`, src); err != nil {
		return fmt.Errorf("打开旧库 %s：%w", from, err)
	}
	// 一个事务读完旧库：试跑时服务可能还在写，读到的是同一时刻的。
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	c.ctx, c.tx = ctx, tx
	if err := c.run(); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if _, err := db.ExecContext(ctx, `DETACH DATABASE old`); err != nil {
		return err
	}
	var mode, ok string
	if err := db.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&ok); err != nil {
		return err
	}
	if ok != "ok" {
		return fmt.Errorf("新库没通过完整性检查：%s", ok)
	}
	// 并回一个文件再换上。
	if err := db.QueryRowContext(ctx, `PRAGMA journal_mode = DELETE`).Scan(&mode); err != nil {
		return err
	}
	return db.Close()
}

type converter struct {
	ctx     context.Context
	tx      *sql.Tx
	plugins pluginTypes
	google  headerUse // google 平台设置里请求头的写法
	o       options
	report  func(string, ...any)
}

func (c *converter) count(q string) (int, error) {
	var n int
	err := c.tx.QueryRowContext(c.ctx, q).Scan(&n)
	return n, err
}

func (c *converter) exec(q string, args ...any) error {
	_, err := c.tx.ExecContext(c.ctx, q, args...)
	return err
}

func (c *converter) run() error {
	v, err := c.count(`SELECT COALESCE(MAX(version), 0) FROM old.schema_migrations`)
	if err != nil {
		return fmt.Errorf("读旧库的版本：%w", err)
	}
	if v != oldVersion {
		return fmt.Errorf("旧库的表结构是第 %d 版，只能转换第 %d 版；更旧的先用 0.1.23 打开一次升上来", v, oldVersion)
	}
	if err := errors.Join(c.rules(), c.accounts()); err != nil {
		return err // 要人定的一次列全
	}
	return c.rest()
}

// rules 查旧的路由规则：写法不同，不迁移；有的话要人确认丢掉。
func (c *converter) rules() error {
	rows, err := c.tx.QueryContext(c.ctx, `SELECT r.pattern, r.enabled, r.fallback_rest,
	COALESCE((SELECT GROUP_CONCAT('第' || (tier + 1) || '层 ' || target_type || ':' || target_id || '×' || weight, '，')
		FROM (SELECT * FROM old.routing_targets t WHERE t.rule_id = r.id ORDER BY tier, seq)), '')
	FROM old.routing_rules r ORDER BY r.sort_order, r.id`)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	n := 0
	for rows.Next() {
		var pattern, targets string
		var enabled, rest bool
		if err := rows.Scan(&pattern, &enabled, &rest, &targets); err != nil {
			return err
		}
		n++
		c.report("旧路由规则 %s（启用 %v，用完后用其余账号 %v）：%s", pattern, enabled, rest, targets)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if n > 0 && !c.o.discardRules {
		return fmt.Errorf("有 %d 条旧路由规则（列在上面），转换不迁移它们；确认丢掉加 --discard-routing-rules，以后在网页上重建", n)
	}
	return nil
}

// accounts 搬号，插件换成平台；google 号设置里的 agy.headers 并进 headers。
func (c *converter) accounts() error {
	rows, err := c.tx.QueryContext(c.ctx, `SELECT a.id, a.plugin, a.platform, a.options, a.auth, a.base_url,
	COALESCE((SELECT access_token FROM old.credentials c WHERE c.account = a.id), '')
	FROM old.accounts a ORDER BY a.created_at, a.id`)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	to, options, auths, bases, keys := map[string]string{}, map[string]string{}, map[string]string{}, map[string]string{}, map[string]string{}
	var ids []string
	var errs []error
	for rows.Next() {
		var id, plugin, platform, opts, auth, base, key string
		if err := rows.Scan(&id, &plugin, &platform, &opts, &auth, &base, &key); err != nil {
			return err
		}
		p, err := c.platformOf(id, plugin, platform)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		ids, to[id], options[id], auths[id], bases[id], keys[id] = append(ids, id), p, opts, auth, base, key
		if p == "google" {
			next, err := moveOptions(opts, c.google)
			if err != nil {
				errs = append(errs, fmt.Errorf("账号 %s：%w", id, err))
			}
			if next != opts {
				options[id] = next
				c.report("账号 %s：设置里的 agy.headers 并进 headers", id)
			}
		}
		c.report("账号 %s：插件 %s、平台 %q → 平台 %s", id, plugin, platform, p)
	}
	errs = append(errs, rows.Err())
	for id := range c.o.platforms {
		if to[id] == "" {
			errs = append(errs, fmt.Errorf("--account-platform 写的号 %s 不存在", id))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	_ = rows.Close()
	const same = `auth, format, note, proxy, base_url, headers, identity, max_concurrency, enabled, disabled_reason, disable_cooling, created_at`
	inferenceSlotSQL := `CASE auth WHEN 'apikey' THEN 'api_key' ELSE 'oauth' END`
	for _, id := range ids {
		billing, preset := legacyBillingPreset(to[id], auths[id], bases[id], keys[id])
		if err := c.exec(`INSERT INTO main.accounts (id, platform, preset, billing, options, inference_slot, `+same+`) SELECT id, ?, ?, ?, ?, `+inferenceSlotSQL+`, `+same+` FROM old.accounts WHERE id = ?`, to[id], preset, billing, options[id], id); err != nil {
			return fmt.Errorf("搬账号 %s：%w", id, err)
		}
	}
	return nil
}

// legacyBillingPreset 按旧号证据推断计费方式和产品预设；认不出的按量、预设留空，不按平台名猜成订阅。
// 规则和数据库第 33 版迁移一致：旧默认地址（base_url 空串）在订阅入口的平台按订阅识别，并尽量补上按量预设。
func legacyBillingPreset(platform, auth, base, key string) (billing, preset string) {
	if renamed := map[string]string{"bailian": "aliyun", "kimi": "moonshot", "zhipu": "zai"}[platform]; renamed != "" {
		platform = renamed
	}
	if auth == "oauth" {
		billing = "subscription"
	}
	b := strings.ToLower(base)
	switch platform {
	case "anthropic":
		if auth == "oauth" {
			return "subscription", "claude_sub"
		}
		return "metered", "anthropic_api"
	case "openai":
		if auth == "oauth" {
			return "subscription", "chatgpt_codex"
		}
	case "google":
		if auth == "oauth" {
			return "subscription", "antigravity"
		}
	case "deepseek":
		return "metered", "deepseek_api"
	case "aliyun":
		switch {
		case strings.Contains(b, "token-plan.") && strings.Contains(b, ".maas.aliyuncs.com"):
			return "subscription", "bailian_token_plan"
		case strings.Contains(b, "token-plan.maas.qianwenaiapi.com"):
			return "subscription", "qianwen_token_plan"
		case strings.Contains(b, "token-plan.maas.qwencloudapi.com"):
			return "subscription", "qwencloud_token_plan"
		case strings.Contains(b, "dashscope.aliyuncs.com"):
			return "metered", "bailian_api"
		case b == "" && strings.HasPrefix(key, "sk-sp-"):
			return "subscription", "bailian_token_plan"
		}
	case "zai":
		switch {
		case strings.Contains(b, "/api/paas/v4"):
			return "metered", "zai_api"
		case b == "" || strings.Contains(b, "open.bigmodel.cn/api/coding/") || strings.Contains(b, "open.bigmodel.cn/api/anthropic") ||
			strings.Contains(b, "open.bigmodel.cn/api/v1") || strings.Contains(b, "api.z.ai/api/coding/") || strings.Contains(b, "api.z.ai/api/anthropic"):
			return "subscription", "glm_coding_plan"
		}
	case "moonshot":
		if strings.Contains(b, "api.moonshot.cn") || strings.Contains(b, "api.moonshot.ai") {
			return "metered", "moonshot_api"
		}
		if b == "" || strings.Contains(b, "api.kimi.com/coding") || strings.HasPrefix(key, "sk-kimi-") {
			return "subscription", "kimi_code"
		}
	case "minimax":
		if strings.HasPrefix(key, "sk-cp-") {
			return "subscription", "minimax_token_plan"
		}
		return "metered", "minimax_api"
	}
	if billing == "" {
		billing = "metered"
	}
	return billing, ""
}

// platformOf 是一个旧号的新平台。号的旧平台不是它的插件自己的平台时（例：用 deepseek 插件接的 minimax 号）不猜，要人指定。
func (c *converter) platformOf(id, plugin, old string) (string, error) {
	if p := c.o.platforms[id]; p != "" {
		return p, nil
	}
	t, _ := c.plugins.typeOf(plugin)
	p := platformOfType[t]
	if old == "antigravity" {
		old = "google"
	}
	if p == "" || (old != "" && old != p) || (old == "" && t == "compatible") {
		return "", fmt.Errorf("账号 %s（插件 %s、类型 %s、平台 %q）对不上内置平台：用 --account-platform %s=<平台> 指定（%s），或先在旧程序里删掉它",
			id, plugin, t, old, id, platformNames())
	}
	return p, nil
}

// credentials 搬旧库凭据表到推理槽位（按认证方式取 api_key / oauth）；旧的订阅到期先记到订阅快照（plans），等旧 plans 表搬完再合并。
func (c *converter) credentials() error {
	const cols = `account, access_token, refresh_token, id_token, account_id, expires_at, state, updated_at, version, project_id, email, device_id, organization_uuid, organization_name, refreshed_at, refresh_error`
	return c.exec(`INSERT INTO main.account_credentials (slot, kind, ` + cols + `)
		SELECT CASE a.auth WHEN 'apikey' THEN 'api_key' ELSE 'oauth' END, COALESCE(a.auth, 'oauth'), ` + cols + `
		FROM old.credentials c LEFT JOIN old.accounts a ON a.id = c.account`)
}

// sourceSlotSQL 是按账号平台/预设推来源槽位的表达式：
// 百炼额度/套餐归阿里云 OAuth 槽位，MiniMax 套餐归 MiniMax OAuth 槽位，其余归账号的推理槽位。
const sourceSlotSQL = `CASE
	WHEN a.platform = 'aliyun' AND a.preset = 'bailian_token_plan' THEN 'aliyun_oauth'
	WHEN a.platform = 'minimax' AND a.preset = 'minimax_token_plan' THEN 'minimax_oauth'
	ELSE a.inference_slot END`

// subscriptions 把旧凭据里的订阅到期并入订阅快照（plans），没有套餐行的号也补一行（名字空）；
// 旧用量/套餐/点数按账号所属入口标来源槽位。
func (c *converter) subscriptions() error {
	if err := c.exec(`UPDATE main.usage SET source_slot = CASE
		WHEN a.platform = 'aliyun' AND a.preset = 'bailian_token_plan' THEN 'aliyun_oauth'
		ELSE a.inference_slot END
		FROM main.accounts a WHERE a.id = main.usage.account`); err != nil {
		return err
	}
	if err := c.exec(`UPDATE main.credits SET source_slot = a.inference_slot
		FROM main.accounts a WHERE a.id = main.credits.account`); err != nil {
		return err
	}
	if err := c.exec(`UPDATE main.plans SET source_slot = ` + sourceSlotSQL + `,
		subscription_until = COALESCE((SELECT c.subscription_until FROM old.credentials c WHERE c.account = main.plans.account), 0)
		FROM main.accounts a WHERE a.id = main.plans.account`); err != nil {
		return err
	}
	return c.exec(`INSERT INTO main.plans (account, source_slot, name, subscription_until, seen_at)
		SELECT c.account, ` + sourceSlotSQL + `, '', c.subscription_until, c.updated_at
		FROM old.credentials c JOIN main.accounts a ON a.id = c.account
		WHERE c.subscription_until <> 0 AND NOT EXISTS (SELECT 1 FROM main.plans p WHERE p.account = c.account)`)
}

// rest 搬别的表，最后核对行数。
func (c *converter) rest() error {
	if err := c.credentials(); err != nil {
		return fmt.Errorf("搬凭据：%w", err)
	}
	for _, t := range copied {
		cols, err := c.columns(t)
		if err != nil {
			return err
		}
		if err := c.exec(`INSERT INTO main.` + t + ` (` + cols + `) SELECT ` + cols + ` FROM old.` + t); err != nil {
			return fmt.Errorf("搬表 %s：%w", t, err)
		}
	}
	if err := c.requests(); err != nil {
		return fmt.Errorf("搬表 requests：%w", err)
	}
	// 修订号接着旧的往上加。
	if err := c.exec(`UPDATE main.revision SET n = (SELECT n + 1 FROM old.revision WHERE id = 1) WHERE id = 1`); err != nil {
		return err
	}
	for _, t := range append([]string{"accounts", "requests", "credentials"}, copied...) {
		was, err := c.count(`SELECT COUNT(*) FROM old.` + t)
		if err != nil {
			return err
		}
		mainTable := t
		if t == "credentials" {
			mainTable = "account_credentials"
		}
		is, err := c.count(`SELECT COUNT(*) FROM main.` + mainTable)
		if err != nil {
			return err
		}
		if was != is {
			return fmt.Errorf("表 %s 搬了 %d 行，旧库有 %d 行", t, is, was)
		}
		c.report("表 %s：%d 行", t, is)
	}
	// 旧凭据里的订阅到期并入订阅快照，可能给没有套餐行的号补一行；放在行数核对之后，不影响旧表行数。
	if err := c.subscriptions(); err != nil {
		return fmt.Errorf("搬订阅到期：%w", err)
	}
	return nil
}

// columns 是旧库的表 t 的列名：旧库每一列新库都要有；新库多出来的列只能是这次重构加且有默认值的来源/到期列。
// 返回旧库列名（新库多出来的列用默认值），INSERT 只写旧库这些列。
func (c *converter) columns(t string) (string, error) {
	list := func(schema string) ([]string, error) {
		rows, err := c.tx.QueryContext(c.ctx, `SELECT name FROM pragma_table_info(?, ?)`, t, schema)
		if err != nil {
			return nil, err
		}
		defer func() { _ = rows.Close() }()
		var out []string
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				return nil, err
			}
			out = append(out, s)
		}
		slices.Sort(out)
		return out, rows.Err()
	}
	now, err := list("main")
	if err != nil {
		return "", err
	}
	old, err := list("old")
	if err != nil {
		return "", err
	}
	if len(now) == 0 {
		return "", fmt.Errorf("新库没有表 %s", t)
	}
	for _, col := range old {
		if !slices.Contains(now, col) {
			return "", fmt.Errorf("表 %s 的列对不上：旧 %v，新 %v", t, old, now)
		}
	}
	for _, col := range now {
		if slices.Contains(old, col) {
			continue
		}
		switch col {
		case "source_slot", "subscription_until":
			// 第 35 版加的列，有默认值；下面 subscriptions() 再回填需要的数据。
		default:
			return "", fmt.Errorf("表 %s 的列对不上：旧 %v，新 %v", t, old, now)
		}
	}
	return strings.Join(old, ", "), nil
}

// requests 搬请求记录，序号（rowid）不变。平台空着的旧行按插件补；认不出插件的留空。
func (c *converter) requests() error {
	const same = `at, request_id, key_name, user_name, model, account, attempts, status, stream_failed, duration_ms, first_token_ms,
	input_tokens, cache_read_tokens, cache_write_tokens, output_tokens, test, transport, upstream_transport, fail, events`
	if err := c.exec(`INSERT INTO main.requests (rowid, platform, harness, ` + same + `)
	SELECT rowid, ` + platformSQL + `, ` + harnessSQL + `, ` + same + ` FROM old.requests ORDER BY rowid`); err != nil {
		return err
	}
	rows, err := c.tx.QueryContext(c.ctx, `SELECT plugin, COUNT(*) FROM old.requests WHERE platform = '' AND plugin <> '' GROUP BY plugin ORDER BY plugin`)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	fill := map[string]string{}
	for rows.Next() {
		var plugin string
		var n int
		if err := rows.Scan(&plugin, &n); err != nil {
			return err
		}
		t, _ := c.plugins.typeOf(plugin)
		p := platformOfType[t]
		if t == "compatible" {
			p = "" // 它接过好几家，猜不出是哪家
		}
		if p == "" {
			c.report("请求记录：插件 %s 的 %d 行不知道是哪个平台，留空", plugin, n)
			continue
		}
		fill[plugin] = p
		c.report("请求记录：插件 %s 的 %d 行没写平台，补成 %s", plugin, n, p)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	_ = rows.Close()
	for plugin, p := range fill {
		if err := c.exec(`UPDATE main.requests SET platform = ? WHERE rowid IN (SELECT rowid FROM old.requests WHERE platform = '' AND plugin = ?)`, p, plugin); err != nil {
			return err
		}
	}
	return nil
}
