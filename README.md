<div align="center">

<img src="web/public/favicon.svg" alt="rosetta" width="96" />

# rosetta

把 Claude、Codex、Antigravity 的订阅号和 DeepSeek 等 API Key 汇成一个网关，给 Claude Code 等客户端用。

[![Go](https://img.shields.io/badge/Go-1.26-00ADD8.svg)](https://go.dev/)
[![Release](https://img.shields.io/github/v/release/qiuham/rosetta?sort=semver)](https://github.com/qiuham/rosetta/releases)
[![Docker](https://img.shields.io/badge/Docker-ghcr.io%2Fqiuham%2Frosetta-2496ED.svg)](https://github.com/qiuham/rosetta/pkgs/container/rosetta)

</div>

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/dashboard-dark.png">
  <img src="docs/images/dashboard-light.png" alt="仪表盘" />
</picture>

## 项目概述

rosetta 是一个大模型 API 网关。客户端发来请求，rosetta 挑一个号，把请求转成这个号的格式发出去，再把回复转回来。

和同类项目比，rosetta 有三处不同：

- **插件是 Go 源码。** 每个上游是一个插件，能在网页上传、更新、卸载。rosetta 在后台重新编译自己，编好后平滑换进程，正在跑的流不断。
- **每个值都能在网页上改。** 默认值照官方客户端（请求头、TLS 指纹、提示原文、版本号），改过的值能和官方对比。
- **只有一个程序和一个 SQLite 文件。** 不用 PostgreSQL、Redis。

## 核心功能

- **多号路由** - 按优先级分层，层内轮流；号出错自动冷却、换号重试（照 CPA）
- **登录加号** - 网页上 OAuth 登录 Claude、ChatGPT、Google 账号；API Key 号直接填
- **令牌刷新** - 过期前自动刷新；换进程时新旧进程不会互相覆盖令牌
- **格式转换** - 收 Claude Messages、OpenAI Responses、Chat Completions 三种格式，发成上游要的格式；工具调用、思考块都转
- **照官方客户端发请求** - 请求头、TLS 指纹、提示原文照 Claude Code、Codex、Antigravity 的官方版本；网页上能查官方有没有新版本
- **额度和用量** - 每个号的 5 小时、7 天额度条；请求记录、仪表盘、按平台和模型的可用性
- **用户和 API 密钥** - 给每个人发自己的密钥，按密钥、用户、号看用量
- **插件开发** - SDK 和插件骨架（`rosetta plugin new`），写好打成 zip 在网页上传

## 支持的平台

| 平台 | 插件 | 号怎么加 | 客户端写的模型名 |
|---|---|---|---|
| Anthropic | `anthropic` | 网页 OAuth 登录（Claude Pro、Max），或 API Key | `claude-*` |
| OpenAI | `openai` | 网页 OAuth 登录（ChatGPT 账号，用 Codex） | `gpt-*` |
| Antigravity | `google` | 网页 OAuth 登录（Google 账号） | `gemini-*` |
| DeepSeek | `deepseek` | API Key | `deepseek-*` |

Kimi、智谱、MiniMax、OpenRouter 的平台已经预置，还没有插件。要用就照 [插件开发](docs/plugin-dev.md) 写一个上传。

## 截图

| 账号 | 插件 |
|---|---|
| <picture><source media="(prefers-color-scheme: dark)" srcset="docs/images/accounts-dark.png"><img src="docs/images/accounts-light.png" alt="账号" /></picture> | <picture><source media="(prefers-color-scheme: dark)" srcset="docs/images/plugins-dark.png"><img src="docs/images/plugins-light.png" alt="插件" /></picture> |

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/requests-dark.png">
  <img src="docs/images/requests-light.png" alt="请求记录" />
</picture>

截图用的是网页的模拟模式，号和数据都是假的。

## 部署

### 方式一：一键部署（推荐）

服务器上装好 Docker 和 docker compose v2，在一个空目录里跑：

```sh
mkdir rosetta && cd rosetta
curl -fsSL https://raw.githubusercontent.com/qiuham/rosetta/main/deploy/docker-deploy.sh | bash
```

脚本下载 compose 文件和配置、拉镜像、起容器、建管理员，最后打印网页地址、升级命令和一段 Caddy 配置。

rosetta 只听 `127.0.0.1:3000`。对外开放用 Caddy 之类转发：

```
rosetta.example.com {
    reverse_proxy 127.0.0.1:3000 {
        flush_interval -1
    }
}
```

升级：

```sh
docker compose pull && docker compose up -d
```

### 方式二：手动 Docker Compose

下载两个文件、起容器、建管理员，见 [docs/docker.md](docs/docker.md)。

### 方式三：下载程序

在 [Releases](https://github.com/qiuham/rosetta/releases) 下载对应平台的程序包（Linux、macOS；Windows 不支持）。解开后用包里最小的例子配置：

```sh
./rosetta user add examples/minimal admin --admin   # 建管理员，输两次密码
./rosetta serve examples/minimal                    # 浏览器打开 http://127.0.0.1:3000/admin/
```

程序包里的程序不带 Go，不能在网页上装插件。要装插件，用 Docker 或从源码编译。

### 方式四：从源码编译

要 Go 1.26 和 Node.js 24：

```sh
git clone https://github.com/qiuham/rosetta.git && cd rosetta
scripts/build.sh                                # 先建管理网页，再 go build，编出 ./rosetta
./rosetta user add examples/minimal admin --admin
./rosetta serve examples/minimal
```

## 接入客户端

1. 打开管理网页 `/admin/`，用管理员登录。
2. 在“账号”页点“添加账号”：OAuth 号按提示登录，API Key 号直接填。
3. 在“API 密钥”页给自己建一个密钥，下面叫 `$KEY`。
4. 客户端指到 rosetta。

**Claude Code**（用 Claude 订阅号，模型名不用改）：

```sh
ANTHROPIC_BASE_URL=https://rosetta.example.com ANTHROPIC_API_KEY="$KEY" claude
```

**Claude Code 用别的平台的模型**：把三档默认模型换掉。例如用 Codex：

```sh
ANTHROPIC_BASE_URL=https://rosetta.example.com ANTHROPIC_API_KEY="$KEY" \
ANTHROPIC_DEFAULT_OPUS_MODEL=gpt-6.1-sol \
ANTHROPIC_DEFAULT_SONNET_MODEL=gpt-6.1-sol \
ANTHROPIC_DEFAULT_HAIKU_MODEL=gpt-6.1-mini \
claude
```

**Chat Completions 客户端**（例如 OpenAI SDK）：地址写 `https://rosetta.example.com/v1`，key 写 `$KEY`。

能用哪些模型名，看管理网页插件页里每个号的模型清单。

注意：Claude 订阅号和 Antigravity 号要官方客户端的提示原文。原文不进仓库，要自己录官方样本生成，放进配置目录的 `resources/`。做法见 [examples/all/README.md](examples/all/README.md) 第 3 步。

## 技术栈

| 部分 | 用的 |
|---|---|
| 后端 | Go 1.26，标准库 `net/http`，utls（TLS 指纹） |
| 数据库 | SQLite（`modernc.org/sqlite`，不用 cgo） |
| 管理网页 | React 19、Vite、shadcn/ui、Tailwind CSS 4、Recharts |
| 部署 | Docker 镜像（GitHub Actions 构建，放在 ghcr.io）、docker compose |

## 文档

| 文档 | 内容 |
|---|---|
| [docs/docker.md](docs/docker.md) | Docker 部署、升级、发版本 |
| [examples/all/README.md](examples/all/README.md) | 完整的例子配置：4 个插件、加号、接客户端 |
| [docs/plugin-dev.md](docs/plugin-dev.md) | 写插件 |
| [docs/sdk.md](docs/sdk.md) | 插件 SDK |
| [docs/compile.md](docs/compile.md) | 后台编译和平滑换进程 |
| [docs/host.md](docs/host.md) | 网关的约定、配置项、管理接口 |

## 开发

```sh
scripts/check.sh                       # 全部检查：gofmt、go vet、golangci-lint、go test -race、网页的 lint 和构建
git config core.hooksPath .githooks    # 提交前自动跑检查
cd web && npm run dev:mock             # 只开发网页：模拟模式，不连后端，数据是假的
```

真实抓包放在 `testdata/private/`。它含对话内容，不提交。
