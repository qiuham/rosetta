package minimax

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"rosetta/sdk/llm"
)

var _ llm.QuotaDeviceOAuthSource = QuotaSource{}

// MiniMax Token Plan 的套餐等级和订阅到期日只能从 MiniMax Code 账号接口（matrix）拿到，而且要用
// MiniMax Code 的 OAuth 登录令牌，不能拿推理用的 Token Plan API Key 调。这里实现官方设备码 OAuth 授权
// （client_id=mcode-public，scope=agent.default）和 matrix 的签名请求，只用来查套餐信息；额度窗口仍用 API Key 查。

const (
	minimaxOAuthClientID    = "mcode-public"
	minimaxOAuthScope       = "agent.default"
	minimaxOAuthAudience    = "agent-backend"
	minimaxOAuthDeviceGrant = "urn:ietf:params:oauth:grant-type:device_code"
	// minimaxMatrixSalt 是 MiniMax Code matrix 请求签名里固定拼的一段（官方客户端 matrix-account-client.ts）。
	minimaxMatrixSalt = "I*7Cf%WZ#S&%1RlZJ&C2"
)

type minimaxSite struct {
	region        string
	accountOrigin string
	matrixOrigins []string
}

func minimaxSiteOf(base string) (minimaxSite, bool) {
	u, err := url.Parse(strings.TrimRight(base, "/"))
	if err != nil || u.Scheme != "https" {
		return minimaxSite{}, false
	}
	host := strings.ToLower(u.Hostname())
	if host == "minimax.io" || strings.HasSuffix(host, ".minimax.io") {
		return minimaxSite{region: "en", accountOrigin: "https://account.minimax.io",
			matrixOrigins: []string{"https://agent.minimax.io", "https://code.minimax.io"}}, true
	}
	if minimaxOrigin(base) == "" {
		return minimaxSite{}, false
	}
	return minimaxSite{region: "cn", accountOrigin: "https://account.minimax.cn",
		matrixOrigins: []string{"https://agent.minimax.cn", "https://agent.minimaxi.com", "https://code.minimax.cn"}}, true
}

type minimaxDevicePending struct {
	Region       string `json:"region"`
	DeviceCode   string `json:"device_code"`
	UserCode     string `json:"user_code"`
	PollUserCode bool   `json:"poll_user_code,omitempty"`
}

// DeviceOAuthStart 向 MiniMax Code OAuth 设备授权端点申请设备码，返回用户要打开的地址、用户码和待轮询状态。
func (QuotaSource) DeviceOAuthStart(ctx context.Context, client *http.Client, t llm.QuotaTarget, challenge string) (llm.QuotaDeviceAuth, error) {
	if t.Preset != "minimax_token_plan" {
		return llm.QuotaDeviceAuth{}, fmt.Errorf("预设不是 MiniMax Token Plan")
	}
	site, ok := minimaxSiteOf(t.BaseURL)
	if !ok {
		return llm.QuotaDeviceAuth{}, fmt.Errorf("地址不是 MiniMax 入口")
	}
	now := t.Now
	if now.IsZero() {
		now = time.Now()
	}
	form := url.Values{"client_id": {minimaxOAuthClientID}, "scope": {minimaxOAuthScope}, "audience": {minimaxOAuthAudience},
		"code_challenge": {challenge}, "code_challenge_method": {"S256"}}
	body, status, err := minimaxOAuthForm(ctx, client, site.accountOrigin+"/oauth2/device/code", form)
	if err != nil {
		return llm.QuotaDeviceAuth{}, err
	}
	if e := minimaxString(body, "error"); e != "" {
		return llm.QuotaDeviceAuth{}, fmt.Errorf("MiniMax OAuth 设备授权失败：%s", minimaxErrText(body, e))
	}
	if body == nil || status >= 300 {
		return llm.QuotaDeviceAuth{}, fmt.Errorf("MiniMax OAuth 设备授权 HTTP %d", status)
	}
	deviceCode := minimaxString(body, "device_code")
	userCode := minimaxString(body, "user_code")
	verification := minimaxString(body, "verification_uri_complete")
	if verification == "" {
		verification = minimaxString(body, "verification_uri")
	}
	if verification == "" {
		verification = minimaxString(body, "verification_url")
	}
	expiresSec, expOK := minimaxNumber(body, "expires_in")
	pollUserCode := false
	if deviceCode == "" && userCode != "" {
		if at, ok := minimaxNumber(body, "expired_in"); ok && at > 0 {
			pollUserCode = true
			deviceCode = userCode
			if at >= 1e12 {
				expiresSec, expOK = (at-float64(now.UnixMilli()))/1000, true
			} else {
				expiresSec, expOK = at/1000, true
			}
		}
	}
	if deviceCode == "" || userCode == "" || !expOK || expiresSec <= 0 || verification == "" {
		return llm.QuotaDeviceAuth{}, fmt.Errorf("MiniMax OAuth 设备授权回复缺少字段")
	}
	vu, err := url.Parse(verification)
	origin, _ := url.Parse(site.accountOrigin)
	if err != nil || vu.Scheme != "https" || origin == nil || vu.Host != origin.Host || vu.User != nil || vu.Fragment != "" {
		return llm.QuotaDeviceAuth{}, fmt.Errorf("MiniMax OAuth 授权地址不合法")
	}
	pb, err := json.Marshal(minimaxDevicePending{Region: site.region, DeviceCode: deviceCode, UserCode: userCode, PollUserCode: pollUserCode})
	if err != nil {
		return llm.QuotaDeviceAuth{}, err
	}
	return llm.QuotaDeviceAuth{URL: verification, UserCode: userCode, Pending: string(pb),
		ExpiresAt: now.Add(time.Duration(expiresSec) * time.Second)}, nil
}

