package account

import (
	"reflect"
	"testing"

	"rosetta/sdk/cred"
)

// View 抄出执行器要的几项，别的（插件、平台、代理、优先级、选项、世代、并发上限）不给执行器。
func TestView(t *testing.T) {
	a := Account{ID: "cx01", Plugin: "openai", Auth: AuthOAuth, Format: "responses", Platform: "p", BaseURL: "https://x",
		Proxy: "socks5://127.0.0.1:1080", Priority: 2, Options: "a: 1", Headers: map[string]string{"X-Up": "u"},
		Identity: map[string]string{"email": "e"}, Gen: 7, MaxConcurrency: 3}
	want := cred.Account{ID: "cx01", Auth: cred.AuthOAuth, Format: "responses", BaseURL: "https://x",
		Headers: map[string]string{"X-Up": "u"}, Identity: map[string]string{"email": "e"}}
	if got := a.View(); !reflect.DeepEqual(got, want) {
		t.Errorf("View：%+v，要 %+v", got, want)
	}
}
