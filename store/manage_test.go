package store

import (
	"strings"
	"testing"
)

// TestCheckCustomKey：自己输入的 key 照 sub2api ValidateCustomKey——至少 16 个字符，只能有字母、数字、_ -；错误不带原文。
func TestCheckCustomKey(t *testing.T) {
	for key, want := range map[string]string{
		"abcdefghij_-0123":      "",
		"rk-AbCdEfGhIjKlMnOpQr": "",
		"abcdefghij_-012":       "至少 16 个字符",
		"":                      "至少 16 个字符",
		"abcdefghij 0123456":    "只能包含",
		"abcdefghij.0123456":    "只能包含",
		"abcdefghij/0123456":    "只能包含",
		"ａｂｃｄｅｆｇｈｉｊ":            "只能包含", // 全角字母：30 个字节
	} {
		err := CheckCustomKey(key)
		if (want == "") != (err == nil) || (err != nil && (!strings.Contains(err.Error(), want) || (key != "" && strings.Contains(err.Error(), key)))) {
			t.Errorf("%q：%v，要“%s”", key, err, want)
		}
	}
}
