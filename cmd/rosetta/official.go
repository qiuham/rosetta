package main

import (
	"context"
	"net/http"
	"os"
	"os/signal"
	"time"

	"rosetta/app"
	"rosetta/official"
)

// officialTimeout 是查一家发布渠道的上限。
const officialTimeout = 30 * time.Second

// officialCmd 是 rosetta official check（名字暂定）：查官方客户端的最新版、本机装的版本，和 rosetta 照的版本比，打印表。
// 只访问公开发布渠道，不带任何号的令牌；不要配置目录，不要服务在跑。去哪查照 official.Defaults。
func officialCmd(args []string) error {
	if len(args) != 1 || args[0] != "check" {
		return errUsage
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	rows := official.Check(ctx, official.Defaults, official.Deps{
		HTTP:  &http.Client{Timeout: officialTimeout},
		Ours:  app.ClientVersion,
		Local: official.LocalVersion,
	})
	official.Print(os.Stdout, rows)
	return nil
}
