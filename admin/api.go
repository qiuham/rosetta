package admin

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"

	"rosetta/account"
	"rosetta/catalog"
	"rosetta/config"
	"rosetta/sdk/cred"
	"rosetta/sdk/llm"
	"rosetta/store"
)

// accountItem 是 GET /api/accounts 的一项：号的完整配置（号自己写的值）和状态。不含令牌。
type accountItem struct {
	ID       string            `json:"id"`       // 号的名字
	Platform string            `json:"platform"` // 平台名，例 openai
	Preset   string            `json:"preset"`   // 产品/接入入口预设（可空）
	Auth     account.Auth      `json:"auth"`     // 认证方式：oauth、apikey
	Billing  account.Billing   `json:"billing"`  // 计费方式：subscription、metered
	Note     string            `json:"note"`     // 备注
	Proxy    string            `json:"proxy"`    // 代理；空表示不走代理
	BaseURL  string            `json:"base_url"` // 号自己写的地址；空表示用平台设置的或平台的默认地址
	Format   string            `json:"format"`   // 几种格式的平台（例 deepseek）的号的格式；别的平台为空
	Options  string            `json:"options"`  // 号的设置（第 3 层，YAML 或 JSON 文本）
	Headers  map[string]string `json:"headers"`  // 号的请求头；值为空串表示不发
	Enabled  bool              `json:"enabled"`
	// Paused 是人工暂停的号（store.Account.Paused）：enabled 为假，不接请求，令牌刷新、查额度、拉清单照做。
	Paused         bool `json:"paused"`
	DisableCooling bool `json:"disable_cooling"`
	// 下面是状态。
	CreatedAt       *string `json:"created_at"`
	CredentialState string  `json:"credential_state"` // ok、relogin、needs_human；读不了凭据时为空
	Email           string  `json:"email"`            // 登录的邮箱（凭据里的）；api key 号、不知道时为空
	KeyHint         string  `json:"key_hint"`         // api key 号的密钥提示（例 sk-…a1b2）；别的号、密钥太短时为空
	ExpiresAt       *string `json:"expires_at"`       // 访问令牌的过期时刻
	// SubscriptionUntil 是订阅到期时刻（ChatGPT 号读 id_token，导入 sub2api 账号时带过来）；不知道时 null。
	// Claude、Antigravity 的号目前读不到（profile、loadCodeAssist 的回复里没有到期日），总是 null。
	SubscriptionUntil *string `json:"subscription_until"`
	// RefreshedAt 是上次刷新令牌的时刻（请求里、后台、手动的都算；交班前别的进程刷的也算）；没刷过是 null。
	// RefreshError 是那次失败的原因（例“授权已撤销”“连不上刷新地址”）；空是成功。NextRefreshAt 是下次刷新的时刻；
	// 不会自动刷新（api key 号、停用、要重新登录、不知道过期时刻）时是 null。
	RefreshedAt   *string       `json:"refreshed_at"`
	RefreshError  string        `json:"refresh_error"`
	NextRefreshAt *string       `json:"next_refresh_at"`
	Cooldown      *cooldownItem `json:"cooldown"` // 没在冷却时为 null
	Usage         []usageItem   `json:"usage"`    // 每个额度窗口的最新用量，按 scope、窗口长度排序
	Credits       creditsItem   `json:"credits"`  // 重置卡、API key 号的账户余额（credits.go）
	// BalanceQuery 是这个号的余额查询（有余额接口的 API key 号）：余额的两条界线；没有时 null（网页不显示“查询额度”和余额）。
	BalanceQuery *BalanceQuery `json:"balance_query"`
	// Plan 是订阅套餐的显示名（平台认出的，例 Max 20x、Pro 5x、Ultra）；没认出过是空串。PlanAt 是哪个时刻看到的。
	Plan   string  `json:"plan"`
	PlanAt *string `json:"plan_at"`
	// UsageCapability 是这个号能查什么：quota、balance、unsupported；UsageHint 是提示（如需要配置阿里云 AK/SK）。
	UsageCapability string `json:"usage_capability"`
	UsageHint       string `json:"usage_hint,omitempty"`
	// QueryAccessKeyID 是额外额度查询凭据的 AccessKey ID（只给人看）；QuerySecretSaved 表示 Secret 已保存。
	QueryAccessKeyID string `json:"query_access_key_id"`
	QuerySecretSaved bool   `json:"query_secret_saved"`
	Models           int    `json:"models"` // 模型清单里几个模型；没同步过是 0
	// MaxConcurrency 是这个号同时最多几个请求：号自己写了用号的，否则是配置的 limits.max_concurrency；0 表示不限。
	MaxConcurrency int `json:"max_concurrency"`
	// DisabledReason 是上游停用这个号的原因（例“disable: TOS_VIOLATION”）；启用着、暂停着时为空。
	DisabledReason string `json:"disabled_reason"`
	// ModelsFetchedAt 是上次拉成模型清单的时刻；没拉到过是 null。ModelsError 是上次拉的错误（清单还是上次拉成功的）。
	ModelsFetchedAt *string `json:"models_fetched_at"`
	ModelsError     string  `json:"models_error"`
	// Settings 是号的设置（options）解成 JSON；没写或写坏了是 null（写坏的原文看 options）。网页表单用它，不用自己解 YAML。
	Settings any `json:"settings"`
	// Overrides 是这个号自己写了、盖过上一层（平台设置、平台默认值、配置）的项：号的设置里写的每个选项名，
	// 加上 base_url、headers、max_concurrency（号上写了时）。卡片上显示“改了 N 项”。例 ["model_map","proxy"]。
	Overrides []string `json:"overrides"`
}

