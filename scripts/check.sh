#!/usr/bin/env bash
# 一条命令跑完 6 项检查，任何一项失败就返回非 0。Go 的几项在两个模块里各跑一遍：主模块（仓库根）和 SDK 模块（sdk/，
# 有自己的 go.mod，主模块的 ./... 不含它，docs/sdk.md）：
#   1. gofmt -l 没有输出
#   2. go vet ./...
#   3. 包分层（scripts/check-layers.sh：core、sdk 不导入业务包和 llm，设计稿 plan-core-sdk.md 4.2）；
#      测试只连本机（scripts/check-netguard.sh：每个测试程序都链接 sdk/netguard，正式代码不自己拨号）；
#      golangci-lint run ./...（配置在 .golangci.yml）
#   4. go test -race ./...（含选项不遗漏的检查：devkit 的 TestPluginValuesInOptions，白名单 devkit/optlint-allow.yaml）。
#      第 4、5 项在断网的网络命名空间里跑（scripts/offline.sh：只有本机回环，本机真代理也连不到）；本机做不到时这一步失败。
#   5. 分配次数闸门：不带 -race 再跑一遍名字以 Allocs 结尾的测试（-race 下分配次数不准，这些测试在 -race 下跳过）。
#      合成形状（perfcap.Shapes）提交在仓库里，到哪都跑；按抓包定的上限只在本机有 testdata/private/cap 时才跑，
#      CI 上没有抓包，这部分跳过（docs/host.md 17.8）。
#   6. 管理网页（web/）：oxlint（警告也算失败）、构建（tsc -b && vite build，产物写进 admin/dist/app）、格式化函数的单元测试（node --test）。
#      依赖没装时先 npm ci。
# golangci-lint 默认用 ~/go/bin/golangci-lint，可以用环境变量 GOLANGCI_LINT 改。
set -uo pipefail
cd "$(dirname "$0")/.."

lint="${GOLANGCI_LINT:-}"
if [[ -z "$lint" ]]; then
  if command -v golangci-lint >/dev/null 2>&1; then
    lint=golangci-lint
  else
    lint="$HOME/go/bin/golangci-lint"
  fi
fi

fail=0
offline="$PWD/scripts/offline.sh" # 断网跑测试（cd sdk 以后也找得到）
step() { echo "== $1"; }

# inmods <命令…> 在主模块和 SDK 模块里各跑一遍，有一边失败就返回非 0。
inmods() { local rc=0; "$@" || rc=1; (cd sdk && "$@") || rc=1; return $rc; }

step "gofmt"
out="$(gofmt -l $(go list -f '{{.Dir}}' ./...) $(cd sdk && go list -f '{{.Dir}}' ./...))"
if [[ -n "$out" ]]; then
  echo "这些文件没按 gofmt 排版："
  echo "$out"
  fail=1
fi

step "go vet"
inmods go vet ./... || fail=1

step "包分层"
scripts/check-layers.sh || fail=1

step "测试只连本机"
scripts/check-netguard.sh || fail=1

step "golangci-lint"
if [[ -x "$(command -v "$lint")" ]]; then
  inmods "$lint" run ./... || fail=1
else
  echo "找不到 golangci-lint（$lint）"
  fail=1
fi

step "go test -race"
inmods "$offline" go test -race ./... || fail=1

step "分配次数闸门（不带 -race）"
inmods "$offline" go test -count=1 -run 'Allocs$' ./... || fail=1

step "管理网页 lint 和构建"
if [[ ! -d web/node_modules ]]; then
  (cd web && npm ci) || fail=1
fi
(cd web && npm run lint && npm run build && node --test e2e/format.test.mjs e2e/billing.test.mjs e2e/rows.test.mjs e2e/diff.test.mjs) || fail=1

if [[ $fail -ne 0 ]]; then
  echo "检查没通过"
  exit 1
fi
echo "全部通过"
