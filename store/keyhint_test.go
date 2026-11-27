package store

import "testing"

// KeyHint：长密钥露前 3 位和末 4 位；短于 12 个字符的不给提示。
func TestKeyHint(t *testing.T) {
	for key, want := range map[string]string{
		"sk-0123456789abcdef": "sk-…cdef",
		"sk-12345678":         "",
		"":                    "",
		"abcdefghijkl":        "abc…ijkl",
	} {
		if got := KeyHint(key); got != want {
			t.Errorf("KeyHint(%q) = %q，要 %q", key, got, want)
		}
	}
}