type cooldownItem struct {
	Model  string  `json:"model,omitempty"`
	Until  *string `json:"until"`
	Reason string  `json:"reason"` // 例如 window_exhausted
	Rule   string  `json:"rule"`   // 哪条 error 规则定的
}

type usageItem struct {
	Scope         string  `json:"scope"`          // 管哪些模型：空是整个号；例 Antigravity 的一组模型“Gemini Models”、一个模型名
	WindowMinutes int     `json:"window_minutes"` // 300 是 5 小时，10080 是一周，43200 是月度；0 表示上游没说（例：Antigravity 每个模型的）
	WindowKind    string  `json:"window_kind"`    // 语义窗口：5h、7d、month；别的按分钟数写
	UsedPercent   float64 `json:"used_percent"`
	ResetAt       *string `json:"reset_at"`
	SeenAt        *string `json:"seen_at"` // 从哪个时刻的回复里看到的
}

// accountsBody 是 GET /api/accounts 的正文。平台列表另见 GET /api/types。
type accountsBody struct {
	Accounts []accountItem `json:"accounts"`
}

func (a *Admin) accounts(w http.ResponseWriter, r *http.Request) {
	accts, err := store.AccountStatuses(r.Context(), a.d.Store, a.d.Now())
	if err != nil {
		a.storeError(w, "读取账号", err)
		return
	}
	models := map[string]catalog.AccountReport{}
	for _, rep := range a.d.Catalog.Reports(false) {
		for _, ar := range rep.Accounts {
			models[ar.Account] = ar
		}
	}
	cfg := a.d.Loader.Current()
	var types []TypeDoc
	if a.d.Types != nil {
		types = a.d.Types()
	}
	b := accountsBody{Accounts: []accountItem{}}
	for _, s := range accts {
		it := accountItem{ID: s.ID, Platform: s.Platform, Preset: s.Preset, Auth: s.Auth, Billing: s.Billing, Note: s.Note, Proxy: s.Proxy, BaseURL: s.BaseURL,
			Format: s.Format, Options: s.Options, Headers: s.Headers, Enabled: s.Enabled, CreatedAt: stamp(s.CreatedAt),
			CredentialState: s.CredState, Email: s.Email, KeyHint: s.KeyHint, ExpiresAt: stamp(s.ExpiresAt), Usage: []usageItem{}, Models: models[s.ID].Count,
			MaxConcurrency: s.MaxConcurrency, Paused: s.Paused(), DisableCooling: s.DisableCooling, DisabledReason: s.DisabledReason, ModelsFetchedAt: stampText(models[s.ID].FetchedAt),
			ModelsError: models[s.ID].Error, Overrides: overrides(s, cfg, types), Credits: creditsOf(s.Credits, a.d.Now()), SubscriptionUntil: stamp(s.SubscriptionUntil),
			Plan: displayPlan(s, types), PlanAt: stamp(s.Plan.SeenAt), QueryAccessKeyID: s.QueryAccessKeyID, QuerySecretSaved: s.QuerySecretSaved}
		if a.d.UsageCapability != nil {
			it.UsageCapability, it.UsageHint = a.d.UsageCapability(s.Business(), s.QueryAccessKeyID != "" && s.QuerySecretSaved)
		}
		if it.Paused {
			it.DisabledReason = ""
		}
		it.Settings, _ = parseOptions(s.Options)
		if a.d.BalanceQuery != nil && s.Auth == account.AuthAPIKey && s.Billing == account.BillingMetered {
			if q, ok := a.d.BalanceQuery(s.Business()); ok {
				it.BalanceQuery = &q
			}
		}
		it.RefreshedAt, it.RefreshError = stamp(s.Refreshed.At), s.Refreshed.Error
		if a.d.NextRefresh != nil {
			if at, ok := a.d.NextRefresh(r.Context(), s.ID); ok {
				it.NextRefreshAt = stamp(at)
			}
		}
		if it.Headers == nil {
			it.Headers = map[string]string{}
		}
		if it.MaxConcurrency == 0 {
			it.MaxConcurrency = cfg.Limits.MaxConcurrency
		}
		if c := s.Cooldown; c != nil {
			it.Cooldown = &cooldownItem{Model: c.Model, Until: stamp(c.Until), Reason: c.Reason, Rule: c.Rule}
		}
		for _, u := range s.Usage {
			it.Usage = append(it.Usage, usageItem{Scope: u.Scope, WindowMinutes: u.Minutes, WindowKind: llm.QuotaWindowKind(u.Minutes),
				UsedPercent: u.UsedPercent, ResetAt: stamp(u.ResetAt), SeenAt: stamp(u.SeenAt)})
		}
		b.Accounts = append(b.Accounts, it)
	}
	writeJSON(w, http.StatusOK, b)
}

