package netguard

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

var outside = []string{"https://example.com/", "http://93.184.215.14/", "https://upstream.invalid/v1", "http://[2606:4700::1]:8080/"}

// 测试程序里保护自动打开，环境变量也设上（子进程跟着打开）。
func TestOnInTests(t *testing.T) {
	if !On() || os.Getenv(Env) != "1" {
		t.Fatalf("测试程序里保护没打开：on=%v env=%q", On(), os.Getenv(Env))
	}
}

// 标准库默认客户端、NewTransport、Dial：外网的名字、IP、.invalid 在拨号前被拒，不解析、不出网。
func TestOutsideRefused(t *testing.T) {
	ctx := context.Background()
	clients := map[string]*http.Client{"DefaultClient": http.DefaultClient, "零值 Client": {}, "NewTransport": {Transport: NewTransport()}}
	for _, u := range outside {
		for name, c := range clients {
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
			if _, err := c.Do(req); err == nil || !strings.Contains(err.Error(), "测试不准连外网") {
				t.Errorf("%s %s：没被拦：%v", name, u, err)
			}
		}
	}
	if _, err := Dial(ctx, "tcp", "example.com:443"); err == nil || !strings.Contains(err.Error(), "测试不准连外网") {
		t.Errorf("Dial 没被拦：%v", err)
	}
}

// 反例：自己新建的 Transport、net.Dialer（不经 Dial、不克隆默认）拿外网域名拨号，解析这一步就被拒。
func TestBareDialerRefused(t *testing.T) {
	_, err := (&http.Client{Transport: &http.Transport{}}).Get("https://example.com/")
	if err == nil || !strings.Contains(err.Error(), "测试不准查外网域名") {
		t.Errorf("新建的 Transport 没被拦：%v", err)
	}
	if _, err = net.Dial("tcp", "example.com:80"); err == nil || !strings.Contains(err.Error(), "测试不准查外网域名") {
		t.Errorf("net.Dial 没被拦：%v", err)
	}
	if _, err = net.LookupHost("api.anthropic.com"); err == nil {
		t.Error("解析外网域名没被拦")
	}
}

// 本机照常连：127.0.0.1、localhost（/etc/hosts 里查，不连 DNS 服务器），新建的 Transport 也行。
func TestLoopbackAllowed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	for _, u := range []string{srv.URL, strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)} {
		for _, c := range []*http.Client{http.DefaultClient, {Transport: NewTransport()}, {Transport: &http.Transport{}}} {
			res, err := c.Get(u)
			if err != nil {
				t.Fatalf("%s：本机被拦：%v", u, err)
			}
			_ = res.Body.Close()
		}
	}
}

// 正常运行的程序（不是测试程序、环境变量没设）不拦；设了环境变量就拦。
func TestOffInProduction(t *testing.T) {
	if testing.Short() {
		t.Skip("要编译一个程序")
	}
	bin := filepath.Join(t.TempDir(), "probe")
	if out, err := exec.Command("go", "build", "-o", bin, "./testdata/probe").CombinedOutput(); err != nil {
		t.Fatalf("编译 probe：%v\n%s", err, out)
	}
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, Env+"=") {
			env = append(env, kv)
		}
	}
	for _, c := range []struct {
		env  []string
		want string
	}{{env, "on=false proxy=true resolver=false"}, {append(env, Env+"=1"), "on=true proxy=false resolver=true"}} {
		cmd := exec.Command(bin)
		cmd.Env = c.env
		out, err := cmd.Output()
		if err != nil || strings.TrimSpace(string(out)) != c.want {
			t.Errorf("probe 输出 %q（%v），要 %q", out, err, c.want)
		}
	}
}
