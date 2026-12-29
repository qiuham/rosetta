#!/usr/bin/env bash
# “测试只准连本机”的保护（sdk/netguard）没漏的检查（暂定名）。两件：
#   1. 主模块和 SDK 模块里每个有测试的包，测试程序都链接了 rosetta/sdk/netguard（它的 init 打开保护）。
#      11-27 转换器改成只导入 SDK 以后，executor/oauth 的测试不再导入核心，保护没打开，真的连了外网，所以逐个查。
#      漏了的包：在测试文件里加 import _ "rosetta/sdk/netguard"（或导入一个已经导入它的包）。
#   2. 正式代码（不含 _test.go）不自己拨号：不新建 http.Transport、net.Dialer，不直接调 net.Dial、tls.Dial、utls.Dial，
#      不用 proxy.Direct。要 Transport 用 netguard.NewTransport()，要拨号用 netguard.Dial（sdk/netguard 自己除外）。
#      保护对自己新建的拨号器只能拦域名（DNS 不通），拦不住直接写外网 IP 的，所以从源头不许。
# 用法：scripts/check-netguard.sh；check.sh 调它。
set -uo pipefail
cd "$(dirname "$0")/.."

fail=0
guard=rosetta/sdk/netguard

# 每个测试程序（go list -test 列出的 <包>.test）的依赖里要有 guard。
for dir in . sdk; do
  out=$(cd "$dir" && go list -test -f '{{if .ForTest}}{{else}}{{if eq .Name "main"}}{{if .Module}}{{.ImportPath}} {{join .Deps " "}}{{end}}{{end}}{{end}}' ./... 2>&1) || {
    echo "$dir：go list 失败："
    echo "$out"
    fail=1
    continue
  }
  while read -r bin deps; do
    [[ "$bin" == *.test ]] || continue
    if [[ " $deps " != *" $guard "* ]]; then
      echo "测试程序没链接 $guard（测试时不拦外网）：${bin%.test}"
      fail=1
    fi
  done <<<"$out"
done

bad=$(grep -rnE --include='*.go' 'http\.Transport\{|net\.Dialer\{|net\.Dial(Timeout)?\(|tls\.Dial(WithDialer)?\(|utls\.Dial|proxy\.Direct' \
  --exclude='*_test.go' --exclude-dir=node_modules --exclude-dir=netguard . || true)
if [[ -n "$bad" ]]; then
  echo "正式代码自己拨号（要经 netguard.Dial、netguard.NewTransport）："
  echo "$bad" | sed 's/^/  /'
  fail=1
fi

if [[ $fail -ne 0 ]]; then
  echo "测试只连本机的检查没通过"
  exit 1
fi
echo "测试只连本机的检查通过"
