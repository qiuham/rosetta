package aliyun

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"rosetta/sdk/llm"
)

// QuotaSource 是阿里云百炼个人 Token Plan 的额度查询：用阿里云 OAuth 授权（和官方 bl CLI 同一个流程：
// OAuth access token → STS → GenerateCLIAccessToken 换 console token），再请求百炼控制台网关。
type QuotaSource struct{}

type aliSite struct {
	region, mint, gateway, action string
}

var aliSites = map[string]aliSite{
	"cn-beijing":     {"cn-beijing", "modelstudio.cn-beijing.aliyuncs.com", "bailian-cs.console.aliyun.com", "BroadScopeAspnGateway"},
	"ap-southeast-1": {"ap-southeast-1", "modelstudio.ap-southeast-1.aliyuncs.com", "bailian-singapore-cs.alibabacloud.com", "IntlBroadScopeAspnGateway"},
}

type aliOAuthSite struct {
	authURL, tokenBase, clientID string
}

var aliOAuthSites = map[string]aliOAuthSite{
	"cn-beijing":     {"https://signin.aliyun.com/oauth2/v1/auth", "https://oauth.aliyun.com", "4001958595402383681"},
	"ap-southeast-1": {"https://signin.alibabacloud.com/oauth2/v1/auth", "https://oauth.alibabacloud.com", "4102369295402391842"},
}

// aliOAuthScope 是百炼 CLI 的 OAuth scope（官方 bl CLI 默认值）。
const aliOAuthScope = "openid /internal/bailian/cli"

func aliPlanSite(base string) (aliSite, bool) {
	u, err := url.Parse(strings.TrimRight(base, "/"))
	if err != nil {
		return aliSite{}, false
	}
	host := strings.ToLower(u.Hostname())
	if !strings.HasSuffix(host, ".maas.aliyuncs.com") {
		return aliSite{}, false
	}
	prefix, ok := strings.CutPrefix(host, "token-plan.")
	if !ok {
		return aliSite{}, false
	}
	region, ok := strings.CutSuffix(prefix, ".maas.aliyuncs.com")
	if !ok {
		return aliSite{}, false
	}
	site, ok := aliSites[region]
	return site, ok
}

// QuotaSupport 见 llm.QuotaSource。
func (QuotaSource) QuotaSupport(t llm.QuotaTarget) llm.QuotaSupport {
	if t.Preset != "bailian_token_plan" {
		return llm.QuotaSupport{}
	}
	if _, ok := aliPlanSite(t.BaseURL); !ok {
		return llm.QuotaSupport{}
	}
	if !t.Credential.Configured && t.Credential.OAuthRefreshToken == "" {
		return llm.QuotaSupport{Supported: true, Ready: false, Missing: "阿里云 OAuth 授权", UsageFromQuotaOAuth: true, PlanFromQuotaOAuth: true}
	}
	return llm.QuotaSupport{Supported: true, Ready: true, UsageFromQuotaOAuth: true, PlanFromQuotaOAuth: true}
}

// OAuthAuthorizeURL 见 llm.QuotaOAuthSource。
func (QuotaSource) OAuthAuthorizeURL(t llm.QuotaTarget, state, challenge, redirectURI string) (string, bool) {
	if t.Preset != "bailian_token_plan" {
		return "", false
	}
	site, ok := aliPlanSite(t.BaseURL)
	if !ok {
		return "", false
	}
	os, ok := aliOAuthSites[site.region]
	if !ok {
		return "", false
	}
	u, err := url.Parse(os.authURL)
	if err != nil {
		return "", false
	}
	q := u.Query()
	q.Set("response_type", "code")
	q.Set("client_id", os.clientID)
	q.Set("scope", aliOAuthScope)
	q.Set("redirect_uri", redirectURI)
	q.Set("state", state)
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	u.RawQuery = q.Encode()
	return u.String(), true
}

type aliToken struct {
	token string
	at    time.Time
}

var (
	aliTokenMu sync.Mutex
	aliTokens  = map[string]aliToken{}
)

