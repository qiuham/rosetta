package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"text/tabwriter"

	"rosetta/app"
	"rosetta/catalog"
)

// keyEnv 是 rosetta sync 读客户端 key 的环境变量。
const keyEnv = "ROSETTA_KEY"

// syncCmd 让正在跑的 rosetta 马上给每个号拉一次模型清单（POST /sync），打印结果。
// 令牌只在服务进程里用：这个命令不读凭据文件。
func syncCmd(args []string) error {
	if len(args) != 1 {
		return errUsage
	}
	cfg, err := app.LoadConfig(args[0])
	if err != nil {
		return err
	}
	listen := cfg.Listen
	if listen == "" {
		return errors.New("rosetta.yaml 没写 listen")
	}
	key := os.Getenv(keyEnv)
	if key == "" {
		return fmt.Errorf("先把客户端 key 写进环境变量 %s", keyEnv)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+dialAddr(listen)+"/sync", nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-Api-Key", key)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("连不上 rosetta（%s），先 rosetta serve：%w", listen, err)
	}
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		return err
	}
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("POST /sync 回 %d：%s", res.StatusCode, b)
	}
	var body struct {
		Plugins []catalog.Report `json:"plugins"`
	}
	if err := json.Unmarshal(b, &body); err != nil {
		return fmt.Errorf("POST /sync 的回复读不懂：%w", err)
	}
	names, err := app.PluginNames(cfg)
	if err != nil {
		return err
	}
	printReports(os.Stdout, body.Plugins, names)
	return nil
}

// dialAddr 把监听地址换成能连的地址：主机名为空或是“全部网卡”时连本机。
// 例子：:8080 → 127.0.0.1:8080，[::]:8080 → [::1]:8080。
func dialAddr(listen string) string {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return listen
	}
	switch host {
	case "", "0.0.0.0":
		host = "127.0.0.1"
	case "::":
		host = "::1"
	}
	return net.JoinHostPort(host, port)
}

// printReports 打印每个插件、每个号的模型清单。names 是插件编号 → 名称。
func printReports(w io.Writer, reps []catalog.Report, names map[string]string) {
	if len(reps) == 0 {
		_, _ = fmt.Fprintln(w, "没有能同步的插件")
		return
	}
	for _, r := range reps {
		_, _ = fmt.Fprintf(w, "插件 %s：可用模型共 %d 个\n", cmp.Or(names[r.Plugin], r.Plugin), r.Models)
		for _, a := range r.Accounts {
			_, _ = fmt.Fprintf(w, "  账号 %s：%d 个模型", a.Account, a.Count)
			if a.FetchedAt != "" {
				_, _ = fmt.Fprintf(w, "，拉于 %s（北京时间）", a.FetchedAt)
			}
			_, _ = fmt.Fprintln(w)
			if a.Error != "" {
				_, _ = fmt.Fprintf(w, "    这次拉取出错（清单是上次的）：%s\n", a.Error)
			}
			if len(a.Models) == 0 {
				continue
			}
			tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
			_, _ = fmt.Fprintln(tw, "    模型\tvisibility\tpriority\t最低版本")
			for _, m := range a.Models {
				_, _ = fmt.Fprintf(tw, "    %s\t%s\t%d\t%s\n", m.Slug, m.Visibility, m.Priority, m.MinVersion)
			}
			_ = tw.Flush()
		}
	}
}