// DeviceOAuthPoll 轮询一次 MiniMax Code OAuth 令牌端点；还没授权时 done=false。
func (QuotaSource) DeviceOAuthPoll(ctx context.Context, client *http.Client, t llm.QuotaTarget, pending, verifier string) (llm.QuotaCredential, bool, error) {
	if t.Preset != "minimax_token_plan" {
		return llm.QuotaCredential{}, false, fmt.Errorf("预设不是 MiniMax Token Plan")
	}
	site, ok := minimaxSiteOf(t.BaseURL)
	if !ok {
		return llm.QuotaCredential{}, false, fmt.Errorf("地址不是 MiniMax 入口")
	}
	var p minimaxDevicePending
	if json.Unmarshal([]byte(pending), &p) != nil || p.Region == "" || p.DeviceCode == "" {
		return llm.QuotaCredential{}, false, fmt.Errorf("MiniMax 授权状态无效：%w", llm.ErrQuotaOAuthExpired)
	}
	if p.Region != site.region {
		return llm.QuotaCredential{}, false, fmt.Errorf("MiniMax 授权状态和账号地域不一致：%w", llm.ErrQuotaOAuthExpired)
	}
	form := url.Values{"grant_type": {minimaxOAuthDeviceGrant}, "client_id": {minimaxOAuthClientID}, "code_verifier": {verifier}}
	if p.PollUserCode {
		form.Set("user_code", p.UserCode)
	} else {
		form.Set("device_code", p.DeviceCode)
	}
	body, status, err := minimaxOAuthForm(ctx, client, site.accountOrigin+"/oauth2/token", form)
	if err != nil {
		return llm.QuotaCredential{}, false, err
	}
	state := minimaxString(body, "status")
	if state == "" {
		state = minimaxString(body, "error")
	}
	switch strings.ToLower(state) {
	case "pending", "authorization_pending", "slow_down":
		return llm.QuotaCredential{}, false, nil
	case "denied", "access_denied":
		return llm.QuotaCredential{}, false, fmt.Errorf("MiniMax %w", llm.ErrQuotaOAuthDenied)
	case "expired", "expired_token":
		return llm.QuotaCredential{}, false, fmt.Errorf("MiniMax %w", llm.ErrQuotaOAuthExpired)
	}
	if e := minimaxString(body, "error"); e != "" {
		return llm.QuotaCredential{}, false, fmt.Errorf("MiniMax OAuth 授权失败：%s", minimaxErrText(body, e))
	}
	if status >= 300 || body == nil {
		return llm.QuotaCredential{}, false, fmt.Errorf("MiniMax OAuth 换取令牌 HTTP %d", status)
	}
	now := t.Now
	if now.IsZero() {
		now = time.Now()
	}
	cred, err := minimaxTokenFromBody(body, now, "")
	if err != nil {
		return llm.QuotaCredential{}, false, err
	}
	return cred, true, nil
}