const (
	aliTokenTTL = 20 * time.Minute
	aliTokenMax = 256 // 进程里最多缓存的 token 数；超过时先清过期的，再清最旧的
)

var errAliNotLogged = fmt.Errorf("not logged in")

// aliOAuthToken 是 token 端点解析出来的结果。
type aliOAuthTokens struct {
	AccessToken  string
	RefreshToken string
	ExpiresAt    time.Time
}

func aliOAuthTokenCall(ctx context.Context, client *http.Client, os aliOAuthSite, form url.Values, now time.Time) (aliOAuthTokens, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, os.tokenBase+"/v1/token", strings.NewReader(form.Encode()))
	if err != nil {
		return aliOAuthTokens{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if client == nil {
		client = http.DefaultClient
	}
	res, err := client.Do(req)
	if err != nil {
		return aliOAuthTokens{}, err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return aliOAuthTokens{}, err
	}
	var r struct {
		AccessToken      string          `json:"access_token"`
		RefreshToken     string          `json:"refresh_token"`
		ExpiresIn        json.RawMessage `json:"expires_in"`
		Error            string          `json:"error"`
		ErrorDescription string          `json:"error_description"`
		Message          string          `json:"message"`
	}
	_ = json.Unmarshal(raw, &r)
	if res.StatusCode >= 300 || r.Error != "" {
		msg := r.ErrorDescription
		if msg == "" {
			msg = r.Message
		}
		if msg == "" {
			msg = r.Error
		}
		if msg == "" {
			msg = aliSnippet(raw)
		}
		return aliOAuthTokens{}, fmt.Errorf("阿里云 OAuth 失败（HTTP %d）：%s", res.StatusCode, msg)
	}
	exp, ok := aliSeconds(r.ExpiresIn)
	if r.AccessToken == "" || !ok || exp <= 0 {
		return aliOAuthTokens{}, fmt.Errorf("阿里云 OAuth 回复缺少 access_token 或 expires_in")
	}
	return aliOAuthTokens{AccessToken: r.AccessToken, RefreshToken: r.RefreshToken, ExpiresAt: now.Add(time.Duration(exp) * time.Second)}, nil
}

// aliSeconds 读 expires_in（数字或数字字符串）。
func aliSeconds(raw json.RawMessage) (int64, bool) {
	s := strings.Trim(strings.TrimSpace(string(raw)), `"`)
	if s == "" {
		return 0, false
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || f <= 0 {
		return 0, false
	}
	return int64(f), true
}

// ExchangeOAuthCode 见 llm.QuotaOAuthSource：用回调 code + PKCE verifier 换 refresh/access token。
func (QuotaSource) ExchangeOAuthCode(ctx context.Context, client *http.Client, t llm.QuotaTarget, code, verifier, redirectURI string) (llm.QuotaCredential, error) {
	if t.Preset != "bailian_token_plan" {
		return llm.QuotaCredential{}, fmt.Errorf("预设不是百炼 Token Plan")
	}
	site, ok := aliPlanSite(t.BaseURL)
	if !ok {
		return llm.QuotaCredential{}, fmt.Errorf("地址不是阿里云百炼 Token Plan 入口")
	}
	os, ok := aliOAuthSites[site.region]
	if !ok {
		return llm.QuotaCredential{}, fmt.Errorf("这个地域不支持阿里云 OAuth 授权")
	}
	now := t.Now
	if now.IsZero() {
		now = time.Now()
	}
	form := url.Values{"grant_type": {"authorization_code"}, "client_id": {os.clientID}, "code": {code},
		"redirect_uri": {redirectURI}, "code_verifier": {verifier}}
	tok, err := aliOAuthTokenCall(ctx, client, os, form, now)
	if err != nil {
		return llm.QuotaCredential{}, err
	}
	if tok.RefreshToken == "" {
		return llm.QuotaCredential{}, fmt.Errorf("阿里云 OAuth 回复缺少 refresh_token")
	}
	return llm.QuotaCredential{OAuthRefreshToken: tok.RefreshToken, OAuthAccessToken: tok.AccessToken, OAuthExpiresAt: tok.ExpiresAt}, nil
}

// aliRefreshOAuth 用 refresh token 换新的 access token（refresh token 可能轮换）。
func aliRefreshOAuth(ctx context.Context, client *http.Client, os aliOAuthSite, refreshToken string, now time.Time) (llm.QuotaCredential, error) {
	form := url.Values{"grant_type": {"refresh_token"}, "client_id": {os.clientID}, "refresh_token": {refreshToken}}
	tok, err := aliOAuthTokenCall(ctx, client, os, form, now)
	if err != nil {
		return llm.QuotaCredential{}, err
	}
	if tok.RefreshToken == "" {
		tok.RefreshToken = refreshToken
	}
	return llm.QuotaCredential{OAuthRefreshToken: tok.RefreshToken, OAuthAccessToken: tok.AccessToken, OAuthExpiresAt: tok.ExpiresAt}, nil
}

// aliExchangeSTS 用 OAuth access token 换临时 STS（OpenAPI 签名用）。
func aliExchangeSTS(ctx context.Context, client *http.Client, os aliOAuthSite, accessToken string) (accessKeyID, accessKeySecret, securityToken string, status int, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, os.tokenBase+"/v1/exchange", nil)
	if err != nil {
		return "", "", "", 0, err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if client == nil {
		client = http.DefaultClient
	}
	res, err := client.Do(req)
	if err != nil {
		return "", "", "", 0, err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return "", "", "", res.StatusCode, err
	}
	if res.StatusCode >= 300 {
		return "", "", "", res.StatusCode, fmt.Errorf("阿里云 OAuth 换 STS 失败（HTTP %d）：%s", res.StatusCode, aliSnippet(raw))
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return "", "", "", res.StatusCode, fmt.Errorf("阿里云 OAuth 换 STS 回复读不懂：%s", aliSnippet(raw))
	}
	str := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v)
			}
		}
		return ""
	}
	accessKeyID = str("accessKeyId", "AccessKeyId")
	accessKeySecret = str("accessKeySecret", "AccessKeySecret")
	securityToken = str("securityToken", "SecurityToken")
	if accessKeyID == "" || accessKeySecret == "" || securityToken == "" {
		return "", "", "", res.StatusCode, fmt.Errorf("阿里云 OAuth 换 STS 回复缺少临时凭据：%s", aliSnippet(raw))
	}
	return accessKeyID, accessKeySecret, securityToken, res.StatusCode, nil
}