// maxBody 是 POST 正文的上限：1 MB。凭据 JSON 一般不到 10 KB。
const maxBody = 1 << 20

// accountSettingsBody 是加号、改号都能写的号的设置（PATCH 时没写的不改）。
type accountSettingsBody struct {
	Note    *string            `json:"note"`
	Proxy   *string            `json:"proxy"`
	BaseURL *string            `json:"base_url"`
	Format  *string            `json:"format"`
	Preset  *string            `json:"preset"`
	Billing *account.Billing   `json:"billing"`
	Options *string            `json:"options"` // 号的设置（第 3 层），YAML 或 JSON 文本
	Headers *map[string]string `json:"headers"`
	// QueryAccessKeyID、QuerySecretAccessKey 是额度的查询凭据（目前是阿里云 AK/SK，和推理 key 分开）。
	QueryAccessKeyID     *string `json:"query_access_key_id"`
	QuerySecretAccessKey *string `json:"query_secret_access_key"`
	// MaxConcurrency 是这个号同时最多几个请求；0 表示用配置的 limits.max_concurrency。不在 store.AccountChange 里（单独一列）。
	MaxConcurrency *int  `json:"max_concurrency"`
	DisableCooling *bool `json:"disable_cooling"`
}

// change 是 store.AccountChange 的样子。
func (b accountSettingsBody) change() store.AccountChange {
	return store.AccountChange{Note: b.Note, Proxy: b.Proxy, BaseURL: b.BaseURL, Format: b.Format, Preset: b.Preset,
		Billing: b.Billing, QueryAccessKeyID: b.QueryAccessKeyID, QuerySecretAccessKey: b.QuerySecretAccessKey,
		Options: b.Options, Headers: b.Headers, DisableCooling: b.DisableCooling}
}

// apply 把写了的设置写进要新加的号 x。
func (b accountSettingsBody) apply(x *store.Account) {
	for _, f := range []struct {
		dst *string
		src *string
	}{{&x.Note, b.Note}, {&x.Proxy, b.Proxy}, {&x.BaseURL, b.BaseURL}, {&x.Format, b.Format},
		{&x.Preset, b.Preset}, {&x.Options, b.Options}} {
		if f.src != nil {
			*f.dst = *f.src
		}
	}
	if b.Billing != nil {
		x.Billing = *b.Billing
	}
	if b.DisableCooling != nil {
		x.DisableCooling = *b.DisableCooling
	}
	if b.Headers != nil {
		x.Headers = *b.Headers
	}
	if b.MaxConcurrency != nil {
		x.MaxConcurrency = *b.MaxConcurrency
	}
}

// addAccountBody 是 POST /api/accounts 的正文。credentials 是凭据 JSON 的原文（字符串），
// 内容同 rosetta account add --credentials 的文件；这样写错时能和命令行一样说出第几行。
// 例：{"id":"ds01","platform":"deepseek","format":"claude","base_url":"https://api.deepseek.com/anthropic",
// "credentials":"{\"api_key\":\"…\"}","options":""}。
type addAccountBody struct {
	ID          string `json:"id"`
	Platform    string `json:"platform"`
	Credentials string `json:"credentials"`
	accountSettingsBody
}

