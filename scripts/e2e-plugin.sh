#!/usr/bin/env bash
# 插件开发的端到端检查（v4-devkit，名字暂定）：照 docs/plugin-dev.md 的流程走一遍，全程合成数据、假上游，不发任何真实请求。
#   1. rosetta plugin new echo 生成骨架 → go test（对照样本、调试宿主一圈）→ rosetta plugin pack 打包；
#   2. 起假上游（骨架自带的 dev fake）和开着后台编译的 rosetta（源码是本仓库）；
#   3. 管理接口登录、上传 echo.zip → 等后台编译、换工作进程；
#   4. 用新程序加一个 echo 插件的号、一个 key，发一条 /v1/messages，回复里要有假上游回的 “echo: 你好”。
#
# 端口：E2E_PLUGIN_PORT（默认 18972）给 rosetta，加 1 给假上游。依赖：后台编译的“准备依赖”一步用本机的模块缓存当代理
# （GOPROXY=file://…），不联网。临时目录成功后删掉（E2E_KEEP=1 留着）。
set -euo pipefail
# 整个脚本在断网的网络命名空间里跑（scripts/offline.sh，v5-deepseek）：只有本机回环，假上游、rosetta、curl 都在里面；做不到时报错退出。
if [[ -z "${ROSETTA_OFFLINE:-}" ]]; then
  exec env ROSETTA_OFFLINE=1 "$(dirname "$0")/offline.sh" bash "$0" "$@"
fi
repo="$(cd "$(dirname "$0")/.." && pwd)"
port="${E2E_PLUGIN_PORT:-18972}"
up=$((port + 1))
T="$(mktemp -d /tmp/rosetta-e2e-plugin-XXXXXX)"
pids=()
cleanup() {
  for p in "${pids[@]}"; do kill "$p" 2>/dev/null || true; done
  wait 2>/dev/null || true
  if [[ -z "${E2E_KEEP:-}" && "${ok:-}" == 1 ]]; then chmod -R u+w "$T"; rm -rf "$T"; else echo "临时目录留着：$T"; fi
}
trap cleanup EXIT
step() { echo "== $*"; }

export GOPROXY="file://$(go env GOMODCACHE)/cache/download" GOSUMDB=off GOFLAGS=-mod=mod

step "编 rosetta"
(cd "$repo" && go build -o "$T/rosetta" ./cmd/rosetta)

step "生成插件骨架、测试、打包"
"$T/rosetta" plugin new echo --dir "$T/echo" --sdk "$repo/sdk"
(cd "$T/echo" && go test -count=1 ./... && go build -o "$T/echo-dev" ./dev)
"$T/rosetta" plugin pack "$T/echo" -o "$T/echo.zip"

step "起假上游 127.0.0.1:$up 和 rosetta 127.0.0.1:$port"
"$T/echo-dev" fake -listen "127.0.0.1:$up" >"$T/fake.log" 2>&1 &
pids+=($!)
conf="$T/conf"
mkdir -p "$conf"
cat >"$conf/rosetta.yaml" <<EOF
# e2e 合成配置：后台编译开着，源码是本仓库；插件目录默认 <配置目录>/plugins
listen: 127.0.0.1:$port
database: data/rosetta.db
compile: {enabled: true, source: $repo, work: $T/work, jobs: 2}
limits: {first_byte_timeout: 5s, idle_timeout: 5s, max_retry_wait: 1s}
EOF
password="e2e-plugin-password-1"
printf '%s\n' "$password" | "$T/rosetta" user add "$conf" boss --admin >/dev/null
ROSETTA_TEST_LOOPBACK_ONLY=1 "$T/rosetta" serve "$conf" >"$T/serve.log" 2>&1 &
pids+=($!)
base="http://127.0.0.1:$port"
for _ in $(seq 1 100); do curl -s -o /dev/null "$base/admin/" && break; sleep 0.2; done

step "登录、上传插件"
jar="$T/cookies"
curl -sf -c "$jar" -H "Origin: $base" -H 'Content-Type: application/json' -d "{\"name\":\"boss\",\"password\":\"$password\"}" "$base/admin/api/login" >/dev/null
before="$(curl -sf -b "$jar" "$base/admin/api/compile" | python3 -c 'import json,sys; print(json.load(sys.stdin).get("running",""))')"
code="$(curl -s -o "$T/upload.json" -w '%{http_code}' -b "$jar" -H "Origin: $base" -F "file=@$T/echo.zip" "$base/admin/api/plugins")"
cat "$T/upload.json"; echo
[[ "$code" == 202 ]] || { echo "上传回 $code"; exit 1; }

step "等后台编译、换工作进程（最多 10 分钟）"
for _ in $(seq 1 300); do
  st="$(curl -s -b "$jar" "$base/admin/api/compile" || true)"
  state="$(printf '%s' "$st" | python3 -c 'import json,sys
try: d=json.load(sys.stdin)
except Exception: print("down"); sys.exit()
print(d.get("state",""), d.get("running",""), "echo" in (d.get("manifest") or {}).get("plugins",{}), d.get("last_error","")[:300])')"
  read -r s run has _ <<<"$state" || true
  if [[ "$s" == failed ]]; then echo "编译失败：$state"; tail -50 "$T/serve.log"; exit 1; fi
  if [[ "$s" == idle && "$run" != "$before" && "$has" == True ]]; then break; fi
  sleep 2
done
[[ "${has:-}" == True ]] || { echo "等不到新程序：$state"; tail -50 "$T/serve.log"; exit 1; }
echo "新程序在跑：源码 $run"
newbin="$(ls -t "$T"/work/bin/rosetta-* | grep -v '\.json$' | head -1)"

step "加 echo 的号和 key，发一条请求"
printf '{"api_key": "sk-e2e-fake-key"}\n' >"$T/ec01.json"
"$newbin" account add "$conf" ec01 --plugin echo --credentials "$T/ec01.json" --format chat --base-url "http://127.0.0.1:$up"
key="e2e-plugin-client-key-0001"
printf '%s\n' "$key" | "$newbin" key add "$conf" k1 --user boss --key - >/dev/null
# 工作进程每秒从数据库重读号，加号后拉一次模型清单（假上游回 echo-1）：最多等 20 秒
for _ in $(seq 1 20); do
  reply="$(curl -s "$base/v1/messages" -H "x-api-key: $key" -H 'content-type: application/json' \
    -d '{"model":"echo-1","max_tokens":64,"messages":[{"role":"user","content":"你好"}]}')"
  grep -q 'echo: 你好' <<<"$reply" && break
  sleep 1
done
echo "$reply"
grep -q 'echo: 你好' <<<"$reply" || { echo "回复里没有假上游的 echo"; tail -30 "$T/serve.log"; exit 1; }
ok=1
echo "通过"
