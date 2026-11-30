// rosetta 命令行：
//
//	rosetta serve <配置目录>
//	    起网关：监听 rosetta.yaml 的 listen 地址，配置目录热加载。Ctrl+C 退出。
//
//	rosetta sync <配置目录>
//	    让正在跑的 rosetta 马上给每个号拉一次模型清单（调 POST /sync），打印每个号的模型清单。
//	    从配置读 listen；客户端 key 从环境变量 ROSETTA_KEY 读。
//
//	rosetta official check（名字暂定）
//	    查官方客户端（Claude Code、Codex、agy）的最新版和本机装的版本，和 rosetta 照的版本比。只报告，不改东西；
//	    不要配置目录，不带任何号的令牌。
//
//	rosetta check <配置目录>
//	    查配置（rosetta.yaml 和每个插件的插件设置）和数据库里每个账号的凭据，不发请求。
//
//	rosetta plugin new <名字> | rosetta plugin pack <目录>（名字暂定）
//	    插件开发：生成插件骨架、打成能上传的 zip（docs/plugin-dev.md）。

package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"rosetta/app"
	"rosetta/buildinfo"
	"rosetta/config"
	"rosetta/core/master"
)

func main() {
	err := dispatch(os.Args[1:])
	if errors.Is(err, errUsage) {
		usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "rosetta:", err)
		os.Exit(1)
	}
}

// dispatch 按第一个参数找子命令。
func dispatch(args []string) error {
	if len(args) == 0 {
		return errUsage
	}
	rest := args[1:]
	switch args[0] {
	case "serve":
		if len(rest) != 1 {
			return errUsage
		}
		return serve(rest[0])
	case "sync":
		return syncCmd(rest)
	case "check":
		return check(rest)
	case "official":
		return officialCmd(rest)
	case "account":
		return accountCmd(rest)
	case "migrate":
		if len(rest) != 1 {
			return errUsage
		}
		return app.Migrate(rest[0], os.Stdout)
	case "key":
		return keyCmd(rest)
	case "user":
		return userCmd(rest)
	case "plugin":
		return pluginCmd(rest)
	case "version":
		fmt.Println("rosetta", buildinfo.Version())
		return nil
	}
	return errUsage
}

var errUsage = errors.New("用法不对")

func usage() {
	fmt.Fprintln(os.Stderr, `用法：
  rosetta version                  （打印版本号，例 rosetta v0.1.0；自己编的是 dev）
  rosetta serve <配置目录>
  rosetta sync <配置目录>          （客户端 key 放在环境变量 ROSETTA_KEY）
  rosetta check <配置目录>          （查配置和每个账号的凭据，不发请求）
  rosetta official check [--save <配置目录>]
                                   （查官方客户端的最新版、本机装的版本，和 rosetta 照的比；--save 存给管理网页看）
  rosetta migrate <配置目录>       （旧配置写了 upstreams 时：给数据库里的号写上插件名，打出新的 plugin_settings 段）
  rosetta account add <配置目录> <名字> --plugin <插件> --credentials <JSON 文件或 -> [--header 名字=值 ...]
                                   [--note 备注] [--proxy 代理] [--base-url 地址] [--format claude|responses|chat]
                                   [--platform 平台（插件适用几个平台时要写，例 deepseek）] [--priority 数] [--options 号的设置文件（YAML 或 JSON）]
  rosetta account list <配置目录>
  rosetta account del <配置目录> <名字>
  rosetta account set <配置目录> <名字> [--enabled true|false] [--max-concurrency <数>] [号的设置，同 add]
                                   （启用时一起撤冷却；并发上限 0 表示用 limits.max_concurrency；插件、认证方式不能改）
  rosetta user add <配置目录> <名字> [--admin] [--note 说明]   （--admin 要输两次密码，能登录管理网页）
  rosetta user set <配置目录> <名字> [--admin true|false] [--enabled true|false] [--note 说明]
  rosetta user passwd <配置目录> <名字>
  rosetta user list <配置目录>
  rosetta user del <配置目录> <名字>
  rosetta key add <配置目录> <名字> --user <用户> [--key -]   （不写 --key 时生成 key，只打印这一次；--key - 从标准输入读自己的 key）
  rosetta key set <配置目录> <名字> --user <用户>
  rosetta key list <配置目录>
  rosetta key del <配置目录> <名字>
  rosetta plugin new <名字> [--kind upstream|client] [--dir 目录] [--sdk SDK 目录]   （生成插件骨架，默认上游插件，client 是客户端插件；SDK 目录不写时从当前目录往上找，或读环境变量 ROSETTA_SDK）
  rosetta plugin pack <插件目录> [-o 输出的 zip]           （打成能上传的 zip：去掉 go.mod、go.sum、dev/，照上传的规矩查）`)
}

// serve 起网关，收到 Ctrl+C 或 SIGTERM 时退出。
// rosetta serve 是主进程（master）：持有监听的套接字，起同一个程序当工作进程接请求（见 docs/compile.md）；
// 工作进程（环境变量里有主进程给的套接字）跑 app.Serve。
func serve(dir string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// 带 pid：主进程、新旧工作进程写同一份日志，靠它分开。
	log := slog.New(slog.NewTextHandler(os.Stderr, nil)).With("pid", os.Getpid())
	if master.IsWorker() {
		return app.Serve(ctx, dir, log.With("role", "worker"))
	}
	log.Info("rosetta 启动", "version", buildinfo.Version())
	listen, err := master.Listen(dir, config.DefaultListen)
	if err != nil {
		return err
	}
	return master.Run(ctx, master.Options{Listen: listen, Args: os.Args[1:], Log: log.With("role", "master")})
}

// check 查配置目录（rosetta.yaml 和每个插件的插件设置）和数据库里每个号的设置、凭据，打印结果。不发请求。
func check(args []string) error {
	if len(args) != 1 {
		return errUsage
	}
	cfg, err := app.LoadConfig(args[0])
	if err != nil {
		return err
	}
	fmt.Printf("配置 %s：通过（写了插件设置的插件 %d 个）\n", args[0], len(cfg.Settings))
	if cfg.Database == "" {
		fmt.Println("没写 database，不查凭据")
		return nil
	}
	if errs := app.CheckCredentials(cfg); len(errs) > 0 {
		fmt.Println("凭据查不过：")
		for _, e := range errs {
			fmt.Println("  " + e.Error())
		}
		return fmt.Errorf("%d 个账号的凭据不能用", len(errs))
	}
	return nil
}
