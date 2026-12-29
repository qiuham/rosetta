# 用 Docker 部署

镜像由 GitHub Actions 构建（`.github/workflows/image.yml`），推到 `ghcr.io/<仓库主人>/rosetta`：

| 什么时候 | 标签 |
|---|---|
| 推 main | `main`、`main-<提交前 7 位>` |
| 推 `v*` 标签（例 `v0.1.0`） | `0.1.0`、`latest` |

推 `v*` 标签时还会建 GitHub Release（`.github/workflows/release.yml`）：Linux、macOS（amd64、arm64）的程序包和校验和。Windows 不支持：主进程交接监听套接字用的是 Unix 的系统调用。

运行镜像只带程序和系统运行依赖，转换器和网页已编进程序。
容器以用户 `rosetta`（uid 10001）运行，配置目录是 `/data`。

## 第一次部署

### 一键部署（推荐）

要先装好 Docker 和 docker compose v2。在一个空目录里跑：

```sh
mkdir rosetta && cd rosetta
curl -fsSL https://raw.githubusercontent.com/qiuham/rosetta/main/deploy/docker-deploy.sh | bash
```

脚本（`deploy/docker-deploy.sh`，照 sub2api 的一键部署）做这几件事：

1. 查 docker、docker compose 装没装。没装就退出，不替你装。
2. 下载 `docker-compose.yml` 和配置 `data/rosetta.yaml`，数据目录交给容器里的用户（uid 10001）。已有配置时问要不要覆盖，默认不覆盖。
3. 拉镜像、起容器，等管理网页能打开。
4. 建管理员：问名字，再输两次密码。已有管理员时跳过。
5. 打印网页地址、升级命令和一段 Caddy 配置。脚本不改 Caddy。

环境变量：`ROSETTA_PORT`（默认 8080）、`ROSETTA_IMAGE`（默认 `ghcr.io/qiuham/rosetta:latest`，要跟 main 写 `:main`）。

### 手动部署

1. 建目录，放 compose 文件和配置：

   ```sh
   mkdir -p rosetta/data && cd rosetta
   curl -fsSL https://raw.githubusercontent.com/qiuham/rosetta/main/deploy/docker-compose.yml -o docker-compose.yml
   curl -fsSL https://raw.githubusercontent.com/qiuham/rosetta/main/deploy/rosetta.yaml -o data/rosetta.yaml
   chown -R 10001:10001 data
   ```

2. 启动，建管理员（输两次密码）：

   ```sh
   docker compose up -d
   docker compose exec rosetta rosetta user add /data admin --admin
   curl -s -o /dev/null -w '%{http_code}\n' http://127.0.0.1:8080/
   ```

3. 对外开放：rosetta 只听 `127.0.0.1:8080`。用 Caddy 之类转发，例如：

   ```
   rosetta.example.com {
       reverse_proxy 127.0.0.1:8080 {
           flush_interval -1
       }
   }
   ```

   `flush_interval -1`：流式回复不攒着，来一段转一段。

## 升级

```sh
docker compose pull && docker compose up -d
```

换镜像会重启容器，正在跑的流会断。配置中的平台和客户端选项支持热加载。

## 发版本（维护者）

公开仓库只放干净的提交，一个版本一个，不带开发历史。在本地 main 上：

```sh
scripts/publish.sh v0.1.0 --dry-run   # 先看要推的提交和说明
scripts/publish.sh v0.1.0
```

脚本把 main 现在的代码做成一个提交，接在公开仓库的 main 后面；这一版改了什么（本地提交的标题）写进提交说明和标签说明；
打标签推上去。推上去以后 GitHub Actions 构建镜像（`0.1.0`、`latest`）、建 Release（说明用标签说明）。
