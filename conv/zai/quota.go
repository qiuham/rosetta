package zai

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"rosetta/sdk/llm"
)

// QuotaSource 是智谱 GLM Coding Plan 的额度查询：GET <origin>/api/monitor/usage/quota/limit。
type QuotaSource struct{}

func zaiOriginFromTarget(t llm.QuotaTarget) string {
	// 共享路径（/api/anthropic、/api/v1）也属于按量入口，必须明确是 Coding Plan 预设才查额度。
	if t.Preset != "glm_coding_plan" {
		return ""
	}
	u, err := url.Parse(strings.TrimRight(t.BaseURL, "/"))
	if err != nil || u.Scheme != "https" {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if host != "open.bigmodel.cn" && host != "api.z.ai" {
		return ""
	}
	p := strings.TrimRight(u.Path, "/")
	// 只认 Coding Plan 的入口路径；标准按量 API（/api/paas/v4 等）不算。
	if p != "/api/anthropic" && p != "/api/v1" && !strings.Contains(p, "/api/coding/") {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// QuotaSupport 见 llm.QuotaSource。
func (QuotaSource) QuotaSupport(t llm.QuotaTarget) llm.QuotaSupport {
	if zaiOriginFromTarget(t) == "" {
		return llm.QuotaSupport{}
	}
	return llm.QuotaSupport{Supported: true, Ready: true}
}

// FetchQuota 见 llm.QuotaSource。
func (QuotaSource) FetchQuota(ctx context.Context, client *http.Client, t llm.QuotaTarget) (llm.QuotaReading, error) {
	origin := zaiOriginFromTarget(t)
	if origin == "" {
		return llm.QuotaReading{}, fmt.Errorf("地址或预设不是智谱 Coding Plan 入口")
	}
	if t.APIKey == "" {
		return llm.QuotaReading{}, fmt.Errorf("缺少 API Key")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, origin+"/api/monitor/usage/quota/limit", nil)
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
		return llm.QuotaReading{}, fmt.Errorf("智谱额度接口 HTTP %d：%s", res.StatusCode, snippet(raw))
	}
	var body struct {
		Code    int             `json:"code"`
		Msg     string          `json:"msg"`
		Success *bool           `json:"success"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return llm.QuotaReading{}, fmt.Errorf("智谱额度接口回复读不懂：%s", snippet(raw))
	}
	if body.Code != 0 && body.Code != 200 || body.Success != nil && !*body.Success {
		return llm.QuotaReading{}, fmt.Errorf("智谱额度接口失败：%d %s", body.Code, body.Msg)
	}
	var data struct {
		Level  string `json:"level"`
		Limits []struct {
			Type         string   `json:"type"`
			Unit         int      `json:"unit"`
			Number       int      `json:"number"`
			Usage        *float64 `json:"usage"`
			CurrentValue *float64 `json:"currentValue"`
			Percentage   *float64 `json:"percentage"`
			NextReset    int64    `json:"nextResetTime"`
		} `json:"limits"`
	}
	if err := json.Unmarshal(body.Data, &data); err != nil {
		return llm.QuotaReading{}, fmt.Errorf("智谱额度回复里的 data 读不懂：%s", snippet(body.Data))
	}
	// 同一窗口可能有 CREDIT_LIMIT 和 TOKENS_LIMIT 两条，优先 CREDIT_LIMIT。
	windows := map[int]llm.QuotaWindow{}
	priority := map[int]int{}
	for _, item := range data.Limits {
		var minutes int
		switch {
		case item.Unit == 3 && item.Number == 5:
			minutes = llm.MinutesFiveHour
		case item.Unit == 6 && item.Number == 1:
			minutes = llm.MinutesWeek
		default:
			continue
		}
		var pct float64
		have := false
		if item.Percentage != nil {
			pct, have = *item.Percentage, true
		} else if item.Usage != nil && item.CurrentValue != nil && *item.Usage > 0 {
			pct, have = *item.CurrentValue / *item.Usage * 100, true
		}
		if !have {
			continue
		}
		if pct < 0 {
			pct = 0
		}
		if pct > 100 {
			pct = 100
		}
		prio := 1
		if strings.EqualFold(item.Type, "CREDIT_LIMIT") {
			prio = 2
		}
		if old, ok := priority[minutes]; ok && old >= prio {
			continue
		}
		priority[minutes] = prio
		w := llm.QuotaWindow{Minutes: minutes, UsedPercent: pct}
		if item.NextReset > 0 {
			if item.NextReset > 1e12 {
				w.ResetAt = item.NextReset / 1000
			} else {
				w.ResetAt = item.NextReset
			}
		}
		windows[minutes] = w
	}
	if len(windows) == 0 {
		return llm.QuotaReading{}, fmt.Errorf("智谱额度回复里没有 5 小时/周窗口")
	}
	out := llm.QuotaReading{Plan: zaiPlanName(data.Level), PlanKnown: true}
	if until, ok := zaiSubscriptionUntil(ctx, client, origin, t.APIKey); ok {
		out.SubscriptionUntil, out.SubscriptionUntilKnown = until, true
	}
	for _, m := range []int{llm.MinutesFiveHour, llm.MinutesWeek} {
		if w, ok := windows[m]; ok {
			out.Windows = append(out.Windows, w)
		}
	}
	return out, nil
}

// zaiSubscriptionUntil 查智谱 Coding Plan 当前订阅的到期时刻（/api/biz/subscription/list，API Key 即可查）；
// 这个接口是可选信息，失败不影响额度查询。
func zaiSubscriptionUntil(ctx context.Context, client *http.Client, origin, apiKey string) (time.Time, bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, origin+"/api/biz/subscription/list?pageSize=9999&pageNum=1", nil)
	if err != nil {
		return time.Time{}, false
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Accept", "application/json")
	if client == nil {
		client = http.DefaultClient
	}
	res, err := client.Do(req)
	if err != nil {
		return time.Time{}, false
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil || res.StatusCode >= 300 {
		return time.Time{}, false
	}
	var body struct {
		Code    int
		Success *bool
		Data    []struct {
			Status          string `json:"status"`
			Valid           string `json:"valid"`
			NextRenewTime   string `json:"nextRenewTime"`
			InCurrentPeriod bool   `json:"inCurrentPeriod"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &body) != nil || body.Code != 0 && body.Code != 200 || body.Success != nil && !*body.Success {
		return time.Time{}, false
	}
	type sub struct {
		status, valid, next string
		current             bool
	}
	subs := make([]sub, 0, len(body.Data))
	for _, x := range body.Data {
		subs = append(subs, sub{strings.ToUpper(strings.TrimSpace(x.Status)), x.Valid, x.NextRenewTime, x.InCurrentPeriod})
	}
	// 只认明确的 VALID 订阅：优先当前周期且有效的，其次第一条有效的；没有有效订阅时不知道。
	pick := -1
	for _, want := range []func(sub) bool{
		func(x sub) bool { return x.current && x.status == "VALID" },
		func(x sub) bool { return x.status == "VALID" },
	} {
		for i, x := range subs {
			if want(x) {
				pick = i
				break
			}
		}
		if pick >= 0 {
			break
		}
	}
	if pick < 0 {
		return time.Time{}, false
	}
	x := subs[pick]
	if t := zaiParseDate(x.valid); !t.IsZero() {
		return t, true
	}
	if t := zaiParseDate(x.next); !t.IsZero() {
		return t, true
	}
	return time.Time{}, false
}

var zaiDateRe = regexp.MustCompile(`\d{4}-\d{2}-\d{2}(?: \d{2}:\d{2}:\d{2})?`)

// zaiParseDate 读 valid 或 nextRenewTime：valid 可能是 "起-止" 区间（取终止时刻）或单日期；都按北京时间。
func zaiParseDate(s string) time.Time {
	ms := zaiDateRe.FindAllString(strings.TrimSpace(s), -1)
	if len(ms) == 0 {
		return time.Time{}
	}
	s = ms[len(ms)-1]
	loc := time.FixedZone("CST", 8*3600)
	for _, layout := range []string{"2006-01-02 15:04:05", "2006-01-02"} {
		if t, err := time.ParseInLocation(layout, s, loc); err == nil {
			return t
		}
	}
	return time.Time{}
}

func zaiPlanName(level string) string {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "lite":
		return "Lite"
	case "essential":
		return "Essential"
	case "standard":
		return "Standard"
	case "pro":
		return "Pro"
	case "max":
		return "Max"
	default:
		return level
	}
}

func snippet(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 160 {
		s = s[:160]
	}
	return s
}
