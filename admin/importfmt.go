package admin

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"rosetta/account"
	"rosetta/sdk/cred"
	"rosetta/store"
)

// 批量导入（暂定名）认的三种格式：rosetta 自己的凭据 JSON、CPA 的认证文件、sub2api 的账号导出。
// 本文件只管“认”：把上传的内容拆成一个个号（importItem），不查库、不写库。查重、起名、写库在 importer.go。

// 格式名（网页显示）。
const (
	formatRosetta = "rosetta"
	formatCPA     = "cpa"
	formatSub2api = "sub2api"
)

// importItem 是从上传的内容里认出的一个号。
type importItem struct {
	Key    string // 在这次上传里的位置，唯一：文件名，zip 里写“zip 名/里面的路径”，一个文件里有几个号时加“#序号”
	Format string // formatRosetta、formatCPA、formatSub2api；认不出时为空
	Name   string // 起名的起点：原文件名去掉 .json，sub2api 用原名
	Acct   store.Account
	Cred   store.Credential
	// Carried 是带过来的设置：原字段名 → 写进号的哪一项（note、proxy、priority、max_concurrency、headers、options）。
	Carried []carried
	Dropped []dropped       // 没带过来的字段
	Fail    string          // 失败的原因（认不出、缺令牌、没有对应的插件）
	Skip    string          // 跳过的原因（zip 里不是 .json 的文件）
	used    map[string]bool // 读过的原字段（带过来的、已列进 Dropped 的），剩下的再看要不要列进 Dropped
}

// carried 是带过来的一个字段：From 原字段名（例 proxy_url），To 号的哪一项（同 POST /admin/api/accounts 的字段名）。
type carried struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// dropped 是没带过来的一个字段和原因。
type dropped struct {
	Field  string `json:"field"`
	Reason string `json:"reason"`
}

// 上传的大小上限：zip 里最多 1000 个文件，每个解开后最多 1 MB。
const (
	maxZipFiles = 1000
	maxZipEntry = 1 << 20
)

// parseSource 认一份上传的内容（一个文件或贴的一段 JSON）。name 是文件名（贴的写“粘贴”）；hint 是加号对话框里选的插件，
// 只给 rosetta 自己的凭据用（它不写插件）。zip 按内容认（开头是 PK\x03\x04），不看扩展名。
func parseSource(name string, data []byte, hint string) []importItem {
	if bytes.HasPrefix(data, []byte("PK\x03\x04")) {
		return parseZip(name, data, hint)
	}
	return parseJSON(name, stem(name), data, hint)
}

// parseZip 认 zip 里的每个 .json 文件（例：CPA 的认证目录打的包）。目录、__MACOSX、点开头的文件不算；别的文件跳过。
func parseZip(name string, data []byte, hint string) []importItem {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return []importItem{{Key: name, Fail: "zip 文件损坏：" + err.Error()}}
	}
	if len(zr.File) > maxZipFiles {
		return []importItem{{Key: name, Fail: fmt.Sprintf("zip 文件过多：%d 个，最多 %d 个", len(zr.File), maxZipFiles)}}
	}
	var out []importItem
	for _, f := range zr.File {
		base := path.Base(f.Name)
		if f.FileInfo().IsDir() || strings.HasPrefix(f.Name, "__MACOSX/") || strings.HasPrefix(base, ".") {
			continue
		}
		key := name + "/" + f.Name
		if !strings.EqualFold(path.Ext(base), ".json") {
			out = append(out, importItem{Key: key, Skip: "不是 JSON 文件"})
			continue
		}
		b, err := readZipFile(f)
		if err != nil {
			out = append(out, importItem{Key: key, Fail: err.Error()})
			continue
		}
		out = append(out, parseJSON(key, stem(base), b, hint)...)
	}
	if len(out) == 0 {
		return []importItem{{Key: name, Fail: "zip 为空"}}
	}
	return out
}

func readZipFile(f *zip.File) ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, fmt.Errorf("读取 zip 失败：%w", err)
	}
	defer func() { _ = rc.Close() }()
	b, err := io.ReadAll(io.LimitReader(rc, maxZipEntry+1))
	if err != nil {
		return nil, fmt.Errorf("读取 zip 失败：%w", err)
	}
	if len(b) > maxZipEntry {
		return nil, errors.New("文件过大：解压后超过 1 MB")
	}
	return b, nil
}

