package llm

import "fmt"

// Billing 是账号的计费方式（业务概念，不是认证方式）：订阅套餐或按量计费。
type Billing string

const (
	BillingSubscription Billing = "subscription" // 订阅套餐：周期额度（Credits、请求数等）
	BillingMetered      Billing = "metered"      // 按量计费：按 token / 请求扣费或余额
)

// CheckBilling 查计费方式写法。
func CheckBilling(b Billing) error {
	switch b {
	case BillingSubscription, BillingMetered:
		return nil
	}
	return fmt.Errorf("计费方式 %q 不认识，只能是 subscription 或 metered", b)
}