// addAccount 导入一个号。成功回 201 和 {"id": 名字}。错误不带凭据内容。
func (a *Admin) addAccount(w http.ResponseWriter, r *http.Request) {
	var b addAccountBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(&b); err != nil {
		writeError(w, http.StatusBadRequest, "正文要是 JSON：{\"id\", \"platform\", \"credentials\", …}")
		return
	}
	if b.Credentials == "" || b.Platform == "" {
		writeError(w, http.StatusBadRequest, "请填写 platform 和 credentials")
		return
	}
	c, auth, err := cred.Parse([]byte(b.Credentials))
	if err != nil {
		writeError(w, http.StatusBadRequest, "凭证有误："+err.Error())
		return
	}
	x := store.Account{ID: b.ID, Platform: b.Platform, Auth: auth}
	b.apply(&x)
	if b.QueryAccessKeyID != nil {
		c.QueryAccessKeyID = *b.QueryAccessKeyID
	}
	if b.QuerySecretAccessKey != nil {
		c.QuerySecretAccessKey = *b.QuerySecretAccessKey
	}
	if (c.QueryAccessKeyID == "") != (c.QuerySecretAccessKey == "") {
		writeError(w, http.StatusBadRequest, "凭证有误：阿里云 AccessKey ID 和 SecretAccessKey 要一起配置或一起清空")
		return
	}
	err = a.d.AddAccount(r.Context(), x, c, b.Preset != nil)
	switch {
	case err == nil:
		writeJSON(w, http.StatusCreated, map[string]string{"id": b.ID})
	case isStoreError(err):
		a.storeError(w, "添加账号 "+b.ID, err)
	default: // 名字写法、平台不对、设置不对这类：说给人听
		writeError(w, http.StatusBadRequest, "添加账号 "+b.ID+" 失败："+err.Error())
	}
}

