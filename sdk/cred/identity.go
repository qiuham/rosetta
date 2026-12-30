package cred

import (
	"errors"
	"strings"
)

// ErrOtherAccount 是重新登录登进去的不是原账号：不修改原号的凭据。
var ErrOtherAccount = errors.New("登录的不是原账号，未修改")

// identity 是用来认号的几项：邮箱（不分大小写）、上游的账号编号、组织。
func identity(c Stored) [3]string {
	return [3]string{strings.ToLower(strings.TrimSpace(c.Email)), c.AccountID, c.OrganizationUUID}
}

// Conflict 报告重新登录换到的凭据是不是别的号：原号知道的每一项（邮箱、账号编号、组织），新凭据都要知道而且一样；
// 新凭据缺了原号知道的项也算别的号（照 CPA 的 recovery target 检查：target 有 Email/AccountID/OrganizationID 时，
// 新凭据缺这个字段一律拒绝，免得邮箱取不到时静默覆盖成别的号）。
func Conflict(cur, next Stored) bool {
	x, y := identity(cur), identity(next)
	for i := range x {
		if x[i] != "" && x[i] != y[i] {
			return true
		}
	}
	return false
}

// SameAccount 报告两份凭据是不是同一个号：邮箱都知道而且相同，别的项不冲突（两边都知道时不一样才算）。
// 例：同一个邮箱在两个 Claude 组织里是两个号（组织不同）；Codex 同一个邮箱的个人号和 team 号是两个号（账号编号不同）。
func SameAccount(a, b Stored) bool {
	x, y := identity(a), identity(b)
	if x[0] == "" || x[0] != y[0] {
		return false
	}
	for i := range x {
		if x[i] != "" && y[i] != "" && x[i] != y[i] {
			return false
		}
	}
	return true
}
