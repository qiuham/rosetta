package cred

import (
	"strings"
	"testing"
)

// TestParse：OAuth 令牌和 api key 两种写法；api key 存进 AccessToken；错误不带令牌原文。
func TestParse(t *testing.T) {
	c, auth, err := Parse([]byte(`{"api_key":"sk-test-1"}`))
	if err != nil || auth != AuthAPIKey || c != (Stored{AccessToken: "sk-test-1", State: StateOK}) {
		t.Fatalf("api key：%v %v", auth, err)
	}
	c, auth, err = Parse([]byte(`{"api_key":"sk-test-1","query_access_key_id":"ak1","query_secret_access_key":"sk1"}`))
	if err != nil || auth != AuthAPIKey || c.AccessToken != "sk-test-1" || c.QueryAccessKeyID != "ak1" || c.QuerySecretAccessKey != "sk1" {
		t.Fatalf("api key 带查询凭据：%v %v %+v", auth, err, c)
	}
	c, auth, err = Parse([]byte(`{"access_token":"a","refresh_token":"r"}`))
	if err != nil || auth != AuthOAuth || c.AccessToken != "a" || c.RefreshToken != "r" {
		t.Fatalf("oauth：%v %v", auth, err)
	}
	// 导入已有 Claude Code 号：device_id 写 .claude.json 的 userID，account_id 写 oauthAccount.accountUuid
	c, _, err = Parse([]byte(`{"access_token":"a","refresh_token":"r","device_id":"d1","account_id":"u1"}`))
	if err != nil || c.DeviceID != "d1" || c.AccountID != "u1" {
		t.Fatalf("导入号的身份：%v", err)
	}
	for in, want := range map[string]string{
		`{"api_key":"sk-secret","refresh_token":"r"}`:         "写了 api_key 就不能再写别的字段",
		`{"api_key":"sk-secret\nx"}`:                          "api_key 里不能有换行",
		`{"access_token":"a"}`:                                "缺 refresh_token（api key 号写",
		`{"api_key":1}`:                                       "api_key 类型不对",
		`{"api_key":"sk-secret","query_access_key_id":"ak1"}`: "查询 AccessKey ID 和查询密钥要一起写",
		`{"access_token":"a","refresh_token":"r","query_access_key_id":"ak1","query_secret_access_key":"sk1"}`: "查询凭据只能和 api_key 一起写",
	} {
		_, _, err := Parse([]byte(in))
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "secret") {
			t.Errorf("%s：%v", in, err)
		}
	}
}