// parseJSON 认一段 JSON：数组的每一项分开认；对象按字段认格式（见 parseObject）。
func parseJSON(key, name string, data []byte, hint string) []importItem {
	var v any
	if err := json.Unmarshal(data, &v); err != nil {
		return []importItem{{Key: key, Name: name, Fail: badJSON(data, err)}}
	}
	switch x := v.(type) {
	case []any:
		var out []importItem
		for i, e := range x {
			m, ok := e.(map[string]any)
			if !ok {
				out = append(out, importItem{Key: fmt.Sprintf("%s#%d", key, i+1), Name: name, Fail: "无法识别的格式"})
				continue
			}
			out = append(out, parseObject(fmt.Sprintf("%s#%d", key, i+1), name, m, data, hint)...)
		}
		if len(out) == 0 {
			return []importItem{{Key: key, Name: name, Fail: "没有账号"}}
		}
		return out
	case map[string]any:
		return parseObject(key, name, x, data, hint)
	default:
		return []importItem{{Key: key, Name: name, Fail: "无法识别的格式"}}
	}
}

// badJSON 说 JSON 坏在第几行，不带原文（它可能含令牌）。
func badJSON(b []byte, err error) string {
	var se *json.SyntaxError
	if errors.As(err, &se) {
		return fmt.Sprintf("请输入有效 JSON：第 %d 行有误", 1+bytes.Count(b[:min(int(se.Offset), len(b))], []byte("\n")))
	}
	return "请输入有效 JSON"
}

// parseObject 按字段认一个 JSON 对象是哪种格式：
//   - sub2api：有 accounts 数组（导出的 {"type":"sub2api-data","proxies","accounts"}，或批量建号的 {"accounts"}），
//     或导入接口的正文 {"data": {…}}，或单个号 {"platform","credentials"}；
//   - CPA：有 type 字段（认证文件都写 type，例 claude、codex、antigravity）；
//   - rosetta：有 access_token、refresh_token 或 api_key，没有 type；插件用 hint。
func parseObject(key, name string, m map[string]any, raw []byte, hint string) []importItem {
	if d, ok := m["data"].(map[string]any); ok {
		if _, ok := d["accounts"]; ok {
			return parseSub2apiPayload(key, d)
		}
	}
	if _, ok := m["accounts"]; ok {
		return parseSub2apiPayload(key, m)
	}
	if _, ok := m["platform"]; ok {
		if _, ok := m["credentials"]; ok {
			return []importItem{parseSub2apiAccount(key, m, nil)}
		}
	}
	if t, ok := m["type"].(string); ok {
		return []importItem{parseCPA(key, name, m, t)}
	}
	for _, k := range []string{"access_token", "refresh_token", "api_key"} {
		if _, ok := m[k]; ok {
			return []importItem{parseRosetta(key, name, raw, hint)}
		}
	}
	return []importItem{{Key: key, Name: name, Fail: "无法识别的格式：支持 rosetta 凭证、CPA、sub2api"}}
}

// parseRosetta 读 rosetta 自己的凭据 JSON（同 rosetta account add --credentials，store.ParseCredential）。
// 它不写插件，用加号对话框里选的插件 hint。
func parseRosetta(key, name string, raw []byte, hint string) importItem {
	it := importItem{Key: key, Format: formatRosetta, Name: name}
	if hint == "" {
		it.Fail = "凭证未指定插件，请先选择插件"
		return it
	}
	c, auth, err := cred.Parse(raw)
	if err != nil {
		it.Fail = err.Error()
		return it
	}
	it.Acct, it.Cred = store.Account{Plugin: hint, Auth: auth}, c
	return it
}

// cpaPlugins 是 CPA 认证文件的 type → rosetta 插件。别的 type（gemini、kimi、xai……）rosetta 没有对应的插件。
var cpaPlugins = map[string]string{"claude": "anthropic", "codex": "openai", "antigravity": "google"}

// cpaQuiet 是 CPA 认证文件里令牌、身份和记账用的字段：读进凭据或不用带，不算“没带过来”。
// 出处：CLIProxyAPI internal/auth/claude/token.go（ClaudeTokenStorage）、internal/auth/codex/token.go（第 241 到 261 行）、
// sdk/auth/antigravity.go 第 342 到 357 行（BuildAntigravityAuth）。
var cpaQuiet = []string{"type", "access_token", "refresh_token", "id_token", "email", "account_id", "account_uuid",
	"organization_uuid", "organization_name", "claude_device_ids", "project_id", "expired", "expires_in", "timestamp",
	"last_refresh", "token_type", "plan_type"}

