# rosetta 的镜像。三段：
#   1. web：构建管理网页（web/ → admin/dist/app）。
#   2. build：go build 出 rosetta。
#   3. 运行：Go 工具链 + rosetta + 源码。装插件、改插件时 rosetta 在容器里重新编译自己（docs/compile.md），
#      所以运行的镜像要带和 go.mod 同版本的 Go，和带着网页构建产物的源码（compile.source 指 /opt/rosetta/src）。
# 配置目录是 /data（放 rosetta.yaml、数据库、插件目录、编译工作区），挂一个卷。用法见 docs/docker.md。

ARG GO_VERSION=1.26.5
ARG NODE_VERSION=24

FROM node:${NODE_VERSION}-bookworm-slim AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY web/ ./
COPY admin/dist/ /src/admin/dist/
RUN npm run build

FROM golang:${GO_VERSION}-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
COPY sdk/go.mod sdk/go.sum ./sdk/
RUN go mod download
COPY . .
COPY --from=web /src/admin/dist/app/ ./admin/dist/app/
# 版本号写进源码（buildinfo/version.txt）：容器里重新编译出来的程序也带着它。
ARG VERSION=dev
RUN printf '%s\n' "$VERSION" > buildinfo/version.txt \
 && CGO_ENABLED=0 go build -trimpath -o /out/rosetta ./cmd/rosetta

FROM golang:${GO_VERSION}-bookworm
RUN useradd --system --uid 10001 --home-dir /data --shell /usr/sbin/nologin rosetta \
 && mkdir -p /data && chown rosetta:rosetta /data
COPY --from=build /src /opt/rosetta/src
COPY --from=build /out/rosetta /usr/local/bin/rosetta
# 后台编译只带 PATH、HOME、TMPDIR、GOCACHE 进 go（docs/compile.md 第一节）；GOTOOLCHAIN=local，不去下别的版本。
# ROSETTA_INSTALL=docker：管理网页按镜像的装法提示更新（docker compose pull），不在容器里换程序（buildinfo.Install）。
ENV HOME=/data GOTOOLCHAIN=local ROSETTA_INSTALL=docker
USER rosetta
WORKDIR /data
VOLUME ["/data"]
EXPOSE 3000
ENTRYPOINT ["rosetta"]
CMD ["serve", "/data"]
