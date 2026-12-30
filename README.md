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

平台转换器和客户端入口随程序发布。部署只需要一个程序和一个 SQLite 数据库，不依赖 PostgreSQL 和 Redis。

## 核心功能

- **模型路由** - 按顺序匹配模型规则，分阶段选择平台或账号，支持固定顺序、轮转和加权轮转
- **OAuth 登录** - 在管理后台登录 Claude、ChatGPT、Google 账号；API Key 账号直接填写
- **令牌自动刷新** - 过期前自动刷新，进程切换时不会互相覆盖
- **协议转换** - 支持 Claude Messages、OpenAI Responses、Chat Completions 三种入口，含工具调用和思考内容
- **官方客户端适配** - 请求头、TLS 和系统提示按官方样本测试
- **额度与用量** - 每个账号的 5 小时、7 天额度；请求日志、仪表盘、按平台和模型统计可用性
- **API Key 分发** - 为每个用户生成 API Key，按 Key、用户、账号统计用量
- **账号导入** - 支持导入 CPA 认证文件和 sub2api 账号导出
- **平滑重启** - 新工作进程就绪后，旧进程等待进行中的请求结束
- **分层设置** - 平台默认值可由账号覆盖，客户端单独设置入口和密钥位置

## 支持的平台

| 平台 | 配置键 | 账号类型 | 模型 |
|---|---|---|---|
| Anthropic | `anthropic` | OAuth（Claude Pro / Max）、API Key | `claude-*` |
| OpenAI | `openai` | OAuth（ChatGPT，Codex） | `gpt-*` |
| Google | `google` | OAuth（Google 账号） | `gemini-*` |
| DeepSeek | `deepseek` | API Key | `deepseek-*` |
| MiniMax | `minimax` | API Key | `MiniMax-*` |
| 智谱 Z.ai | `zai` | API Key（GLM Coding Plan / 按量预设） | `glm-*` |
| Moonshot | `moonshot` | API Key（Kimi Code / Moonshot API 预设） | `k3.1-*`、`kimi-*` 等 |
| 阿里云 | `aliyun` | API Key（百炼 Token Plan / 百炼 API / 千问 Token Plan / Qwen Cloud Token Plan 预设） | `qwen*`、`glm-*`、`deepseek-*` 等 |


## 截图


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

管理后台地址：`http://127.0.0.1:8080/`

#### 升级

```bash
docker compose pull && docker compose up -d
```

#### 反向代理

rosetta 默认只监听 `127.0.0.1:8080`。对外提供服务请使用 Caddy 等反向代理，流式响应需要关闭缓冲：

```
rosetta.example.com {
    reverse_proxy 127.0.0.1:8080 {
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

1. 登录管理后台 `/`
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

### Codex 和 Antigravity CLI

Codex 使用 `POST /v1/responses`，Antigravity CLI 使用 `POST /v1/chat/completions`；都填 rosetta 生成的 Key。

可用模型见 `GET /v1/models`。

> **注意**：Claude 订阅账号和 Antigravity 账号需要官方客户端的系统提示词，仓库中不包含，需自行抓取官方请求生成并放入配置目录的 `resources/`。见 [examples/all/README.md](examples/all/README.md)。

---

## 文档

| 文档 | 说明 |
|---|---|
| [docs/docker.md](docs/docker.md) | Docker 部署、升级、发布 |
| [examples/all/README.md](examples/all/README.md) | 完整配置示例 |
| [docs/sdk.md](docs/sdk.md) | 转换器 SDK |
| [docs/host.md](docs/host.md) | 配置项与管理 API |

## 开发

```bash
scripts/check.sh                       # gofmt、go vet、golangci-lint、go test -race、前端 lint 和构建
git config core.hooksPath .githooks    # 提交前自动检查
cd web && npm run dev:mock             # 前端开发（模拟数据，不连接后端）
```

`testdata/private/` 用于存放真实抓包，不纳入版本控制。
