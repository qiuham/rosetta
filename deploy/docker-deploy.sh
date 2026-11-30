#!/usr/bin/env bash
# rosetta 一键部署（Docker，照 sub2api 的 deploy/docker-deploy.sh）。在一个空目录里跑：
#
#   mkdir rosetta && cd rosetta
#   curl -fsSL https://raw.githubusercontent.com/qiuham/rosetta/main/deploy/docker-deploy.sh | bash
#
# 做的事：
#   1. 查 docker、docker compose 有没有装（没装就退出，不替你装）。
#   2. 下载 docker-compose.yml 和配置 data/rosetta.yaml，数据目录交给容器里的用户（uid 10001）。已有配置时问要不要覆盖，默认不覆盖。
#   3. 拉镜像、起容器，等管理网页能打开。
#   4. 建管理员：问名字，再输两次密码。没法交互（例 CI）时只打印命令。已有管理员时跳过。
#   5. 打印网页地址、升级命令、一段 Caddy 配置（不改 Caddy）。
# 环境变量：
#   ROSETTA_PORT   听的端口，默认 8080（只听 127.0.0.1，对外用 Caddy 之类转发）
#   ROSETTA_IMAGE  镜像，默认 ghcr.io/qiuham/rosetta:latest（最新的版本）；要跟 main 用 ghcr.io/qiuham/rosetta:main
#   ROSETTA_SRC    下载 compose 和配置的地址，默认 https://raw.githubusercontent.com/qiuham/rosetta/main/deploy
#                  （也可以是 file:///本地目录）
set -euo pipefail

port=${ROSETTA_PORT:-8080}
image=${ROSETTA_IMAGE:-ghcr.io/qiuham/rosetta:latest}
src=${ROSETTA_SRC:-https://raw.githubusercontent.com/qiuham/rosetta/main/deploy}

info() { printf '\033[34m[rosetta]\033[0m %s\n' "$*"; }
warn() { printf '\033[33m[rosetta]\033[0m %s\n' "$*" >&2; }
die() { printf '\033[31m[rosetta]\033[0m %s\n' "$*" >&2; exit 1; }
tty_ok() { [[ -r /dev/tty ]] && { : </dev/tty; } 2>/dev/null; }
ask() { # ask <问题> <默认>：从终端读一行；没法交互时用默认
  local reply=""
  if tty_ok; then read -r -p "$1" reply </dev/tty || true; fi
  printf '%s' "${reply:-$2}"
}

command -v docker >/dev/null || die "没装 docker：先装 Docker（https://docs.docker.com/engine/install/）"
docker compose version >/dev/null 2>&1 || die "没装 docker compose v2：先装 docker-compose-plugin"
command -v curl >/dev/null || die "没装 curl"
[[ $port =~ ^[0-9]+$ ]] || die "ROSETTA_PORT 要是数字：$port"

info "部署目录：$(pwd)"
mkdir -p data
info "下载 docker-compose.yml"
curl -fsSL "$src/docker-compose.yml" -o docker-compose.yml
sed -i "s#^    image: .*#    image: $image#" docker-compose.yml
if [[ -e data/rosetta.yaml ]] && [[ $(ask "data/rosetta.yaml 已经有了，覆盖吗？[y/N] " n) != [yY]* ]]; then
  info "留着原来的 data/rosetta.yaml"
else
  info "下载配置 data/rosetta.yaml"
  curl -fsSL "$src/rosetta.yaml" -o data/rosetta.yaml
  if [[ $port != 8080 ]]; then
    printf 'listen: 127.0.0.1:%s\n' "$port" >> data/rosetta.yaml
  fi
fi
if [[ $(id -u) == 0 ]]; then
  chown -R 10001:10001 data
elif [[ $(stat -c %u data) != 10001 ]]; then
  warn "数据目录要交给 uid 10001（容器里的用户）：sudo chown -R 10001:10001 $(pwd)/data"
fi

info "拉镜像 $image，起容器"
docker compose pull -q
docker compose up -d
for _ in $(seq 60); do
  code=$(curl -s -o /dev/null -w '%{http_code}' "http://127.0.0.1:$port/admin/" || true)
  [[ $code == 200 ]] && break
  sleep 1
done
[[ $code == 200 ]] || die "60 秒内管理网页没起来，看日志：docker compose logs rosetta"
info "rosetta 起来了：http://127.0.0.1:$port/admin/"

add_admin="docker compose exec rosetta rosetta user add /data <名字> --admin"
if docker compose exec -T rosetta rosetta user list /data 2>/dev/null | awk 'NR > 1 && $2 == "是" {found = 1} END {exit !found}'; then
  info "已有管理员，跳过"
elif tty_ok; then
  who=$(ask "管理员的名字 [admin]：" admin)
  docker compose exec rosetta rosetta user add /data "$who" --admin </dev/tty
else
  warn "没法交互，没建管理员。自己跑：$add_admin"
fi

cat <<EOF

[rosetta] 部署好了。
  管理网页  http://127.0.0.1:$port/admin/（只有本机能连）
  看日志    docker compose logs -f rosetta
  升级      docker compose pull && docker compose up -d
  加管理员  $add_admin

对外开放：用 Caddy 转发（换成你的域名；流式回复要 flush_interval -1）：

  rosetta.example.com {
      reverse_proxy 127.0.0.1:$port {
          flush_interval -1
      }
  }
EOF