// minimaxOAuthForm 发一次 OAuth 表单请求，回复是一层 JSON 对象；错误在 status/error 字段里，读不出来也返回。
func minimaxOAuthForm(ctx context.Context, client *http.Client, endpoint string, form url.Values) (map[string]any, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "MiniMaxCode")
	if client == nil {
		client = http.DefaultClient
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return nil, res.StatusCode, err
	}
	return minimaxDecodeMap(raw), res.StatusCode, nil
}

func minimaxTokenFromBody(body map[string]any, now time.Time, previousRefresh string) (llm.QuotaCredential, error) {
	access := minimaxString(body, "access_token")
	refresh := minimaxString(body, "refresh_token")
	if refresh == "" {
		refresh = previousRefresh
	}
	tokenType := strings.ToLower(minimaxString(body, "token_type"))
	exp, ok := minimaxNumber(body, "expires_in")
	scope := minimaxString(body, "scope")
	if scope == "" {
		scope = minimaxJWTScope(access)
	}
	if access == "" || refresh == "" || tokenType != "bearer" || !ok || exp <= 0 || exp > 365*24*3600 || !minimaxHasScope(scope, minimaxOAuthScope) {
		return llm.QuotaCredential{}, errors.New("MiniMax OAuth 回复缺少有效的令牌或权限范围")
	}
	return llm.QuotaCredential{OAuthRefreshToken: refresh, OAuthAccessToken: access,
		OAuthExpiresAt: now.Add(time.Duration(exp) * time.Second)}, nil
}

func minimaxRefreshOAuth(ctx context.Context, client *http.Client, site minimaxSite, refreshToken string, now time.Time) (llm.QuotaCredential, error) {
	form := url.Values{"client_id": {minimaxOAuthClientID}, "grant_type": {"refresh_token"}, "refresh_token": {refreshToken},
		"scope": {minimaxOAuthScope}, "audience": {minimaxOAuthAudience}}
	body, status, err := minimaxOAuthForm(ctx, client, site.accountOrigin+"/oauth2/token", form)
	if err != nil {
		return llm.QuotaCredential{}, err
	}
	if e := minimaxString(body, "error"); e != "" {
		return llm.QuotaCredential{}, fmt.Errorf("MiniMax OAuth 刷新失败：%s", minimaxErrText(body, e))
	}
	if status >= 300 || body == nil {
		return llm.QuotaCredential{}, fmt.Errorf("MiniMax OAuth 刷新令牌 HTTP %d", status)
	}
	return minimaxTokenFromBody(body, now, refreshToken)
}

func minimaxErrText(body map[string]any, fallback string) string {
	if d := minimaxString(body, "error_description"); d != "" {
		return d
	}
	if d := minimaxString(body, "status_msg"); d != "" {
		return d
	}
	if d := minimaxString(body, "message"); d != "" {
		return d
	}
	return fallback
}

func minimaxHasScope(scope, want string) bool {
	for _, s := range strings.Fields(scope) {
		if s == want {
			return true
		}
	}
	return false
}

func minimaxJWTScope(token string) string {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return ""
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		raw, err = base64.URLEncoding.DecodeString(parts[1])
		if err != nil {
			return ""
		}
	}
	m := minimaxDecodeMap(raw)
	if m == nil {
		return ""
	}
	if s := minimaxScopeValue(m["scope"]); s != "" {
		return s
	}
	return minimaxScopeValue(m["scp"])
}

func minimaxScopeValue(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case []any:
		var out []string
		for _, item := range x {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return strings.Join(out, " ")
	default:
		return ""
	}
}