// FetchQuota 见 llm.QuotaSource。
func (QuotaSource) FetchQuota(ctx context.Context, client *http.Client, t llm.QuotaTarget) (llm.QuotaReading, error) {
	if t.Preset != "bailian_token_plan" {
		return llm.QuotaReading{}, fmt.Errorf("预设不是百炼 Token Plan")
	}
	site, ok := aliPlanSite(t.BaseURL)
	if !ok {
		return llm.QuotaReading{}, fmt.Errorf("地址不是阿里云百炼 Token Plan 入口")
	}
	os, ok := aliOAuthSites[site.region]
	if !ok {
		return llm.QuotaReading{}, fmt.Errorf("这个地域不支持阿里云 OAuth 授权")
	}
	now := t.Now
	if now.IsZero() {
		now = time.Now()
	}
	if client == nil {
		client = http.DefaultClient
	}
	cred := t.Credential
	if cred.OAuthRefreshToken == "" {
		return llm.QuotaReading{}, fmt.Errorf("缺少阿里云 OAuth 授权")
	}
	var updated *llm.QuotaCredential
	refreshed := false
	refresh := func() error {
		nc, err := aliRefreshOAuth(ctx, client, os, cred.OAuthRefreshToken, now)
		if err != nil {
			return err
		}
		cred.OAuthRefreshToken, cred.OAuthAccessToken, cred.OAuthExpiresAt = nc.OAuthRefreshToken, nc.OAuthAccessToken, nc.OAuthExpiresAt
		updated = &llm.QuotaCredential{OAuthRefreshToken: cred.OAuthRefreshToken, OAuthAccessToken: cred.OAuthAccessToken, OAuthExpiresAt: cred.OAuthExpiresAt}
		refreshed = true
		return nil
	}
	if cred.OAuthAccessToken == "" || !now.Add(time.Minute).Before(cred.OAuthExpiresAt) {
		if err := refresh(); err != nil {
			return llm.QuotaReading{}, err
		}
	}
	fail := func(err error) (llm.QuotaReading, error) {
		return llm.QuotaReading{Credential: updated}, err
	}
	for try := 0; ; try++ {
		if try > 0 && !refreshed {
			if err := refresh(); err != nil {
				return fail(err)
			}
		}
		sum := sha256.Sum256([]byte(cred.OAuthRefreshToken))
		key := "oauth\x00" + hex.EncodeToString(sum[:8]) + "\x00" + site.region
		aliTokenMu.Lock()
		tok, ok := aliTokens[key]
		aliTokenMu.Unlock()
		if !ok || try > 0 || now.Before(tok.at) || now.Sub(tok.at) > aliTokenTTL {
			ak, sk, sec, status, err := aliExchangeSTS(ctx, client, os, cred.OAuthAccessToken)
			if err != nil {
				if status == 401 && !refreshed {
					if rerr := refresh(); rerr != nil {
						return fail(rerr)
					}
					continue
				}
				return fail(err)
			}
			minted, err := aliMintToken(ctx, client, ak, sk, sec, site, now)
			if err != nil {
				return fail(err)
			}
			tok = aliToken{minted, now}
			aliTokenMu.Lock()
			if _, exists := aliTokens[key]; !exists && len(aliTokens) >= aliTokenMax {
				for k, v := range aliTokens {
					if now.Sub(v.at) > aliTokenTTL {
						delete(aliTokens, k)
					}
				}
				for len(aliTokens) >= aliTokenMax {
					oldest := ""
					var at time.Time
					for k, v := range aliTokens {
						if oldest == "" || v.at.Before(at) {
							oldest, at = k, v.at
						}
					}
					delete(aliTokens, oldest)
				}
			}
			aliTokens[key] = tok
			aliTokenMu.Unlock()
		}
		raw, err := aliGateway(ctx, client, tok.token, site, aliUsageAPI, nil)
		if err == errAliNotLogged {
			if try == 0 {
				if !refreshed {
					if err := refresh(); err != nil {
						return fail(err)
					}
				}
				continue
			}
			return fail(fmt.Errorf("百炼控制台返回 BailianGateway.Login.NotLogined：请重新授权阿里云 OAuth"))
		}
		if err != nil {
			return fail(err)
		}
		ws := aliReadWindows(raw)
		if len(ws) == 0 {
			return fail(fmt.Errorf("百炼 Token Plan 没有返回额度窗口（可能是不限量或不是个人 Token Plan）"))
		}
		// 套餐档位只认订阅接口返回的 specCode；查不到就不显示套餐名（不用通用 Token Plan 或预设名兜底）。
		plan := ""
		commodity := "sfm_tokenplansolo_public_cn"
		if site.region != "cn-beijing" {
			commodity = "sfm_tokenplansolo_public_intl"
		}
		var until time.Time
		untilKnown, planKnown := false, false
		if sub, serr := aliGateway(ctx, client, tok.token, site, aliSubscriptionAPI, map[string]any{
			"queryInstanceInfoRequest": map[string]any{"commodityCode": commodity},
		}); serr == nil {
			plan, until = aliReadSubscription(sub)
			untilKnown, planKnown = true, true
		}
		return llm.QuotaReading{Windows: ws, Plan: plan, PlanKnown: planKnown, SubscriptionUntil: until, SubscriptionUntilKnown: untilKnown, Credential: updated}, nil
	}
}