// parseCPA 读 CPA 的认证文件（一个号一个 JSON，type 说是哪家）。设置见 cpaSettings、cpaOptions。
func parseCPA(key, name string, m map[string]any, typ string) importItem {
	it := importItem{Key: key, Format: formatCPA, Name: name}
	plugin, ok := cpaPlugins[typ]
	if !ok {
		it.Fail = fmt.Sprintf("不支持 CPA 的 %s 账号", typ)
		return it
	}
	c := store.Credential{AccessToken: str(m, "access_token"), RefreshToken: str(m, "refresh_token"), IDToken: str(m, "id_token"),
		Email: str(m, "email"), ProjectID: str(m, "project_id"), OrganizationUUID: str(m, "organization_uuid"),
		OrganizationName: str(m, "organization_name"), ExpiresAt: timeOf(m["expired"])}
	switch plugin {
	case "anthropic":
		c.AccountID = str(m, "account_uuid")
		if ids, ok := m["claude_device_ids"].([]any); ok && len(ids) > 0 {
			c.DeviceID, _ = ids[0].(string)
		}
	case "openai":
		c.AccountID = str(m, "account_id")
	}
	if err := needTokens(c); err != nil {
		it.Fail = err.Error()
		return it
	}
	it.Acct, it.Cred = store.Account{Plugin: plugin, Auth: account.AuthOAuth}, c
	cpaSettings(&it, m)
	cpaOptions(&it, m)
	for _, k := range slices.Sorted(maps.Keys(m)) {
		if !it.used[k] && !slices.Contains(cpaQuiet, k) && !empty(m[k]) {
			it.Dropped = append(it.Dropped, dropped{Field: k, Reason: cpaReason(k)})
		}
	}
	return it
}

// cpaSettings 照 CPA 读认证文件的字段（internal/watcher/synthesizer/file.go 第 214 到 302 行）：proxy_url → 代理；
// priority → 优先级（CPA 是数大的先用，config.example.yaml 第 654 行；rosetta 数小的先用，所以取相反数）；
// note → 备注；headers → 请求头。
func cpaSettings(it *importItem, m map[string]any) {
	for _, k := range []string{"proxy_url", "proxy-url"} {
		if p := str(m, k); p != "" && it.Acct.Proxy == "" {
			it.Acct.Proxy = p
			it.carry(k, "proxy")
		}
	}
	if p, ok := intOf(m["priority"]); ok {
		it.Acct.Priority = -p
		it.carry("priority", "priority")
	}
	if n := str(m, "note"); n != "" {
		it.Acct.Note = n
		it.carry("note", "note")
	}
	if h := strMap(m["headers"]); len(h) > 0 {
		it.Acct.Headers = h
		it.carry("headers", "headers")
	}
}

// cpaOptions 读 CPA 认证文件里号自己的模型设置：excluded_models → 排除模型；model_aliases（[{name, alias}]，alias 是
// 客户端发的名字，synthesizer/file.go 第 430 到 465 行）→ 模型映射。
func cpaOptions(it *importItem, m map[string]any) {
	opts := map[string]any{}
	for _, k := range []string{"excluded_models", "excluded-models"} {
		if l := strList(m[k]); len(l) > 0 && opts["exclude_models"] == nil {
			opts["exclude_models"] = l
			it.carry(k, "options")
		}
	}
	mm := map[string]string{}
	for _, k := range []string{"model_aliases", "model-aliases", "models"} {
		l, ok := m[k].([]any)
		if !ok {
			continue
		}
		for _, e := range l {
			x, _ := e.(map[string]any)
			if n, a := str(x, "name"), str(x, "alias"); n != "" && a != "" {
				mm[a] = n
			}
		}
		it.carry(k, "options")
	}
	if len(mm) > 0 {
		opts["model_map"] = mm
	}
	it.Acct.Options = optionsText(opts)
}

// cpaReason 说 CPA 的几个常见字段为什么没带过来；别的字段写“rosetta 没有这一项”。
func cpaReason(k string) string {
	switch k {
	case "prefix":
		return "不支持模型名前缀"
	case "disabled":
		return "导入后均为启用"
	case "weight":
		return "不支持权重"
	}
	return "不支持此项"
}