// minimaxMembership 用 OAuth 凭据读 MiniMax Code 账号的套餐档位和到期时刻；返回刷新后的凭据（如有）。
func minimaxMembership(ctx context.Context, client *http.Client, site minimaxSite, cred llm.QuotaCredential, now time.Time) (string, time.Time, *llm.QuotaCredential, error) {
	refreshed := false
	updated := func() *llm.QuotaCredential {
		if !refreshed {
			return nil
		}
		c := cred
		return &c
	}
	refresh := func() error {
		nc, err := minimaxRefreshOAuth(ctx, client, site, cred.OAuthRefreshToken, now)
		if err != nil {
			return err
		}
		cred = llm.QuotaCredential{OAuthRefreshToken: nc.OAuthRefreshToken, OAuthAccessToken: nc.OAuthAccessToken, OAuthExpiresAt: nc.OAuthExpiresAt}
		refreshed = true
		return nil
	}
	if cred.OAuthAccessToken == "" || !now.Add(time.Minute).Before(cred.OAuthExpiresAt) {
		if err := refresh(); err != nil {
			return "", time.Time{}, updated(), err
		}
	}
	for try := 0; try < 2; try++ {
		plan, until, authFail, err := minimaxReadMembership(ctx, client, site, cred.OAuthAccessToken, now)
		if err != nil {
			if authFail && try == 0 && !refreshed {
				if rerr := refresh(); rerr != nil {
					return "", time.Time{}, updated(), rerr
				}
				continue
			}
			return "", time.Time{}, updated(), err
		}
		return plan, until, updated(), nil
	}
	return "", time.Time{}, updated(), errors.New("MiniMax OAuth 授权已失效，请重新授权")
}

// minimaxReadMembership 读账号身份、个人工作区和套餐信息：user/info → get_user_extra_info → get_membership_info。
func minimaxReadMembership(ctx context.Context, client *http.Client, site minimaxSite, token string, now time.Time) (string, time.Time, bool, error) {
	raw, authFail, err := minimaxMatrixCall(ctx, client, site, token, http.MethodGet, "/v1/api/user/info", nil, "0", now)
	if err != nil {
		return "", time.Time{}, authFail, err
	}
	info := minimaxDecodeMap(raw)
	userID := minimaxRealUserID(info)
	if userID == "" {
		return "", time.Time{}, false, errors.New("MiniMax 账号资料里没有账号编号")
	}
	extraRaw, authFail, err := minimaxMatrixCall(ctx, client, site, token, http.MethodPost, "/matrix/api/v1/user/get_user_extra_info", []byte("{}"), userID, now)
	if err != nil {
		return "", time.Time{}, authFail, err
	}
	ws := minimaxPersonalWorkspace(minimaxDecodeMap(extraRaw))
	if ws == nil {
		return "", time.Time{}, false, errors.New("MiniMax 账号没有个人工作区")
	}
	plan, until := minimaxMembershipFields(ws)
	if wid, ok := ws["workspace_id"]; ok {
		payload, _ := json.Marshal(map[string]any{"workspace_id": wid})
		mraw, authFail, err := minimaxMatrixCall(ctx, client, site, token, http.MethodPost, "/matrix/api/v1/commerce/get_membership_info", payload, userID, now)
		if err != nil {
			return "", time.Time{}, authFail, err
		}
		p2, u2 := minimaxMembershipFields(minimaxDecodeMap(mraw))
		if p2 != "" {
			plan = p2
		}
		if !u2.IsZero() {
			until = u2
		}
	}
	return plan, until, false, nil
}

func minimaxRealUserID(m map[string]any) string {
	if m == nil {
		return ""
	}
	var candidates []map[string]any
	if data, ok := m["data"].(map[string]any); ok {
		if u, ok := data["userInfo"].(map[string]any); ok {
			candidates = append(candidates, u)
		}
		if u, ok := data["user_info"].(map[string]any); ok {
			candidates = append(candidates, u)
		}
	}
	if u, ok := m["userInfo"].(map[string]any); ok {
		candidates = append(candidates, u)
	}
	if u, ok := m["user_info"].(map[string]any); ok {
		candidates = append(candidates, u)
	}
	for _, u := range candidates {
		if id := minimaxString(u, "realUserID", "real_user_id"); id != "" {
			return id
		}
	}
	return ""
}

