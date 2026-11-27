# 用 Docker 部署

镜像由 GitHub Actions 构建（`.github/workflows/image.yml`），推到 `ghcr.io/<仓库主人>/rosetta`：

| 什么时候 | 标签 |
|---|---|
| 推 main | `main`、`main-<提交前 7 位>` |
| 推 `v*` 标签（例 `v0.1.0`） | `0.1.0`、`latest` |

镜像里有：rosetta 程序（`/usr/local/bin/rosetta`）、带管理网页的源码（`/opt/rosetta/src`）、和 `go.mod` 同版本的 Go。
带 Go 和源码是因为装插件、改插件时 rosetta 要重新编译自己（docs/compile.md）。容器以用户 `rosetta`（uid 10001）运行，配置目录是 `/data`。

## 第一次部署

1. 建目录，放 compose 文件和配置：

   ```sh
   mkdir -p /root/rosetta-deploy/data && cd /root/rosetta-deploy
   # 拷仓库的 deploy/docker-compose.yml 到这里，deploy/rosetta.yaml 到 data/rosetta.yaml
   chown -R 10001:10001 data
   ```

2. 建管理员（输两次密码）：

   ```sh
   docker compose run --rm -it rosetta user add /data admin --admin
   ```

3. 启动，看日志：

   ```sh
   docker compose up -d
   docker compose logs -f rosetta
   curl -s -o /dev/null -w '%{http_code}\n' http://127.0.0.1:3000/admin/
   ```

4. 对外开放：rosetta 只听 `127.0.0.1:3000`。用 Caddy 之类转发，例如：

   ```
   rosetta.example.com {
       reverse_proxy 127.0.0.1:3000 {
           flush_interval -1
       }
   }
   ```

   `flush_interval -1`：流式回复不攒着，来一段转一段。

## 升级

```sh
docker compose pull && docker compose up -d
```

换镜像会重启容器，正在跑的流会断。只改插件时不用换镜像：在管理网页上装、改插件，rosetta 在容器里编好以后自己换工作进程，不断流。

## 注意

- 小机器（2 核、2 GB 内存）把 `compile.jobs` 设成 1。第一次编译（缓存是空的）约 2 分钟，最高约 600 MB 内存（11-27 在本机按镜像的目录布局量的）。
  内存紧时给机器加交换空间，不然编译可能被系统杀掉；编译失败只记日志，接着用现在的程序。
- 编译工作区、构建缓存、模块缓存都在 `/data` 里（`/data/.build`、`/data/.cache`），重建容器不丢，不用每次冷编译。
- 第一次编译要下载依赖模块（要能连 `proxy.golang.org`）。