// sub2apiPlatforms 是 sub2api 登录类（oauth）号的平台 → rosetta 插件。
var sub2apiPlatforms = map[string]string{"anthropic": "anthropic", "openai": "openai", "antigravity": "google"}

// sub2apiQuietTop、sub2apiQuietCred、sub2apiQuietExtra 是 sub2api 账号里读进号、凭据或不用带的字段，不算“没带过来”。
// 出处：sub2api backend/internal/handler/admin/account_data.go 第 58 到 71 行（DataAccount）、
// service/oauth_refresh_api.go 第 453 到 467 行、service/openai_oauth_service.go 第 393 到 428 行、
// service/antigravity_oauth_service.go 第 459 到 482 行（各平台写进 credentials 的字段）、
// frontend/src/composables/useAccountOAuth.ts 第 166 到 178 行（Claude 号的 extra）。
var (
	sub2apiQuietTop = []string{"name", "platform", "type", "credentials", "extra", "confirm_mixed_channel_risk", "notes", "priority",
		"concurrency"}
	sub2apiQuietCred = []string{"access_token", "refresh_token", "id_token", "expires_at", "expires_in", "token_type", "scope",
		"email", "chatgpt_account_id", "project_id", "api_key", "base_url", "plan_type", "subscription_expires_at", "_token_version",
		"model_mapping", "api_protocol"}
	sub2apiQuietExtra = []string{"account_uuid", "org_uuid", "email_address", "email"}
)

// parseSub2apiPayload 读 sub2api 的账号导出（GET /admin/accounts/data 的 {"type":"sub2api-data","version":1,"proxies","accounts"}）
// 或批量建号的正文（POST /admin/accounts/batch 的 {"accounts"}）。照 sub2api 的检查（account_data.go 第 642 到 656 行）：
// type 只认 sub2api-data、sub2api-bundle 或不写，version 只认 1 或不写。
func parseSub2apiPayload(key string, m map[string]any) []importItem {
	if t := str(m, "type"); t != "" && t != "sub2api-data" && t != "sub2api-bundle" {
		return []importItem{{Key: key, Fail: "不支持的 sub2api type：" + t}}
	}
	if v, ok := intOf(m["version"]); ok && v != 0 && v != 1 {
		return []importItem{{Key: key, Fail: fmt.Sprintf("不支持 sub2api 导出版本 %d", v)}}
	}
	accts, ok := m["accounts"].([]any)
	if !ok {
		return []importItem{{Key: key, Fail: "sub2api 的 accounts 格式错误"}}
	}
	if len(accts) == 0 {
		return []importItem{{Key: key, Fail: "没有账号"}}
	}
	proxies := map[string]string{}
	if ps, ok := m["proxies"].([]any); ok {
		for _, p := range ps {
			if x, ok := p.(map[string]any); ok {
				k, u := sub2apiProxy(x)
				proxies[k] = u
			}
		}
	}
	out := make([]importItem, 0, len(accts))
	for i, a := range accts {
		k := fmt.Sprintf("%s#%d", key, i+1)
		x, ok := a.(map[string]any)
		if !ok {
			out = append(out, importItem{Key: k, Format: formatSub2api, Fail: "无法识别的格式"})
			continue
		}
		out = append(out, parseSub2apiAccount(k, x, proxies))
	}
	return out
}

// sub2apiProxy 是 sub2api 导出的一个代理：键（proxy_key，没写时照 buildProxyKey 拼，account_data.go 第 96 到 98 行）和地址。
func sub2apiProxy(p map[string]any) (string, string) {
	port, _ := intOf(p["port"])
	k := str(p, "proxy_key")
	if k == "" {
		k = fmt.Sprintf("%s|%s|%d|%s|%s", str(p, "protocol"), str(p, "host"), port, str(p, "username"), str(p, "password"))
	}
	u := url.URL{Scheme: str(p, "protocol"), Host: fmt.Sprintf("%s:%d", str(p, "host"), port)}
	if n := str(p, "username"); n != "" {
		u.User = url.UserPassword(n, str(p, "password"))
	}
	return k, u.String()
}

