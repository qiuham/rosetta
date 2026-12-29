# rosetta 的镜像。三段：
#   1. web：构建管理网页（web/ → admin/dist/app）。
#   2. build：go build 出 rosetta。
#   3. 运行镜像只带程序和运行依赖。配置和 SQLite 放在 /data。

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
# 版本号写进源码（buildinfo/version.txt）。
ARG VERSION=dev
RUN printf '%s\n' "$VERSION" > buildinfo/version.txt \
 && CGO_ENABLED=0 go build -trimpath -o /out/rosetta ./cmd/rosetta

FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates tzdata && rm -rf /var/lib/apt/lists/*
RUN useradd --system --uid 10001 --home-dir /data --shell /usr/sbin/nologin rosetta \
 && mkdir -p /data && chown rosetta:rosetta /data
COPY --from=build /out/rosetta /usr/local/bin/rosetta
# ROSETTA_INSTALL=docker：管理网页按镜像的装法提示更新（docker compose pull），不在容器里换程序（buildinfo.Install）。
ENV HOME=/data ROSETTA_INSTALL=docker
USER rosetta
WORKDIR /data
VOLUME ["/data"]
EXPOSE 8080
ENTRYPOINT ["rosetta"]
CMD ["serve", "/data"]
