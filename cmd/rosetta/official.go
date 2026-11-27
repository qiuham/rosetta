package main

import (
	"context"
	"net/http"
	"os"
	"os/signal"
	"time"

	"rosetta/app"
	"rosetta/config"
	"rosetta/official"
)

// officialTimeout 是查一家发布渠道的上限。
const officialTimeout = 30 * time.Second

// officialCmd 是 rosetta official check（名字暂定）：查官方客户端的最新版、本机装的版本，和 rosetta 照的版本比，打印表。
// 只访问公开发布渠道，不带任何号的令牌；不要服务在跑。去哪查照 official.Defaults；
// 写了 --save <配置目录> 时照那个目录 rosetta.yaml 的 client_updates（没写用 Defaults），另把结果存进
// <配置目录>/.official-check.json（official.Save）：管理网页的插件卡片读它显示“最新 x.y.z”，和网页上点“检查更新”是同一套。
func officialCmd(args []string) error {
	save := ""
	switch {
	case len(args) == 1 && args[0] == "check":
	case len(args) == 3 && args[0] == "check" && args[1] == "--save":
		save = args[2]
	default:
		return errUsage
	}
	sources := official.Defaults
	if save != "" {
		var err error
		if sources, err = config.ReadUpdateSources(save); err != nil {
			return err
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	rows := official.Check(ctx, sources, official.Deps{
		HTTP:  &http.Client{Timeout: officialTimeout},
		Ours:  app.ClientVersion,
		Local: official.LocalVersion,
	})
	official.Print(os.Stdout, rows)
	if save == "" {
		return nil
	}
	return official.Save(save, rows, time.Now())
}