// parseSub2apiAccount 读 sub2api 的一个号（DataAccount 或 CreateAccountRequest）：按类型认插件（sub2apiOAuth、sub2apiKey），
// 再读设置（sub2apiSettings），剩下有值的字段列进“没带过来”。setup-token 没有刷新令牌；bedrock、service_account 这类
// rosetta 没有对应的插件。
func parseSub2apiAccount(key string, m map[string]any, proxies map[string]string) importItem {
	it := importItem{Key: key, Format: formatSub2api, Name: str(m, "name")}
	platform, typ := str(m, "platform"), str(m, "type")
	cred, _ := m["credentials"].(map[string]any)
	extra, _ := m["extra"].(map[string]any)
	switch typ {
	case "oauth":
		sub2apiOAuth(&it, platform, cred, extra)
	case "apikey", "upstream":
		sub2apiKey(&it, platform, cred)
	case "setup-token":
		it.Fail = "不支持 setup-token 账号"
	default:
		it.Fail = fmt.Sprintf("不支持 sub2api 的 %s %s 账号", platform, typ)
	}
	if it.Fail != "" {
		return it
	}
	sub2apiSettings(&it, m, cred, proxies)
	leftovers(&it, "", m, sub2apiQuietTop)
	leftovers(&it, "credentials.", cred, sub2apiQuietCred)
	quietExtra := []string{}
	if it.Acct.Plugin == "anthropic" {
		quietExtra = sub2apiQuietExtra
	}
	leftovers(&it, "extra.", extra, quietExtra)
	return it
}

// sub2apiOAuth 读登录号：anthropic → anthropic（邮箱、账号编号、组织在 extra 里），openai → openai，antigravity → google。
func sub2apiOAuth(it *importItem, platform string, cred, extra map[string]any) {
	plugin, ok := sub2apiPlatforms[platform]
	if !ok {
		it.Fail = fmt.Sprintf("不支持 sub2api 的 %s OAuth 账号", platform)
		return
	}
	c := store.Credential{AccessToken: str(cred, "access_token"), RefreshToken: str(cred, "refresh_token"),
		IDToken: str(cred, "id_token"), Email: str(cred, "email"), ProjectID: str(cred, "project_id"), ExpiresAt: timeOf(cred["expires_at"])}
	switch plugin {
	case "anthropic":
		c.AccountID, c.OrganizationUUID = str(extra, "account_uuid"), str(extra, "org_uuid")
		if c.Email == "" {
			c.Email = str(extra, "email_address")
		}
	case "openai":
		// 订阅到期：sub2api 从 accounts/check 读到后存进 credentials（service/openai_oauth_service.go 第 423 到 425 行）。
		// id_token 里也有时以 id_token 的为准（executor/openai FillCredential）。
		c.AccountID, c.SubscriptionUntil = str(cred, "chatgpt_account_id"), timeOf(cred["subscription_expires_at"])
	}
	if err := needTokens(c); err != nil {
		it.Fail = err.Error()
		return
	}
	it.Acct, it.Cred = store.Account{Plugin: plugin, Auth: account.AuthOAuth}, c
}

// sub2apiKey 读 API key 号（apikey、upstream）：anthropic 不写地址或写官方地址 → anthropic 的 API key 号；别的平台（deepseek……）
// 按平台挂适用它的插件（planner.decide），格式记 chat（插件没有 chat 格式时用它的第一种），地址照写（不写用插件的默认地址）。
// 写了别的地址的 anthropic、openai 号没有插件适用（v5-deepseek 去掉了兼容接口），不导入，原因“暂无插件”；antigravity、gemini 不支持。
func sub2apiKey(it *importItem, platform string, cred map[string]any) {
	k := str(cred, "api_key")
	if k == "" {
		it.Fail = "缺少 api_key"
		return
	}
	base := str(cred, "base_url")
	it.Cred = store.Credential{AccessToken: k, State: store.StateOK}
	switch platform {
	case "anthropic":
		if base == "" || strings.TrimRight(base, "/") == "https://api.anthropic.com" {
			it.Acct = store.Account{Plugin: "anthropic", Auth: account.AuthAPIKey}
			return
		}
		it.Fail = NoPlugin
	case "openai":
		it.Fail = NoPlugin
	case "antigravity", "gemini":
		it.Fail = fmt.Sprintf("不支持 sub2api 的 %s API Key 账号", platform)
	default:
		it.Acct = store.Account{Auth: account.AuthAPIKey, Platform: platform}
		it.Acct.Format, it.Acct.BaseURL = sub2apiProtocol(str(cred, "api_protocol"), base)
	}
}