func minimaxPersonalWorkspace(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	arr, _ := m["workspaces"].([]any)
	if arr == nil {
		if data, ok := m["data"].(map[string]any); ok {
			arr, _ = data["workspaces"].([]any)
		}
	}
	for _, item := range arr {
		ws, _ := item.(map[string]any)
		if ws == nil {
			continue
		}
		wt, ok := minimaxAnyNumber(ws["workspace_type"])
		if ok && wt == 0 {
			if _, ok := ws["workspace_id"]; ok {
				return ws
			}
		}
	}
	return nil
}

// minimaxMembershipFields 读 token_plan_tier 和 token_plan_expires_at（顶层或 data 里）。
func minimaxMembershipFields(m map[string]any) (string, time.Time) {
	if m == nil {
		return "", time.Time{}
	}
	read := func(src map[string]any) (string, time.Time) {
		if src == nil {
			return "", time.Time{}
		}
		tier := minimaxString(src, "token_plan_tier")
		var until time.Time
		if f, ok := minimaxNumber(src, "token_plan_expires_at"); ok && f > 0 {
			if f >= 1e12 {
				until = time.UnixMilli(int64(f))
			} else if f >= 1e9 {
				until = time.Unix(int64(f), 0)
			}
		}
		return tier, until
	}
	tier, until := read(m)
	if data, ok := m["data"].(map[string]any); ok {
		t2, u2 := read(data)
		if tier == "" {
			tier = t2
		}
		if until.IsZero() {
			until = u2
		}
	}
	return tier, until
}

// minimaxMatrixCall 调官方 matrix 账号接口：自动带签名头；第一个可用域名失败时试下一个。
func minimaxMatrixCall(ctx context.Context, client *http.Client, site minimaxSite, token, method, path string, payload []byte, userID string, now time.Time) ([]byte, bool, error) {
	if client == nil {
		client = http.DefaultClient
	}
	var lastErr error
	for _, origin := range site.matrixOrigins {
		req, err := minimaxMatrixRequest(ctx, origin, site.region, token, method, path, payload, userID, now)
		if err != nil {
			lastErr = err
			continue
		}
		res, err := client.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		raw, rerr := io.ReadAll(io.LimitReader(res.Body, 1<<20))
		_ = res.Body.Close()
		if rerr != nil {
			lastErr = rerr
			continue
		}
		if res.StatusCode == 401 || res.StatusCode == 403 {
			return nil, true, errors.New("MiniMax OAuth 授权已失效，请重新授权")
		}
		if res.StatusCode >= 300 {
			if res.StatusCode == 404 || res.StatusCode >= 500 {
				lastErr = fmt.Errorf("MiniMax 会员接口 HTTP %d：%s", res.StatusCode, minimaxSnippet(raw))
				continue
			}
			return nil, false, fmt.Errorf("MiniMax 会员接口 HTTP %d：%s", res.StatusCode, minimaxSnippet(raw))
		}
		body := minimaxDecodeMap(raw)
		if body == nil {
			lastErr = fmt.Errorf("MiniMax 会员接口回复读不懂：%s", minimaxSnippet(raw))
			continue
		}
		if code := minimaxMatrixCode(body); code != "" {
			if code == "1000048" || code == "1004" {
				return nil, true, errors.New("MiniMax OAuth 授权已失效，请重新授权")
			}
			return nil, false, fmt.Errorf("MiniMax 会员接口返回 %s", code)
		}
		return raw, false, nil
	}
	if lastErr == nil {
		lastErr = errors.New("MiniMax 会员接口不可用")
	}
	return nil, false, lastErr
}

