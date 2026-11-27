package cred

import "testing"

// 顺序：① 身份档案 → ② 号的 headers，后盖前。都换 {version}；② 空串删掉。
func TestMergeOrder(t *testing.T) {
	profile := map[string]string{"User-Agent": "cli/{version}", "Originator": "cli", "Version": "{version}", "X-Profile": "p"}
	account := map[string]string{"X-Up": "acct/{version}", "X-Profile": "", "Version": ""}
	h := MergeHeaders(profile, account, "0.171.0")
	want := map[string]string{
		"User-Agent": "cli/0.171.0", // ①
		"Originator": "cli",
		"X-Up":       "acct/0.171.0", // ②
	}
	for k, v := range want {
		if got := h.Get(k); got != v {
			t.Errorf("%s = %q，要 %q", k, got, v)
		}
	}
	for _, gone := range []string{"Version", "X-Profile"} {
		if _, ok := h[gone]; ok {
			t.Errorf("%s 写了空串，应该删掉", gone)
		}
	}
}
