package anthropic_test

import (
	"net/http"
	"strings"
	"testing"
)

// 测试不准连外网：本包只导入 SDK，测试程序经 sdk/convert 链接了保护（sdk/netguard）。连 example.com 要在拨号前被拒。
func TestNoOutsideNetwork(t *testing.T) {
	for _, c := range []*http.Client{http.DefaultClient, {Transport: &http.Transport{}}} {
		res, err := c.Get("https://example.com/")
		if err == nil {
			_ = res.Body.Close()
		}
		if err == nil || !strings.Contains(err.Error(), "测试不准") {
			t.Fatalf("连 example.com 没被拦：%v", err)
		}
	}
}