// sub2apiProtocol 按 sub2api 号的上游协议（credentials.api_protocol）定格式和地址。照 sub2api
// backend/internal/domain/constants.go 第 53 到 60 行（四种协议）、service/account.go 第 1571 到 1660 行（GetAPIProtocol、
// GetAnthropicProtocolBaseURL：anthropic 协议的地址是 base_url，上游路径 {base}/v1/messages；responses 协议用供应商默认端点，
// 不看 base_url；base_url 是 Chat Completions 的地址）：
//   - anthropic：格式 claude，地址照写（例 https://api.deepseek.com/anthropic）。
//   - responses：格式 responses，地址空着（用插件的默认地址）。
//   - chat_completions、adaptive、没写：格式 chat，地址照 openAIBase 补 /v1（adaptive 的 base_url 也是 Chat Completions 地址）。
func sub2apiProtocol(protocol, base string) (format, baseURL string) {
	switch strings.TrimSpace(protocol) {
	case "anthropic":
		return "claude", strings.TrimRight(strings.TrimSpace(base), "/")
	case "responses":
		return "responses", ""
	}
	if base != "" {
		base = openAIBase(base)
	}
	return "chat", base
}

// NoPlugin 是号的平台没有插件适用时的原因（导入时不导入；迁移时停用）。
const NoPlugin = "暂无插件"

// sub2apiSettings 读 sub2api 号的设置：notes → 备注，priority → 优先级（sub2api 也是数小的先用），concurrency → 并发上限，
// proxy_key → 代理（按导出里的 proxies 找地址），credentials.model_mapping → 模型映射（sub2api 也是客户端名字 → 上游名字，
// service/account.go 第 626 行）。
func sub2apiSettings(it *importItem, m, cred map[string]any, proxies map[string]string) {
	if n := str(m, "notes"); n != "" {
		it.Acct.Note = n
		it.carry("notes", "note")
	}
	if p, ok := intOf(m["priority"]); ok && p != 0 {
		it.Acct.Priority = p
		it.carry("priority", "priority")
	}
	if c, ok := intOf(m["concurrency"]); ok && c > 0 {
		it.Acct.MaxConcurrency = c
		it.carry("concurrency", "max_concurrency")
	}
	if k := str(m, "proxy_key"); k != "" {
		if u, ok := proxies[k]; ok {
			it.Acct.Proxy = u
			it.carry("proxy_key", "proxy")
		} else {
			it.drop("proxy_key", "代理不存在")
		}
	}
	if !empty(m["proxy_id"]) {
		it.drop("proxy_id", "缺少代理地址")
	}
	if f, ok := m["rate_multiplier"].(float64); ok && f == 1 {
		it.mark("rate_multiplier") // 默认倍率，不算没带过来
	}
	if mm := strMap(cred["model_mapping"]); len(mm) > 0 {
		it.Acct.Options = optionsText(map[string]any{"model_map": mm})
		it.Carried = append(it.Carried, carried{From: "credentials.model_mapping", To: "options"})
	}
}

// leftovers 把 m 里没读过、不在 quiet 里、有值的字段列进“没带过来”，字段名前加 prefix（例 credentials.）。
// 读过的记号（it.used）只记顶层字段，所以只在 prefix 为空时看。
func leftovers(it *importItem, prefix string, m map[string]any, quiet []string) {
	for _, k := range slices.Sorted(maps.Keys(m)) {
		if prefix == "" && it.used[k] || slices.Contains(quiet, k) || empty(m[k]) {
			continue
		}
		it.Dropped = append(it.Dropped, dropped{Field: prefix + k, Reason: "不支持此项"})
	}
}

// carry 记一个带过来的字段：from 原字段名，to 写进号的哪一项。
func (it *importItem) carry(from, to string) {
	it.mark(from)
	it.Carried = append(it.Carried, carried{From: from, To: to})
}

// drop 记一个没带过来的字段和原因。
func (it *importItem) drop(field, reason string) {
	it.mark(field)
	it.Dropped = append(it.Dropped, dropped{Field: field, Reason: reason})
}

// mark 记下读过的顶层字段。
func (it *importItem) mark(field string) {
	if it.used == nil {
		it.used = map[string]bool{}
	}
	it.used[field] = true
}

