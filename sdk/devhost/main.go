package devhost

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"rosetta/sdk/cred"
	"rosetta/sdk/llm/reg"
)

// Main 是转换器 dev/main.go 调的入口：读命令行参数，起调试宿主，Ctrl+C 退出。convs 是转换器登记的转换器（reg.OfUpstream(…)），
// 几个时用 -conv 选。例（转换器目录里）：
//
//	go run ./dev                                   # 监听 127.0.0.1:8790，凭据 dev/cred.json，选项 dev/options.yaml
//	go run ./dev -base-url http://127.0.0.1:9000   # 换上游地址（例：本机的假上游）
//
// 然后让客户端连它：ANTHROPIC_BASE_URL=http://127.0.0.1:8790 claude；Codex 在 config.toml 里把 base_url 写成 http://127.0.0.1:8790/v1。
func Main(convs ...reg.UpstreamConv) {
	if err := run(context.Background(), os.Args[1:], convs); err != nil {
		fmt.Fprintln(os.Stderr, "devhost:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, convs []reg.UpstreamConv) error {
	fl := flag.NewFlagSet("dev", flag.ContinueOnError)
	listen := fl.String("listen", "127.0.0.1:8790", "监听地址")
	credPath := fl.String("cred", "dev/cred.json", "号的凭据 JSON（同 rosetta account add --credentials 的格式）")
	optPath := fl.String("options", "dev/options.yaml", "叠在转换器默认值上的选项（YAML）；文件不在时用转换器默认")
	resDir := fl.String("resources", "dev", "选项要的资源文件所在目录")
	baseURL := fl.String("base-url", "", "上游地址；不写用转换器的默认地址")
	name := fl.String("conv", "", "转换器名（转换器登记了几个时要写）")
	if err := fl.Parse(args); err != nil {
		return err
	}
	conv, err := pick(convs, *name)
	if err != nil {
		return err
	}
	b, err := os.ReadFile(*credPath)
	if err != nil {
		return fmt.Errorf("读凭据：%w", err)
	}
	stored, auth, err := cred.Parse(b)
	if err != nil {
		return fmt.Errorf("凭据文件 %s：%w", *credPath, err)
	}
	opts, err := os.ReadFile(*optPath)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("读选项：%w", err)
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	h, err := New(Config{Conv: conv, Options: opts, ResourceDir: *resDir, Stored: stored, Auth: auth, BaseURL: *baseURL, Log: log})
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	log.Info("调试宿主起来了", "listen", "http://"+ln.Addr().String(), "conv", conv.Name, "upstream", h.c.BaseURL,
		"paths", strings.Join([]string{PathMessages, PathCount, PathResponses, PathChat}, "，"))
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// pick 按名字选转换器；只有一个时不用写名字。
func pick(convs []reg.UpstreamConv, name string) (reg.UpstreamConv, error) {
	var names []string
	for _, c := range convs {
		if c.Name == name || (name == "" && len(convs) == 1) {
			return c, nil
		}
		names = append(names, c.Name)
	}
	if len(convs) == 0 {
		return reg.UpstreamConv{}, errors.New("没给转换器：dev/main.go 写 devhost.Main(reg.OfUpstream(转换器包.登记变量))")
	}
	return reg.UpstreamConv{}, fmt.Errorf("用 -conv 选一个转换器：%s", strings.Join(names, "、"))
}
