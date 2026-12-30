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

// QuotaSource 是阿里云百炼个人 Token Plan 的额度查询：用账号配置的阿里云 AK/SK 换 console token，
// 再请求百炼控制台网关（流程照 magpie 的 internal/provider/alibaba_usage.go，和官方 bl CLI 一致）。
type QuotaSource struct{}

type aliSite struct {
	region, mint, gateway, action string
}

var aliSites = map[string]aliSite{
	"cn-beijing":     {"cn-beijing", "modelstudio.cn-beijing.aliyuncs.com", "bailian-cs.console.aliyun.com", "BroadScopeAspnGateway"},
	"ap-southeast-1": {"ap-southeast-1", "modelstudio.ap-southeast-1.aliyuncs.com", "bailian-singapore-cs.alibabacloud.com", "IntlBroadScopeAspnGateway"},
}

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
	if !t.Credential.Configured && (t.Credential.AccessKeyID == "" || t.Credential.SecretAccessKey == "") {
		return llm.QuotaSupport{Supported: true, Ready: false, Missing: "阿里云 AccessKey ID 和 SecretAccessKey"}
	}
	return llm.QuotaSupport{Supported: true, Ready: true}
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

// FetchQuota 见 llm.QuotaSource。
func (QuotaSource) FetchQuota(ctx context.Context, client *http.Client, t llm.QuotaTarget) (llm.QuotaReading, error) {
	if t.Preset != "bailian_token_plan" {
		return llm.QuotaReading{}, fmt.Errorf("预设不是百炼 Token Plan")
	}
	site, ok := aliPlanSite(t.BaseURL)
	if !ok {
		return llm.QuotaReading{}, fmt.Errorf("地址不是阿里云百炼 Token Plan 入口")
	}
	ak, sk := t.Credential.AccessKeyID, t.Credential.SecretAccessKey
	if ak == "" || sk == "" {
		return llm.QuotaReading{}, fmt.Errorf("缺少阿里云 AccessKey ID 和 SecretAccessKey")
	}
	now := t.Now
	if now.IsZero() {
		now = time.Now()
	}
	if client == nil {
		client = http.DefaultClient
	}
	skSum := sha256.Sum256([]byte(sk))
	key := ak + "\x00" + hex.EncodeToString(skSum[:8]) + "\x00" + site.region
	for try := 0; ; try++ {
		aliTokenMu.Lock()
		tok, ok := aliTokens[key]
		aliTokenMu.Unlock()
		if !ok || try > 0 || now.Before(tok.at) || now.Sub(tok.at) > aliTokenTTL {
			minted, err := aliMintToken(ctx, client, ak, sk, site, now)
			if err != nil {
				return llm.QuotaReading{}, err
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
		raw, err := aliGateway(ctx, client, tok.token, site)
		if err == errAliNotLogged {
			if try == 0 {
				continue
			}
			return llm.QuotaReading{}, fmt.Errorf("百炼控制台返回 BailianGateway.Login.NotLogined：请检查阿里云 AccessKey 是否有额度查询权限并在百炼工作区")
		}
		if err != nil {
			return llm.QuotaReading{}, err
		}
		ws := aliReadWindows(raw)
		if len(ws) == 0 {
			return llm.QuotaReading{}, fmt.Errorf("百炼 Token Plan 没有返回额度窗口（可能是不限量或不是个人 Token Plan）")
		}
		plan := aliReadPlan(raw)
		if plan == "" {
			plan = "Token Plan"
		}
		return llm.QuotaReading{Windows: ws, Plan: plan}, nil
	}
}

func aliACSHeaders(ak, sk, host, path, action, version string, body []byte, now time.Time, nonce string) map[string]string {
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
	aliACSAction  = "GenerateCLIAccessToken"
	aliACSVersion = "2026-02-10"
	aliACSPath    = "/modelstudio/cli/generateAccessToken"
	aliUsageAPI   = "zeldaHttp.apikeyMgr./tokenplan/personal/api/v2/usage"
)

func aliMintToken(ctx context.Context, client *http.Client, ak, sk string, site aliSite, now time.Time) (string, error) {
	h := aliACSHeaders(ak, sk, site.mint, aliACSPath, aliACSAction, aliACSVersion, nil, now, aliNonce())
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

func aliGateway(ctx context.Context, client *http.Client, token string, site aliSite) ([]byte, error) {
	params, _ := json.Marshal(map[string]any{
		"Api": aliUsageAPI, "V": "1.0",
		"Data": map[string]any{"cornerstoneParam": map[string]any{
			"protocol": "V2", "console": "ONE_CONSOLE", "productCode": "p_efm", "switchUserType": 3, "consoleSite": "BAILIAN_ALIYUN"}},
	})
	form := url.Values{"params": {string(params)}, "region": {site.region}}
	u := "https://" + site.gateway + "/cli/api.json?action=" + site.action + "&product=sfm_bailian&api=" + url.QueryEscape(aliUsageAPI)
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
			return nil, fmt.Errorf("百炼控制台返回 %s：这个 RAM 用户不在百炼工作区，请先加入百炼业务空间或使用主账号 AccessKey", code)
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

// aliReadPlan 读控制台回复里的套餐名（planName 字段，没有时返回空，由调用方兜底）。
func aliReadPlan(raw []byte) string {
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return ""
	}
	s, _ := m["planName"].(string)
	return strings.TrimSpace(s)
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