// openAIBase 把 sub2api 的 OpenAI 式地址换成 rosetta chat 格式的地址：sub2api 地址末尾没有版本段（/v1、/v4……）时
// 自己补 /v1 再拼 /responses、/chat/completions（service/openai_endpoint_url.go 第 8 到 28 行）；rosetta 直接拼，
// 所以没有版本段时这里补上 /v1。
func openAIBase(base string) string {
	b := strings.TrimRight(strings.TrimSpace(base), "/")
	if versionSegment.MatchString(b) {
		return b
	}
	return b + "/v1"
}

// versionSegment 是地址末尾的版本段，照 sub2api isOpenAIAPIVersionSegment：v 加数字，可带 alpha、beta 后缀。
var versionSegment = regexp.MustCompile(`(?i)/v\d+(?:alpha|beta)?\d*$`)

// needTokens 查登录号的两个令牌都在（同 cred.Parse 的检查）。
func needTokens(c store.Credential) error {
	var missing []string
	if c.AccessToken == "" {
		missing = append(missing, "access_token")
	}
	if c.RefreshToken == "" {
		missing = append(missing, "refresh_token")
	}
	if len(missing) > 0 {
		return fmt.Errorf("缺少 %s", strings.Join(missing, "、"))
	}
	return nil
}

// optionsText 把号的设置写成 JSON 文本（号的 Options 收 YAML 或 JSON）；没有设置时为空串。
func optionsText(o map[string]any) string {
	if len(o) == 0 {
		return ""
	}
	b, _ := json.Marshal(o)
	return string(b)
}

// invalidName 是名字里不许的字：只留字母、数字、_ . -（store.CheckName）。
var invalidName = regexp.MustCompile(`[^A-Za-z0-9_.-]+`)

// stem 是文件名去掉目录和 .json。
func stem(name string) string {
	b := path.Base(strings.ReplaceAll(name, "\\", "/"))
	if strings.EqualFold(path.Ext(b), ".json") {
		b = b[:len(b)-len(".json")]
	}
	return b
}

// cleanName 把原名换成合规矩的名字：不许的字换成 -，开头只留字母或数字，末尾的 - 去掉。例 "claude-a@b.com" → "claude-a-b.com"。
func cleanName(s string) string {
	s = invalidName.ReplaceAllString(strings.TrimSpace(s), "-")
	s = strings.TrimLeft(s, "_.-")
	return strings.TrimRight(s, "-")
}

func str(m map[string]any, k string) string {
	s, _ := m[k].(string)
	return strings.TrimSpace(s)
}

// intOf 读整数：JSON 数字或数字字符串（CPA 的 priority 两种都收，sdk/cliproxy/auth/priority.go 第 21 到 30 行）。
func intOf(v any) (int, bool) {
	switch x := v.(type) {
	case float64:
		return int(x), true
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(x))
		return n, err == nil
	}
	return 0, false
}

// timeOf 读时刻：RFC 3339 字符串、Unix 秒（数字或数字字符串）。读不出是零值（执行器再从令牌里读）。
func timeOf(v any) time.Time {
	switch x := v.(type) {
	case float64:
		return time.Unix(int64(x), 0)
	case string:
		if t, err := time.Parse(time.RFC3339, x); err == nil {
			return t
		}
		if n, err := strconv.ParseInt(x, 10, 64); err == nil {
			return time.Unix(n, 0)
		}
	}
	return time.Time{}
}

// strMap 读字符串到字符串的对象；值不是字符串的项不要。
func strMap(v any) map[string]string {
	m, _ := v.(map[string]any)
	out := map[string]string{}
	for k, x := range m {
		if s, ok := x.(string); ok && strings.TrimSpace(k) != "" {
			out[strings.TrimSpace(k)] = s
		}
	}
	return out
}

// strList 读字符串数组，或逗号分开的一个字符串（CPA excluded_models 两种都收，synthesizer/file.go 第 593 到 597 行）。
func strList(v any) []string {
	var raw []string
	switch x := v.(type) {
	case string:
		raw = strings.Split(x, ",")
	case []any:
		for _, e := range x {
			if s, ok := e.(string); ok {
				raw = append(raw, s)
			}
		}
	}
	var out []string
	for _, s := range raw {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// empty 报告值是不是空的：null、false、0、空串、空数组、空对象。
func empty(v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case bool:
		return !x
	case float64:
		return x == 0
	case string:
		return strings.TrimSpace(x) == ""
	case []any:
		return len(x) == 0
	case map[string]any:
		return len(x) == 0
	}
	return false
}
