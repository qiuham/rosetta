#!/usr/bin/env bash
# offline.sh <命令…>：在断网的网络命名空间里跑命令（暂定名，用户 11-27 定）。命名空间里只有本机回环 lo（先 ip link set lo up），
# 连不到外网，也连不到本机命名空间里的端口（例：本机真代理 127.0.0.1:7897）。sdk/netguard 拦不住“测试把代理设成本机真代理”，
# 这里兜底。
#
# 做法：unshare -rn（新的用户命名空间加网络命名空间，不用 sudo），里面再套一层用户命名空间换回当前用户（util-linux 2.38 起的
# --map-user）。文件系统照旧，写出的文件属主还是当前用户。
#
# 本机没有 unshare、ip，或者内核不许普通用户建用户命名空间时报错退出（不静默放行）：
#   - 装命令：Debian、Ubuntu 是 sudo apt install util-linux iproute2；
#   - 打开普通用户的用户命名空间：sudo sysctl -w kernel.unprivileged_userns_clone=1（Debian 旧内核）；
#     Ubuntu 23.10 起还要 sudo sysctl -w kernel.apparmor_restrict_unprivileged_userns=0。
set -euo pipefail
if [[ $# -eq 0 ]]; then
  echo "用法：scripts/offline.sh <命令…>" >&2
  exit 2
fi
for c in unshare ip; do
  if ! command -v "$c" >/dev/null 2>&1; then
    echo "offline.sh：找不到 $c，测试不能在断网的命名空间里跑。安装：sudo apt install util-linux iproute2" >&2
    exit 1
  fi
done
if ! unshare -rn unshare -U --map-user="$(id -u)" --map-group="$(id -g)" true 2>/dev/null; then
  echo "offline.sh：unshare -rn 失败（内核不许普通用户建用户命名空间）。打开：sudo sysctl -w kernel.unprivileged_userns_clone=1；" \
    "Ubuntu 23.10 起再加 sudo sysctl -w kernel.apparmor_restrict_unprivileged_userns=0；--map-user 要 util-linux 2.38 以上" >&2
  exit 1
fi
# 模块缓存里没有的依赖不去下载（命名空间里也下不到），直接报错。
# 先以命名空间里的 root 把 lo 打开，再进一层用户命名空间把身份换回当前用户（--map-user）：命令里的进程不是 root，
# 只读文件照样写不了（例 app 的 TestSnapshot 查快照只读）。
uid="$(id -u)" gid="$(id -g)"
exec unshare -rn env GOPROXY=off bash -c 'ip link set lo up && exec unshare -U --map-user="$0" --map-group="$1" "${@:2}"' "$uid" "$gid" "$@"