func aliACSHeaders(ak, sk, securityToken, host, path, action, version string, body []byte, now time.Time, nonce string) map[string]string {
	sum := sha256.Sum256(body)
	hashed := hex.EncodeToString(sum[:])
	h := map[string]string{
		"host":                  host,
		"x-acs-action":          action,
		"x-acs-version":         version,
		"x-acs-date":            now.UTC().Format("2006-01-02T15:04:05Z"),
		"x-acs-signature-nonce": nonce,
		"x-acs-content-sha256":  hashed,
		"content-type":          "application/json",
	}
	if securityToken != "" {
		h["x-acs-security-token"] = securityToken
	}
	keys := make([]string, 0, len(h))
	for k := range h {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var ch strings.Builder
	for _, k := range keys {
		ch.WriteString(k + ":" + h[k] + "\n")
	}
	signed := strings.Join(keys, ";")
	canonical := strings.Join([]string{http.MethodPost, path, "", ch.String(), signed, hashed}, "\n")
	csum := sha256.Sum256([]byte(canonical))
	toSign := "ACS3-HMAC-SHA256\n" + hex.EncodeToString(csum[:])
	m := hmac.New(sha256.New, []byte(sk))
	m.Write([]byte(toSign))
	h["authorization"] = "ACS3-HMAC-SHA256 Credential=" + ak + ",SignedHeaders=" + signed + ",Signature=" + hex.EncodeToString(m.Sum(nil))
	return h
}

func aliNonce() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

const (
	aliACSAction       = "GenerateCLIAccessToken"
	aliACSVersion      = "2026-02-10"
	aliACSPath         = "/modelstudio/cli/generateAccessToken"
	aliUsageAPI        = "zeldaHttp.apikeyMgr./tokenplan/personal/api/v2/usage"
	aliSubscriptionAPI = "zeldaHttp.apikeyMgr./tokenplan/personal/api/v2/subscription"
)

func aliMintToken(ctx context.Context, client *http.Client, ak, sk, securityToken string, site aliSite, now time.Time) (string, error) {
	h := aliACSHeaders(ak, sk, securityToken, site.mint, aliACSPath, aliACSAction, aliACSVersion, nil, now, aliNonce())
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+site.mint+aliACSPath, nil)
	if err != nil {
		return "", err
	}
	for k, v := range h {
		if k != "host" {
			req.Header.Set(k, v)
		}
	}
	req.Header.Set("Accept", "application/json")
	res, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return "", err
	}
	var r struct {
		CliAccessToken string `json:"cliAccessToken"`
		Code           string `json:"Code"`
		Message        string `json:"Message"`
	}
	_ = json.Unmarshal(raw, &r)
	if tok := strings.TrimSpace(r.CliAccessToken); tok != "" && res.StatusCode < 300 {
		return tok, nil
	}
	if r.Code != "" || r.Message != "" {
		return "", fmt.Errorf("阿里云 %s 失败：%s %s", aliACSAction, r.Code, r.Message)
	}
	return "", fmt.Errorf("阿里云 %s 失败：HTTP %d %s", aliACSAction, res.StatusCode, aliSnippet(raw))
}

