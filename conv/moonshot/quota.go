package moonshot

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"rosetta/sdk/llm"
)

// QuotaSource 是 Kimi Code 的额度查询：GET <base>/v1/usages。
type QuotaSource struct{}

func moonshotQuotaURL(base string) string {
	u, err := url.Parse(strings.TrimRight(base, "/"))
	if err != nil || u.Scheme != "https" || !strings.EqualFold(u.Hostname(), "api.kimi.com") {
		return ""
	}
	p := strings.TrimRight(u.Path, "/")
	if p != "/coding" && !strings.HasPrefix(p, "/coding/") {
		return ""
	}
	base = strings.TrimRight(base, "/")
	if strings.HasSuffix(base, "/v1") {
		return base + "/usages"
	}
	return base + "/v1/usages"
}

// moonshotMeURL 是 Kimi Code 用户资料地址（/coding/v1/me，返回套餐名 user_level_name）；只认官方入口。
func moonshotMeURL(base string) string {
	u, err := url.Parse(strings.TrimRight(base, "/"))
	if err != nil || u.Scheme != "https" || !strings.EqualFold(u.Hostname(), "api.kimi.com") {
		return ""
	}
	p := strings.TrimRight(u.Path, "/")
	if p != "/coding" && p != "/coding/v1" {
		return ""
	}
	return u.Scheme + "://" + u.Host + "/coding/v1/me"
}

// moonshotPlan 顺路查 Kimi Code 套餐名（user_level_name，例 Allegro）；查不到不影响额度查询。
// 第二个返回值表示这次是否明确拿到了套餐信息（接口 2xx 且回复解析成功）：false 时调用方保留旧套餐名。
func moonshotPlan(ctx context.Context, client *http.Client, meURL, apiKey string) (string, bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, meURL, nil)
	if err != nil {
		return "", false
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Accept", "application/json")
	if client == nil {
		client = http.DefaultClient
	}
	res, err := client.Do(req)
	if err != nil {
		return "", false
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		return "", false
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return "", false
	}
	var body struct {
		UserLevelName string `json:"user_level_name"`
	}
	if json.Unmarshal(raw, &body) != nil {
		return "", false
	}
	return strings.TrimSpace(body.UserLevelName), true
}

// QuotaSupport 见 llm.QuotaSource。
func (QuotaSource) QuotaSupport(t llm.QuotaTarget) llm.QuotaSupport {
	if t.Preset != "kimi_code" {
		return llm.QuotaSupport{}
	}
	if moonshotQuotaURL(t.BaseURL) == "" {
		return llm.QuotaSupport{}
	}
	return llm.QuotaSupport{Supported: true, Ready: true}
}

// FetchQuota 见 llm.QuotaSource。
func (QuotaSource) FetchQuota(ctx context.Context, client *http.Client, t llm.QuotaTarget) (llm.QuotaReading, error) {
	u := moonshotQuotaURL(t.BaseURL)
	if u == "" {
		return llm.QuotaReading{}, fmt.Errorf("地址不是 Kimi Code 入口")
	}
	if t.APIKey == "" {
		return llm.QuotaReading{}, fmt.Errorf("缺少 API Key")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return llm.QuotaReading{}, err
	}
	req.Header.Set("Authorization", "Bearer "+t.APIKey)
	req.Header.Set("Accept", "application/json")
	if client == nil {
		client = http.DefaultClient
	}
	res, err := client.Do(req)
	if err != nil {
		return llm.QuotaReading{}, err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return llm.QuotaReading{}, err
	}
	if res.StatusCode >= 300 {
		return llm.QuotaReading{}, fmt.Errorf("Kimi 额度接口 HTTP %d：%s", res.StatusCode, quotaSnippet(raw))
	}
	windows, err := parseMoonshotQuota(raw)
	if err != nil {
		return llm.QuotaReading{}, err
	}
	plan, planKnown := "", false
	if me := moonshotMeURL(t.BaseURL); me != "" {
		plan, planKnown = moonshotPlan(ctx, client, me, t.APIKey)
	}
	return llm.QuotaReading{Windows: windows, Plan: plan, PlanKnown: planKnown}, nil
}

