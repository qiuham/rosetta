package llm

import (
	"context"
	"net/http"
	"strconv"
	"time"
)

// 订阅套餐 API key 号的额度查询（产品能力，由平台适配器实现）。
// 业务层只负责调度、HTTP client、去重、落库；地址、鉴权、解析和供应商差异都在平台包里。

const (
	MinutesFiveHour = 300
	MinutesWeek     = 10080
	MinutesMonth    = 43200 // 月度窗口的语义占位；实际重置时间以上游 reset_at 为准
)

// QuotaCredential 是账号额外配置的额度查询凭据（与推理 key 分开；目前只有阿里云的 AccessKey）。
type QuotaCredential struct {
	AccessKeyID     string
	SecretAccessKey string
	// Configured 表示调用方只知道“配了查询凭据”但没把值读出来（算页面显示能力时用，QuotaSupport 用它就够，不查库）。
	Configured bool
}

// QuotaTarget 是查询一个号的额度时平台适配器能看到的输入。
type QuotaTarget struct {
	BaseURL    string // 号的生效地址
	Preset     string // 号选的产品预设（可空）
	APIKey     string // 推理用的 api key；不走核心的额度查询直接拿它
	Credential QuotaCredential
	Now        time.Time
}

// QuotaSupport 报告这个号的产品入口是否支持额度查询、所需凭据是否配齐。
type QuotaSupport struct {
	Supported bool   // 平台/入口本身支持查额度
	Ready     bool   // 需要的查询凭据已配置（或不需要额外凭据）
	Missing   string // Ready 为假时给人看缺什么，例“阿里云 AccessKey ID 和 SecretAccessKey”
}

// QuotaReading 是一次成功查询得到的窗口和可选套餐名。
type QuotaReading struct {
	Windows []QuotaWindow
	Plan    string
}

// QuotaSource 是平台适配器实现的可选能力：查询订阅 API key 号的套餐额度。
type QuotaSource interface {
	QuotaSupport(t QuotaTarget) QuotaSupport
	FetchQuota(ctx context.Context, client *http.Client, t QuotaTarget) (QuotaReading, error)
}

// QuotaWindowKind 是额度窗口的语义类型，给 API 和网页展示用，不靠 43200 之类的分钟数猜。
func QuotaWindowKind(minutes int) string {
	switch minutes {
	case MinutesFiveHour:
		return "5h"
	case MinutesWeek:
		return "7d"
	case MinutesMonth:
		return "month"
	case 0:
		return ""
	}
	return strconv.Itoa(minutes) + "m"
}
