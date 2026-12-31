package minimax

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

// QuotaSource 是 MiniMax Token Plan 的额度查询：GET <origin>/backend/account/token_plan/remains_percent。
type QuotaSource struct{}

func minimaxOrigin(base string) string {
	u, err := url.Parse(strings.TrimRight(base, "/"))
	if err != nil || u.Scheme != "https" {
		return ""
	}
	h := strings.ToLower(u.Hostname())
	if !(h == "minimax.cn" || strings.HasSuffix(h, ".minimax.cn") || h == "minimaxi.com" || strings.HasSuffix(h, ".minimaxi.com") || h == "minimax.io" || strings.HasSuffix(h, ".minimax.io")) {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// QuotaSupport 见 llm.QuotaSource。
func (QuotaSource) QuotaSupport(t llm.QuotaTarget) llm.QuotaSupport {
	if t.Preset != "minimax_token_plan" {
		return llm.QuotaSupport{}
	}
	if minimaxOrigin(t.BaseURL) == "" {
		return llm.QuotaSupport{}
	}
	return llm.QuotaSupport{Supported: true, Ready: true, PlanFromQuotaOAuth: true}
}

// FetchQuota 见 llm.QuotaSource。
func (QuotaSource) FetchQuota(ctx context.Context, client *http.Client, t llm.QuotaTarget) (llm.QuotaReading, error) {
	origin := minimaxOrigin(t.BaseURL)
	if origin == "" {
		return llm.QuotaReading{}, fmt.Errorf("地址不是 MiniMax 入口")
	}
	if t.APIKey == "" {
		return llm.QuotaReading{}, fmt.Errorf("缺少 API Key")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, origin+"/backend/account/token_plan/remains_percent", nil)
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
		return llm.QuotaReading{}, fmt.Errorf("MiniMax 额度接口 HTTP %d：%s", res.StatusCode, minimaxSnippet(raw))
	}
	var body struct {
		ModelRemains []struct {
			ModelName                  string `json:"model_name"`
			CurrentIntervalUsedPercent string `json:"current_interval_used_percent"`
			CurrentIntervalStatus      int    `json:"current_interval_status"`
			EndTime                    int64  `json:"end_time"`
			CurrentWeeklyUsedPercent   string `json:"current_weekly_used_percent"`
			CurrentWeeklyStatus        int    `json:"current_weekly_status"`
			WeeklyEndTime              int64  `json:"weekly_end_time"`
		} `json:"model_remains"`
		BaseResp struct {
			StatusCode json.RawMessage `json:"status_code"`
			StatusMsg  string          `json:"status_msg"`
		} `json:"base_resp"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return llm.QuotaReading{}, fmt.Errorf("MiniMax 额度回复读不懂：%s", minimaxSnippet(raw))
	}
	if code := strings.Trim(string(body.BaseResp.StatusCode), `"`); code != "" && code != "0" {
		return llm.QuotaReading{}, fmt.Errorf("MiniMax 额度接口失败：%s %s", code, body.BaseResp.StatusMsg)
	}
	for i := range body.ModelRemains {
		x := &body.ModelRemains[i]
		if x.ModelName == "general" {
			var ws []llm.QuotaWindow
			if x.CurrentIntervalStatus != 3 {
				if pct, ok := minimaxPct(x.CurrentIntervalUsedPercent, x.CurrentIntervalStatus); ok {
					w := llm.QuotaWindow{Minutes: llm.MinutesFiveHour, UsedPercent: pct}
					if x.EndTime > 0 {
						if x.EndTime > 1e12 {
							w.ResetAt = x.EndTime / 1000
						} else {
							w.ResetAt = x.EndTime
						}
					}
					ws = append(ws, w)
				}
			}
			if x.CurrentWeeklyStatus != 3 {
				if pct, ok := minimaxPct(x.CurrentWeeklyUsedPercent, x.CurrentWeeklyStatus); ok {
					w := llm.QuotaWindow{Minutes: llm.MinutesWeek, UsedPercent: pct}
					if x.WeeklyEndTime > 0 {
						if x.WeeklyEndTime > 1e12 {
							w.ResetAt = x.WeeklyEndTime / 1000
						} else {
							w.ResetAt = x.WeeklyEndTime
						}
					}
					ws = append(ws, w)
				}
			}
			if len(ws) == 0 {
				return llm.QuotaReading{}, fmt.Errorf("MiniMax 回复里没有可显示的额度窗口（可能两个窗口都不限量或字段缺失）")
			}
			reading := llm.QuotaReading{Windows: ws}
			if t.Credential.OAuthRefreshToken != "" {
				site, ok := minimaxSiteOf(t.BaseURL)
				if !ok {
					return llm.QuotaReading{}, fmt.Errorf("地址不是 MiniMax 入口")
				}
				now := t.Now
				if now.IsZero() {
					now = time.Now()
				}
				plan, until, updated, merr := minimaxMembership(ctx, client, site, t.Credential, now)
				if merr != nil {
					// 套餐接口失败不影响 API Key 查到的额度窗口；套餐名置空、到期时刻当未知（保留库里已有的），刷新后的 OAuth 凭据照常写回。
					return llm.QuotaReading{Windows: ws, Credential: updated}, nil
				}
				reading.Plan, reading.PlanKnown, reading.SubscriptionUntil, reading.SubscriptionUntilKnown, reading.Credential = plan, true, until, true, updated
			}
			return reading, nil
		}
	}
	return llm.QuotaReading{}, fmt.Errorf("MiniMax 额度回复里没有 general 的额度窗口：%s", minimaxSnippet(raw))
}

func minimaxPct(s string, status int) (float64, bool) {
	if status == 2 {
		return 100, true
	}
	s = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(s), "%"))
	if s == "" {
		return 0, false
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(f) {
		return 0, false
	}
	if f < 0 {
		f = 0
	}
	if f > 100 {
		f = 100
	}
	return f, true
}

func minimaxSnippet(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 160 {
		s = s[:160]
	}
	return s
}
