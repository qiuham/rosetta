package cred

import "testing"

func TestErrorCode(t *testing.T) {
	cases := map[string]string{
		`{"error":"invalid_grant","error_description":"Refresh token reused"}`: "invalid_grant: Refresh token reused",
		`{"error":{"code":"refresh_token_reused","message":"m"}}`:              "refresh_token_reused: m",
		`not json`: "没有错误码",
		`{}`:       "没有错误码",
	}
	for in, want := range cases {
		if got := ErrorCode([]byte(in)); got != want {
			t.Errorf("%s → %q，要 %q", in, got, want)
		}
	}
}