func (a *Admin) deleteAccount(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := a.d.Store.DeleteAccount(r.Context(), id); err != nil {
		a.storeError(w, "删除账号 "+id, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// updateAccountBody 是 PATCH /api/accounts/{id} 的正文；没写的不改。平台、认证方式建号后不能改，写了回 400。
type updateAccountBody struct {
	Enabled  *bool   `json:"enabled"`  // true 启用（一起撤冷却、清停用原因，store.EnableAccount）；false 人工停用
	Platform *string `json:"platform"` // 不能改：写了回 400
	Auth     *string `json:"auth"`     // 不能改：写了回 400
	accountSettingsBody
}

// updateAccount 改号：启用、停用、并发上限、号的设置（备注、代理、地址、格式、号的设置、请求头）。
// 号的设置先和加号同一套检查（Deps.UpdateAccount），不过就一项都不改。
func (a *Admin) updateAccount(w http.ResponseWriter, r *http.Request) {
	var b updateAccountBody
	if !readBody(w, r, &b, `{"enabled", "max_concurrency", "disable_cooling", "note", "proxy", "base_url", "format", "preset", "billing", "options", "headers", "query_access_key_id", "query_secret_access_key"}`) {
		return
	}
	if b.Platform != nil || b.Auth != nil {
		writeError(w, http.StatusBadRequest, "平台和认证方式创建后不可修改")
		return
	}
	id, ctx := r.PathValue("id"), r.Context()
	if b.MaxConcurrency != nil && *b.MaxConcurrency < 0 {
		writeError(w, http.StatusBadRequest, "并发数不能是负数")
		return
	}
	if ch := b.change(); ch != (store.AccountChange{}) {
		if err := a.d.UpdateAccount(ctx, id, ch); err != nil {
			if isStoreError(err) {
				a.storeError(w, "保存账号 "+id, err)
			} else {
				writeError(w, http.StatusBadRequest, "保存账号 "+id+" 失败："+err.Error())
			}
			return
		}
	}
	if b.MaxConcurrency != nil {
		if err := a.d.Store.SetAccountMaxConcurrency(ctx, id, *b.MaxConcurrency); err != nil {
			a.storeError(w, "保存账号 "+id, err)
			return
		}
	}
	if b.Enabled != nil {
		var err error
		if *b.Enabled {
			err = store.EnableAccount(ctx, a.d.Store, id, a.d.Now())
		} else {
			err = a.d.Store.SetAccountEnabled(ctx, id, false, store.ReasonManualDisable)
		}
		if err != nil {
			a.storeError(w, "保存账号 "+id, err)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// probe 在一个号上发一次额度探测（Deps.Probe）。
func (a *Admin) probe(w http.ResponseWriter, r *http.Request) {
	if a.d.Probe == nil {
		writeError(w, http.StatusNotFound, "不支持查询额度")
		return
	}
	res, err := a.d.Probe(r.Context(), r.PathValue("id"))
	switch {
	case errors.Is(err, ErrProbeUnsupported):
		writeError(w, http.StatusBadRequest, err.Error())
	case err != nil:
		writeError(w, http.StatusInternalServerError, err.Error())
	default:
		if res.Usage == nil {
			res.Usage = []ProbeWindow{}
		}
		writeJSON(w, http.StatusOK, res)
	}
}

// isStoreError 报告 err 是不是存储的可预期错误（没有、已有）。
func isStoreError(err error) bool {
	return errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrExists)
}

// parseOptions 把号的设置（YAML 或 JSON 文本）解成能写成 JSON 的值。空文本是 nil；写坏了返回错误。
func parseOptions(text string) (any, error) {
	var v any
	if err := yaml.Unmarshal([]byte(text), &v); err != nil {
		return nil, err
	}
	return jsonable(v), nil
}

// overrides 是号 s 自己写了、盖过上一层的项（见 accountItem.Overrides），按名字排。
// 地址写了但和上一层（平台设置、产品预设、平台默认）一样时不算盖过。
func overrides(s store.AccountStatus, cfg *config.Config, types []TypeDoc) []string {
	out := []string{}
	if m, ok := optionsMap(s.Options); ok {
		for k := range m {
			out = append(out, k)
		}
	}
	if s.BaseURL != "" && strings.TrimRight(s.BaseURL, "/") != inheritedBaseURL(s, cfg, types) {
		out = append(out, "base_url")
	}
	if len(s.Headers) > 0 && !slices.Contains(out, "headers") {
		out = append(out, "headers")
	}
	if s.MaxConcurrency != 0 {
		out = append(out, "max_concurrency")
	}
	if s.DisableCooling {
		out = append(out, "disable_cooling")
	}
	sort.Strings(out)
	return out
}

// displayPlan 是号显示的套餐名：上游查到的套餐名优先；API Key 订阅号还没查到套餐名时用选的产品预设名兜底。
func displayPlan(s store.AccountStatus, types []TypeDoc) string {
	if s.Plan.Name != "" || s.Billing != account.BillingSubscription || s.Auth != account.AuthAPIKey || s.Preset == "" {
		return s.Plan.Name
	}
	for _, d := range types {
		if d.Kind != KindPlatform || d.Name != s.Platform {
			continue
		}
		for _, pr := range d.Presets {
			if pr.ID == s.Preset {
				return pr.Title
			}
		}
	}
	return ""
}

// inheritedBaseURL 是号 s 不写地址时上一层给的地址（平台设置 → 产品预设这类格式的默认 → 平台默认），同 app.resolved。
func inheritedBaseURL(s store.AccountStatus, cfg *config.Config, types []TypeDoc) string {
	ps := cfg.Platforms[s.Platform]
	format := s.Format
	var ti *TypeDoc
	for i := range types {
		if types[i].Kind == KindPlatform && types[i].Name == s.Platform {
			ti = &types[i]
			break
		}
	}
	if ti != nil && format == "" && len(ti.Formats) == 1 {
		format = ti.Formats[0]
	}
	if u := ps.BaseURLFor(format); u != "" {
		return strings.TrimRight(u, "/")
	}
	if u := ps.BaseURL; u != "" {
		return strings.TrimRight(u, "/")
	}
	if ti != nil {
		for _, pr := range ti.Presets {
			if pr.ID != s.Preset {
				continue
			}
			if u := pr.BaseURLs[format]; u != "" {
				return strings.TrimRight(u, "/")
			}
			if format == "" && len(pr.BaseURLs) == 1 {
				for _, v := range pr.BaseURLs {
					return strings.TrimRight(v, "/")
				}
			}
		}
		if u := ti.BaseURLs[format]; u != "" {
			return strings.TrimRight(u, "/")
		}
		if format == "" && len(ti.BaseURLs) == 1 {
			for _, v := range ti.BaseURLs {
				return strings.TrimRight(v, "/")
			}
		}
	}
	return ""
}

// optionsMap 是号的设置解出来的映射；没写、写坏了、不是映射时 ok 为假。
func optionsMap(text string) (map[string]any, bool) {
	v, err := parseOptions(text)
	m, ok := v.(map[string]any)
	return m, err == nil && ok
}