func aliGateway(ctx context.Context, client *http.Client, token string, site aliSite, api string, data map[string]any) ([]byte, error) {
	payload := map[string]any{"cornerstoneParam": map[string]any{
		"protocol": "V2", "console": "ONE_CONSOLE", "productCode": "p_efm", "switchUserType": 3, "consoleSite": "BAILIAN_ALIYUN"}}
	for k, v := range data {
		payload[k] = v
	}
	params, _ := json.Marshal(map[string]any{"Api": api, "V": "1.0", "Data": payload})
	form := url.Values{"params": {string(params)}, "region": {site.region}}
	u := "https://" + site.gateway + "/cli/api.json?action=" + site.action + "&product=sfm_bailian&api=" + url.QueryEscape(api)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader([]byte(form.Encode())))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "*/*")
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if res.StatusCode >= 300 {
		return nil, fmt.Errorf("百炼控制台 HTTP %d：%s", res.StatusCode, aliSnippet(raw))
	}
	var env struct {
		Data struct {
			Success   *bool           `json:"success"`
			ErrorCode json.RawMessage `json:"errorCode"`
			DataV2    json.RawMessage `json:"DataV2"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &env) != nil {
		return nil, fmt.Errorf("百炼控制台回复读不懂：%s", aliSnippet(raw))
	}
	if env.Data.Success != nil && !*env.Data.Success {
		code := strings.Trim(string(env.Data.ErrorCode), `"`)
		if strings.Contains(code, "NotLogined") {
			return nil, errAliNotLogged
		}
		if strings.Contains(code, "NotAuthorised") || strings.Contains(code, "NotAuthorized") {
			return nil, fmt.Errorf("百炼控制台返回 %s：这个账号不在百炼工作区，请先加入百炼业务空间", code)
		}
		if code == "" || code == "null" {
			code = aliSnippet(raw)
		}
		return nil, fmt.Errorf("百炼控制台返回 %s", code)
	}
	node := env.Data.DataV2
	for i := 0; i < 2; i++ {
		var in struct {
			Data json.RawMessage `json:"data"`
		}
		if json.Unmarshal(node, &in) == nil && len(in.Data) > 0 && in.Data[0] == '{' {
			node = in.Data
		}
	}
	return node, nil
}