func minimaxMatrixRequest(ctx context.Context, origin, region, token, method, path string, payload []byte, userID string, now time.Time) (*http.Request, error) {
	u, err := url.Parse(origin + path)
	if err != nil {
		return nil, err
	}
	lang := "zh"
	if region == "en" {
		lang = "en"
	}
	_, offset := now.Zone()
	q := u.Query()
	q.Set("device_platform", "mcode")
	q.Set("biz_id", "3")
	q.Set("app_id", "3001")
	q.Set("version_code", "22201")
	q.Set("unix", strconv.FormatInt(now.UnixMilli(), 10))
	q.Set("timezone_offset", strconv.Itoa(offset))
	q.Set("sys_language", lang)
	q.Set("lang", lang)
	q.Set("device_id", "0")
	q.Set("os_name", "linux")
	q.Set("browser_name", "mcode")
	if userID == "" {
		userID = "0"
	}
	q.Set("user_id", userID)
	q.Set("client", "mcode")
	u.RawQuery = q.Encode()
	var body io.Reader
	if payload != nil {
		body = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "MiniMaxCode")
	req.Header.Set("Authorization", "Bearer "+token)
	pathWithSearch := u.EscapedPath() + "?" + u.RawQuery
	signBody := "{}"
	if payload != nil {
		signBody = string(payload)
	}
	requestTime := strconv.FormatInt(now.UnixMilli(), 10)
	req.Header.Set("yy", minimaxMD5(minimaxEncodeURIComponent(pathWithSearch)+"_"+signBody+minimaxMD5(requestTime)+"ooui"))
	second := strconv.FormatInt(now.Unix(), 10)
	req.Header.Set("x-timestamp", second)
	sig := second + minimaxMatrixSalt
	if method == http.MethodPost && payload != nil {
		sig += string(payload)
	}
	req.Header.Set("x-signature", minimaxMD5(sig))
	return req, nil
}

func minimaxMatrixCode(m map[string]any) string {
	if m == nil {
		return ""
	}
	for _, key := range []string{"statusInfo", "status_info", "base_resp"} {
		if sub, ok := m[key].(map[string]any); ok {
			if code := minimaxCodeString(sub["code"]); code != "" && code != "0" {
				return code
			}
			if key == "base_resp" {
				if code := minimaxCodeString(sub["status_code"]); code != "" && code != "0" {
					return code
				}
			}
		}
	}
	if success, ok := m["success"].(bool); ok && !success {
		if code := minimaxCodeString(m["code"]); code != "" {
			return code
		}
		return "failed"
	}
	return ""
}

func minimaxCodeString(v any) string {
	switch x := v.(type) {
	case json.Number:
		return x.String()
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case string:
		return strings.TrimSpace(x)
	default:
		return ""
	}
}

func minimaxDecodeMap(raw []byte) map[string]any {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var m map[string]any
	if dec.Decode(&m) != nil {
		return nil
	}
	return m
}

func minimaxString(m map[string]any, keys ...string) string {
	if m == nil {
		return ""
	}
	for _, k := range keys {
		if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

func minimaxNumber(m map[string]any, keys ...string) (float64, bool) {
	if m == nil {
		return 0, false
	}
	for _, k := range keys {
		if v, ok := m[k]; ok {
			if f, ok := minimaxAnyNumber(v); ok {
				return f, true
			}
		}
	}
	return 0, false
}

func minimaxAnyNumber(v any) (float64, bool) {
	switch x := v.(type) {
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	case float64:
		return x, true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		return f, err == nil
	default:
		return 0, false
	}
}

func minimaxMD5(s string) string {
	d := md5.Sum([]byte(s))
	return hex.EncodeToString(d[:])
}

// minimaxEncodeURIComponent 同 JavaScript 的 encodeURIComponent（matrix 签名里的 yy 用它）。
func minimaxEncodeURIComponent(s string) string {
	const digits = "0123456789ABCDEF"
	out := make([]byte, 0, len(s))
	for _, b := range []byte(s) {
		if b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || strings.ContainsRune("-_.!~*'()", rune(b)) {
			out = append(out, b)
		} else {
			out = append(out, '%', digits[b>>4], digits[b&15])
		}
	}
	return string(out)
}
