<div align="center">

<img src="web/public/favicon.svg" alt="rosetta" width="96" />

# rosetta

[![Go](https://img.shields.io/badge/Go-1.26-00ADD8.svg)](https://go.dev/)
[![SQLite](https://img.shields.io/badge/SQLite-3-003B57.svg)](https://sqlite.org/)
[![Release](https://img.shields.io/github/v/release/qiuham/rosetta?sort=semver)](https://github.com/qiuham/rosetta/releases)
[![Docker](https://img.shields.io/badge/Docker-ghcr.io%2Fqiuham%2Frosetta-2496ED.svg)](https://github.com/qiuham/rosetta/pkgs/container/rosetta)

**AI API 网关 - 订阅账号与 API Key 统一接入**

</div>

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/dashboard-dark.png">
  <img src="docs/images/dashboard-light.png" alt="仪表盘" />
</picture>

## 项目概述

rosetta 是一个 AI API 网关，把 Claude、Codex、Antigravity 的订阅账号和 DeepSeek 等 API Key 统一成一个接口，供 Claude Code、Codex 等客户端使用。客户端用 rosetta 发的 API Key 调用，rosetta 负责账号调度、协议转换和请求转发。

上游以 Go 源码插件的形式接入，可在管理后台在线安装、更新和卸载。部署只需要一个程序和一个 SQLite 数据库，不依赖 PostgreSQL 和 Redis。

## 核心功能

- **多账号调度** - 按优先级分层，层内轮询；账号出错自动冷却并换号重试
- **OAuth 登录** - 在管理后台登录 Claude、ChatGPT、Google 账号；API Key 账号直接填写
- **令牌自动刷新** - 过期前自动刷新，进程切换时不会互相覆盖
- **协议转换** - 支持 Claude Messages、OpenAI Responses、Chat Completions 三种入口，含工具调用和思考内容
- **官方客户端指纹** - 请求头、TLS 指纹、系统提示词与 Claude Code、Codex、Antigravity 官方客户端一致，可检测官方新版本
- **额度与用量** - 每个账号的 5 小时、7 天额度；请求日志、仪表盘、按平台和模型统计可用性
- **API Key 分发** - 为每个用户生成 API Key，按 Key、用户、账号统计用量
- **账号导入** - 支持导入 CPA 认证文件和 sub2api 账号导出
- **插件热更新** - 插件改动后后台重新编译，平滑切换进程，进行中的请求不中断
- **全部配置可在线修改** - 默认值与官方客户端一致，修改后可与官方值对比

## 支持的平台

| 平台 | 插件 | 账号类型 | 模型 |
|---|---|---|---|
| Anthropic | `anthropic` | OAuth（Claude Pro / Max）、API Key | `claude-*` |
| OpenAI | `openai` | OAuth（ChatGPT，Codex） | `gpt-*` |
| Antigravity | `google` | OAuth（Google 账号） | `gemini-*` |
| DeepSeek | `deepseek` | API Key | `deepseek-*` |

Kimi、智谱、MiniMax、OpenRouter 已预置平台，暂无插件，可参考 [插件开发](docs/plugin-dev.md) 自行编写。

## 截图

| 账号管理 | 插件管理 |
|---|---|
| <picture><source media="(prefers-color-scheme: dark)" srcset="docs/images/accounts-dark.png"><img src="docs/images/accounts-light.png" alt="账号管理" /></picture> | <picture><source media="(prefers-color-scheme: dark)" srcset="docs/images/plugins-dark.png"><img src="docs/images/plugins-light.png" alt="插件管理" /></picture> |

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/requests-dark.png">
  <img src="docs/images/requests-light.png" alt="请求日志" />
</picture>

## 技术栈

| 组件 | 技术 |
|---|---|
| 后端 | Go 1.26, net/http, utls |
| 前端 | React 19, Vite, shadcn/ui, Tailwind CSS 4, Recharts |
| 数据库 | SQLite（modernc.org/sqlite，无 cgo） |

---

## 部署方式

### 方式一：脚本安装（推荐）

#### 前置条件

- Linux 服务器
- Docker 和 Docker Compose v2

#### 安装步骤

```bash
mkdir rosetta && cd rosetta
curl -fsSL https://raw.githubusercontent.com/qiuham/rosetta/main/deploy/docker-deploy.sh | bash
```

脚本会自动：
1. 下载 `docker-compose.yml` 和配置文件
2. 拉取镜像并启动容器
3. 创建管理员账号
4. 输出访问地址和反向代理配置

管理后台地址：`http://127.0.0.1:3000/admin/`

#### 升级

```bash
docker compose pull && docker compose up -d
```

#### 反向代理

rosetta 默认只监听 `127.0.0.1:3000`。对外提供服务请使用 Caddy 等反向代理，流式响应需要关闭缓冲：

```
rosetta.example.com {
    reverse_proxy 127.0.0.1:3000 {
        flush_interval -1
    }
}
```

---

### 方式二：Docker Compose

手动下载配置并启动，见 [docs/docker.md](docs/docker.md)。

---

### 方式三：二进制文件

从 [Releases](https://github.com/qiuham/rosetta/releases) 下载对应平台的压缩包（支持 Linux、macOS，不支持 Windows）：

```bash
./rosetta user add examples/minimal admin --admin   # 创建管理员
./rosetta serve examples/minimal                    # 启动服务
```

> 二进制文件不含 Go 工具链，无法在线安装插件。需要插件管理请使用 Docker 部署或源码编译。

---

### 方式四：源码编译

#### 前置条件

- Go 1.26+
- Node.js 24+

```bash
git clone https://github.com/qiuham/rosetta.git && cd rosetta
scripts/build.sh                                  # 构建前端和后端
./rosetta user add examples/minimal admin --admin
./rosetta serve examples/minimal
```

---

## 使用说明

1. 登录管理后台 `/admin/`
2. 在 **账号** 页添加账号：OAuth 账号按提示登录，API Key 账号直接填写
3. 在 **API 密钥** 页创建 API Key
4. 在客户端中配置 rosetta 地址和 API Key

### Claude Code 配置示例

```bash
export ANTHROPIC_BASE_URL="https://rosetta.example.com"
export ANTHROPIC_API_KEY="sk-xxx"
```

使用其他平台的模型时，替换默认模型，例如使用 Codex：

```bash
export ANTHROPIC_DEFAULT_OPUS_MODEL="gpt-6.1-sol"
export ANTHROPIC_DEFAULT_SONNET_MODEL="gpt-6.1-sol"
export ANTHROPIC_DEFAULT_HAIKU_MODEL="gpt-6.1-mini"
```

### OpenAI 兼容客户端

Base URL 填 `https://rosetta.example.com/v1`，API Key 填 rosetta 生成的 Key。

可用模型见管理后台插件页中各账号的模型列表。

> **注意**：Claude 订阅账号和 Antigravity 账号需要官方客户端的系统提示词，仓库中不包含，需自行抓取官方请求生成并放入配置目录的 `resources/`。见 [examples/all/README.md](examples/all/README.md)。

---

## 文档

| 文档 | 说明 |
|---|---|
| [docs/docker.md](docs/docker.md) | Docker 部署、升级、发布 |
| [examples/all/README.md](examples/all/README.md) | 完整配置示例 |
| [docs/plugin-dev.md](docs/plugin-dev.md) | 插件开发 |
| [docs/sdk.md](docs/sdk.md) | 插件 SDK |
| [docs/compile.md](docs/compile.md) | 后台编译与平滑重启 |
| [docs/host.md](docs/host.md) | 配置项与管理 API |

## 开发

```bash
scripts/check.sh                       # gofmt、go vet、golangci-lint、go test -race、前端 lint 和构建
git config core.hooksPath .githooks    # 提交前自动检查
cd web && npm run dev:mock             # 前端开发（模拟数据，不连接后端）
```

`testdata/private/` 用于存放真实抓包，不纳入版本控制。