func parseMoonshotQuota(raw []byte) ([]llm.QuotaWindow, error) {
	var body struct {
		Usages map[string]struct {
			UsedRatio *float64 `json:"used_ratio"`
			ResetTime string   `json:"reset_time"`
		} `json:"usages"`
		Limits []struct {
			Window struct {
				Duration int    `json:"duration"`
				TimeUnit string `json:"timeUnit"`
			} `json:"window"`
			Detail struct {
				Limit     any    `json:"limit"`
				Remaining any    `json:"remaining"`
				Used      any    `json:"used"`
				ResetTime string `json:"resetTime"`
			} `json:"detail"`
		} `json:"limits"`
		Usage struct {
			Limit     any    `json:"limit"`
			Remaining any    `json:"remaining"`
			Used      any    `json:"used"`
			ResetTime string `json:"resetTime"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, fmt.Errorf("Kimi 额度回复读不懂：%s", quotaSnippet(raw))
	}
	var out []llm.QuotaWindow
	// 新格式：usages 里存在有效窗口时整包采用。
	if len(body.Usages) > 0 {
		for _, spec := range []struct {
			key     string
			minutes int
		}{{"limit_5h", llm.MinutesFiveHour}, {"limit_7d", llm.MinutesWeek}, {"limit_month_total", llm.MinutesMonth}} {
			it, ok := body.Usages[spec.key]
			if !ok || it.UsedRatio == nil {
				continue
			}
			w := llm.QuotaWindow{Minutes: spec.minutes, UsedPercent: clampPct(*it.UsedRatio * 100)}
			if t := parseTime(it.ResetTime); !t.IsZero() {
				w.ResetAt = t.Unix()
			}
			out = append(out, w)
		}
		if len(out) > 0 {
			return dedupeWindows(out), nil
		}
	}
	// 旧格式只在 usages 没有有效窗口时整体回退。
	for _, it := range body.Limits {
		if strings.ToUpper(it.Window.TimeUnit) != "TIME_UNIT_MINUTE" || it.Window.Duration != 300 {
			continue
		}
		if pct, ok := countPct(it.Detail.Limit, it.Detail.Remaining, it.Detail.Used); ok {
			w := llm.QuotaWindow{Minutes: llm.MinutesFiveHour, UsedPercent: pct}
			if t := parseTime(it.Detail.ResetTime); !t.IsZero() {
				w.ResetAt = t.Unix()
			}
			out = append(out, w)
		}
	}
	if pct, ok := countPct(body.Usage.Limit, body.Usage.Remaining, body.Usage.Used); ok {
		w := llm.QuotaWindow{Minutes: llm.MinutesWeek, UsedPercent: pct}
		if t := parseTime(body.Usage.ResetTime); !t.IsZero() {
			w.ResetAt = t.Unix()
		}
		out = append(out, w)
	}
	out = dedupeWindows(out)
	if len(out) == 0 {
		return nil, fmt.Errorf("Kimi 额度回复里没有用量窗口：%s", quotaSnippet(raw))
	}
	return out, nil
}

// dedupeWindows 同一窗口长度只留第一条（防止旧格式多条 300 分钟记录导致落库主键冲突）。
func dedupeWindows(ws []llm.QuotaWindow) []llm.QuotaWindow {
	seen := map[int]bool{}
	out := ws[:0]
	for _, w := range ws {
		if seen[w.Minutes] {
			continue
		}
		seen[w.Minutes] = true
		out = append(out, w)
	}
	return out
}

func num(v any) (float64, bool) {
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

func countPct(limit, remaining, used any) (float64, bool) {
	l, ok := num(limit)
	if !ok || l <= 0 {
		return 0, false
	}
	if u, ok := num(used); ok {
		return clampPct(u / l * 100), true
	}
	if r, ok := num(remaining); ok {
		return clampPct((l - r) / l * 100), true
	}
	return 0, false
}

func clampPct(p float64) float64 {
	if math.IsNaN(p) || p < 0 {
		return 0
	}
	if p > 100 {
		return 100
	}
	return p
}

func parseTime(s string) time.Time {
	if strings.TrimSpace(s) == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}
	}
	return t
}

func quotaSnippet(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 160 {
		s = s[:160]
	}
	return s
}
