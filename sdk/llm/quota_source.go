package llm

import (
	"context"
	"errors"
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

// QuotaCredential 是账号额外授权的额度查询凭据（与推理 key 分开；百炼用阿里云 OAuth，MiniMax 用设备码 OAuth 查套餐）。
type QuotaCredential struct {
	OAuthRefreshToken string
	OAuthAccessToken  string
	OAuthExpiresAt    time.Time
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
	Missing   string // Ready 为假时给人看缺什么，例“阿里云 OAuth 授权”
	// UsageFromQuotaOAuth / PlanFromQuotaOAuth 表示额度窗口 / 套餐到期来自额度查询 OAuth。
	UsageFromQuotaOAuth bool
	PlanFromQuotaOAuth  bool
}

// QuotaReading 是一次成功查询得到的窗口和可选套餐名。
type QuotaReading struct {
	Windows []QuotaWindow
	Plan    string
	// PlanKnown 表示这次查询明确拿到套餐信息（即使名为空也覆盖旧套餐名）；为假时保留库里已有套餐名。
	PlanKnown bool
	// SubscriptionUntil 是上游给出的订阅到期时刻；零值表示不知道。
	SubscriptionUntil time.Time
	// SubscriptionUntilKnown 表示这次查询明确拿到了订阅到期信息（即使 SubscriptionUntil 为零也要清掉旧值）；
	// 为假时（例可选接口失败）不动库里已有的订阅到期时刻。
	SubscriptionUntilKnown bool
	// Credential 是适配器刷新过的查询凭据（例 OAuth access token），调用方要写回存储；nil 表示没变。
	Credential *QuotaCredential
}

// QuotaSource 是平台适配器实现的可选能力：查询订阅 API key 号的套餐额度。
type QuotaSource interface {
	QuotaSupport(t QuotaTarget) QuotaSupport
	FetchQuota(ctx context.Context, client *http.Client, t QuotaTarget) (QuotaReading, error)
}

// QuotaOAuthSource 是支持用浏览器 OAuth 授权查询凭据的额度源（目前是阿里云百炼 Token Plan）。
type QuotaOAuthSource interface {
	// OAuthAuthorizeURL 返回这次授权的地址（带上 state、PKCE challenge 和回调地址）；ok 为假表示这个入口不支持。
	OAuthAuthorizeURL(t QuotaTarget, state, challenge, redirectURI string) (string, bool)
	// ExchangeOAuthCode 用回调里的 code 换查询凭据（OAuth refresh/access token）。
	ExchangeOAuthCode(ctx context.Context, client *http.Client, t QuotaTarget, code, verifier, redirectURI string) (QuotaCredential, error)
}

// QuotaDeviceAuth 是设备码 OAuth 授权（RFC 8628）开始后给用户看的东西和待轮询的不透明状态。
type QuotaDeviceAuth struct {
	URL       string    // 用户要打开的授权地址
	UserCode  string    // 用户码（授权页没预填时给用户看）
	Pending   string    // 不透明字符串，调用方原样保存，轮询时传回
	ExpiresAt time.Time // 上游设备码的过期时刻；零值表示用默认期限
}

// 设备码 OAuth 的两个终态错误（授权被拒绝、授权已过期/状态失效）；管理接口据此消费待授权的状态，不再回写。
var (
	ErrQuotaOAuthDenied  = errors.New("授权被拒绝")
	ErrQuotaOAuthExpired = errors.New("授权已过期，请重新开始")
)

// QuotaDeviceOAuthSource 是支持设备码 OAuth 授权查询凭据的额度源（目前是 MiniMax Token Plan）。
type QuotaDeviceOAuthSource interface {
	// DeviceOAuthStart 向 OAuth 服务申请设备码和用户码（PKCE challenge 由调用方生成）。
	DeviceOAuthStart(ctx context.Context, client *http.Client, t QuotaTarget, challenge string) (QuotaDeviceAuth, error)
	// DeviceOAuthPoll 轮询一次令牌端点；还没授权时 done=false；授权完成返回查询凭据。
	DeviceOAuthPoll(ctx context.Context, client *http.Client, t QuotaTarget, pending, verifier string) (cred QuotaCredential, done bool, err error)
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
