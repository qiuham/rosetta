package core

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// 测试只连本机（sdk/netguard）：核心的拨号路径（连接池客户端、带档案的连接、WebSocket）连外网的名字、外网 IP、.invalid
// 在拨号前被拒（不解析、不出网），本机照常连。
func TestLoopbackOnly(t *testing.T) {
	ctx := context.Background()
	for _, u := range []string{"https://example.com/", "http://93.184.215.14/", "https://upstream.invalid/v1", "http://[2606:4700::1]:8080/"} {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		_, err := http.DefaultClient.Do(req)
		if err == nil || !strings.Contains(err.Error(), "测试不准连外网") {
			t.Errorf("%s：没被拦：%v", u, err)
		}
		// 没给客户端时的连接池客户端。
		req, _ = http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if _, err = defaultClient(Endpoint{}).Do(req); err == nil || !strings.Contains(err.Error(), "测试不准连外网") {
			t.Errorf("%s：defaultClient 没被拦：%v", u, err)
		}
		// 带档案、WebSocket 走的拨号：客户端没给拨号函数时的默认、新建的 Transport 没设拨号函数时。
		tg, _ := parseTarget(u)
		for _, c := range []*http.Client{nil, {Transport: &http.Transport{}}} {
			if _, err := dialerOf(c).connect(ctx, tg); err == nil || !strings.Contains(err.Error(), "测试不准连外网") {
				t.Errorf("%s：核心拨号没被拦：%v", u, err)
			}
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	for _, u := range []string{srv.URL, strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)} {
		res, err := http.Get(u)
		if err != nil {
			t.Fatalf("%s：本机被拦：%v", u, err)
		}
		_ = res.Body.Close()
	}
}