var aliWindowField = regexp.MustCompile(`^per(\d+)(Hour|Day|Week|Month)(Percentage|ResetTime)$`)

// aliReadSubscription 读 Token Plan 订阅信息：档位 specCode（lite/essential/standard/pro）和订阅到期时刻；读不到返回空/零值。
func aliReadSubscription(raw []byte) (string, time.Time) {
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return "", time.Time{}
	}
	var until time.Time
	if sec := aliTime(m["endTime"]); sec > 0 {
		until = time.Unix(sec, 0)
	}
	code, _ := m["specCode"].(string)
	code = strings.TrimSpace(code)
	if code == "" {
		return "", until
	}
	switch strings.ToLower(code) {
	case "lite":
		return "Lite", until
	case "essential":
		return "Essential", until
	case "standard":
		return "Standard", until
	case "pro":
		return "Pro", until
	default:
		return strings.ToUpper(code[:1]) + strings.ToLower(code[1:]), until
	}
}

func aliReadWindows(raw []byte) []llm.QuotaWindow {
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return nil
	}
	type win struct {
		n    int
		unit string
		used *float64
		at   any
	}
	wins := map[string]*win{}
	for k, v := range m {
		g := aliWindowField.FindStringSubmatch(k)
		if g == nil {
			continue
		}
		n, _ := strconv.Atoi(g[1])
		key := g[1] + g[2]
		w := wins[key]
		if w == nil {
			w = &win{n: n, unit: g[2]}
			wins[key] = w
		}
		if g[3] == "ResetTime" {
			w.at = v
		} else if f, ok := aliNum(v); ok {
			w.used = &f
		}
	}
	unitMinutes := map[string]int{"Hour": 60, "Day": 24 * 60, "Week": 7 * 24 * 60, "Month": 30 * 24 * 60}
	var all []*win
	for _, w := range wins {
		if w.used != nil {
			all = append(all, w)
		}
	}
	sort.Slice(all, func(i, j int) bool {
		return all[i].n*unitMinutes[all[i].unit] < all[j].n*unitMinutes[all[j].unit]
	})
	var out []llm.QuotaWindow
	seenMinutes := map[int]bool{}
	for _, w := range all {
		pct := *w.used * 100
		if pct < 0 {
			pct = 0
		}
		if pct > 100 {
			pct = 100
		}
		mins := w.n * unitMinutes[w.unit]
		switch {
		case w.n == 5 && w.unit == "Hour":
			mins = llm.MinutesFiveHour
		case w.n == 1 && w.unit == "Week":
			mins = llm.MinutesWeek
		case w.n == 1 && w.unit == "Month":
			mins = llm.MinutesMonth
		}
		if seenMinutes[mins] {
			continue
		}
		seenMinutes[mins] = true
		q := llm.QuotaWindow{Minutes: mins, UsedPercent: pct, ResetAt: aliTime(w.at)}
		out = append(out, q)
	}
	return out
}

func aliNum(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		return f, err == nil
	default:
		return 0, false
	}
}

func aliTime(v any) int64 {
	f, ok := aliNum(v)
	if !ok || f <= 0 {
		return 0
	}
	if f > 1e12 {
		return int64(f / 1000)
	}
	return int64(f)
}

func aliSnippet(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}
