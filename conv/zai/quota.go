package zai

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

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
	out := llm.QuotaReading{Plan: zaiPlanName(data.Level)}
	for _, m := range []int{llm.MinutesFiveHour, llm.MinutesWeek} {
		if w, ok := windows[m]; ok {
			out.Windows = append(out.Windows, w)
		}
	}
	return out, nil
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
