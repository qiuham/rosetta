#!/bin/bash
# 接班实测（主进程 + 工作进程，本地假上游，不发真实请求），按 docs/plan-core-sdk.md 5.8 的五种情况各测一次：
#   test/handoff/run.sh <实测目录>
# 在 <实测目录> 下建源码副本、配置目录、假号、key，编出 rosetta（手工编，没有构建清单）和 handoff；
# 起假 Codex 上游、rosetta serve（主进程）、压测（8 个协程发非流式请求、16 个协程拉长流），然后改源码副本里的 Go 文件：
#   1. 正常排空：加一行注释 → 后台从快照编（空构建缓存、空模块缓存，依赖从 GOPROXY 准备）→ 换工作进程
#   2. 编译失败：写坏一个 Go 文件 → 不换；再改回去（源码哈希回到已经在跑的那一版，不编）
#   3. 就绪前失败：加注释，编出的新程序一起来就退出 → 旧的接着干
#   4. 就绪后崩溃：加注释，新程序报就绪 3 秒后被 kill -9 → 主进程退回上一份程序
#   5. 正常排空：加注释 → 换（给第 6、7 步一个干净的起点）
#   6. 排空超时：drain_timeout 改成 1 秒，加注释 → 换；旧的到点强关手上的长流
#   7. 卡死：SIGSTOP 在接请求的工作进程 → 心跳停 10 秒 → 主进程强杀它，退回上一份程序
#   8. 转换器卡死：Codex 转换器见到 X-Test-Stuck: 1 就死循环 → 看门狗 5 秒后工作进程报 hung → 主进程强杀、退回
# 每一段前后各取一次压测计数，报这一段的失败请求、断流数。
# 结果：<实测目录>/run.log（时间线和每段的结果）、serve.log、load.log。跑完关掉全部进程。
# 环境变量：HEAVY_LOCK：go 命令外面套 flock -s 这个锁（本机限重活用）；GOPROXY：准备依赖用（例如 file://$HOME/go/pkg/mod/cache/download）。
set -u
H=$(realpath -m "${1:?用法：run.sh <实测目录>}")
SRC=$(cd "$(dirname "$0")/../.." && pwd)
mkdir -p "$H"
cd "$H" || exit 1
for d in cfg build gocache src; do [ -d $d ] && chmod -R u+w $d; done
rm -rf cfg build gocache src fail-build crash-worker run.log serve.log load.log fakeup.log
lock=""
[ -n "${HEAVY_LOCK:-}" ] && lock="flock -s $HEAVY_LOCK"

log() { echo "$(date +%H:%M:%S.%3N) $*" | tee -a run.log; }

# 源码副本：后台编译看的是它（不碰仓库）。
mkdir -p src
tar -C "$SRC" --exclude=./.git --exclude=./.claude --exclude=node_modules --exclude=./testdata/private --exclude=./web -cf - . | tar -C src -xf -

# go 外面包一层：有 crash-worker 文件时把编出的程序换成会崩的脚本（文件内容 before：一起来就退出；after：报就绪 3 秒后 kill -9）。
cat > go-wrap <<EOF
#!/bin/sh
H=$H
$lock go "\$@" || exit \$?
if [ "\$1" = build ] && [ -e \$H/crash-worker ]; then
  mode=\$(cat \$H/crash-worker)
  out=""; prev=""
  for a in "\$@"; do [ "\$prev" = "-o" ] && out=\$a; prev=\$a; done
  mv "\$out" "\$out.real"
  if [ "\$mode" = after ]; then
    printf '#!/bin/sh\nif [ "\$1" = serve ]; then "\$0.real" "\$@" & p=\$!; sleep 3; kill -9 \$p; wait \$p; exit 1; fi\nexec "\$0.real" "\$@"\n' > "\$out"
  else
    printf '#!/bin/sh\nif [ "\$1" = serve ]; then exit 1; fi\nexec "\$0.real" "\$@"\n' > "\$out"
  fi
  chmod +x "\$out"
fi
EOF
chmod +x go-wrap

mkdir -p cfg
write_cfg() {
cat > cfg/rosetta.yaml <<EOF
listen: 127.0.0.1:18790
database: data/rosetta.db
upstreams:
  - name: codex
    executor: openai
    models: ["*"]
    sync: manual
    version: 0.99.0
    base_url: http://127.0.0.1:18791
    token_url: http://127.0.0.1:18791/oauth/token
    version_url: http://127.0.0.1:18791/releases
    pass_headers: ["x-test-slow"]
compile:
  enabled: true
  source: $H/src
  go: $H/go-wrap
  cache: $H/gocache
  work: $H/build
  jobs: 2
  baseline: 860a9eb
  drain_timeout: $1
EOF
}
write_cfg 30m
printf '{"access_token":"fake-token","refresh_token":"fake-refresh","account_id":"acc-1","expires_at":"2027-01-01T00:00:00Z"}' > cred.json
(cd src && $lock go build -p 2 -o "$H/rosetta" ./cmd/rosetta && $lock go build -p 2 -o "$H/handoff" ./test/handoff) || exit 1
./rosetta user add cfg u1 > /dev/null || exit 1
./rosetta key add cfg k1 --user u1 > key.txt || exit 1
./rosetta account add cfg cx01 --upstream codex --credentials cred.json > /dev/null || exit 1

pids=()
cleanup() { kill "${pids[@]}" 2>/dev/null; pkill -KILL -f "$H/(rosetta|build/).* serve cfg" 2>/dev/null; wait 2>/dev/null; }
trap cleanup EXIT

./handoff -mode fakeup -addr 127.0.0.1:18791 -gap 60ms > fakeup.log 2>&1 &
pids+=($!)
sleep 0.5
./rosetta serve cfg > serve.log 2>&1 &
serve=$!
pids+=($serve)
log "起 rosetta serve（主进程 pid $serve），程序是手工编的，没有构建清单"
sleep 2
./handoff -mode load -addr 127.0.0.1:18790 -key "$(sed -n 2p key.txt)" -dur 1800s > load.log 2>&1 &
load=$!
pids+=($load)

count() { grep -c -- "$1" serve.log; }
# wait_for <日志里的话> <至少几次> <说明>：最多等 5 分钟。
wait_for() {
  local i=0
  until [ "$(count "$1")" -ge "$2" ]; do
    sleep 0.2
    i=$((i + 1))
    if [ $i -ge 1500 ]; then log "等不到：$3"; exit 1; fi
  done
  log "$3"
}
# snap：取一次压测计数（请求成功 失败 长流完整 断流）。
snap() {
  local n
  n=$(grep -c '计数' load.log)
  kill -USR1 $load
  until [ "$(grep -c '计数' load.log)" -gt "$n" ]; do sleep 0.05; done
  grep '计数' load.log | tail -1 | awk '{print $3, $4, $5, $6}'
}
# report <段名> <开始计数> <结束计数>
report() {
  read -r a1 b1 c1 d1 <<< "$2"
  read -r a2 b2 c2 d2 <<< "$3"
  log "【$1】这一段：请求成功 $((a2 - a1))、失败 $((b2 - b1))；长流完整 $((c2 - c1))、断流 $((d2 - d1))"
}
swap="新工作进程已就绪，旧的交班"
F=src/cmd/rosetta/main.go
edit() { printf '%s\n' "$2" >> $F; log "改源码：$1"; }

sleep 5
s0=$(snap)
edit "第 1 段（正常排空）：加一行注释；构建缓存、模块缓存都是空的" "// 改动 1"
wait_for "$swap" 1 "第 1 段：换工作进程完成"
wait_for "工作进程退出" 1 "第 1 段：旧工作进程排空退出"
sleep 3
s1=$(snap); report "正常排空" "$s0" "$s1"
log "第 1 段编译各步：$(grep '后台编译完成' serve.log | tail -1 | grep -o 'steps="[^"]*"')"

cp $F "$H/main.go.good"
edit "第 2 段（编译失败）：写坏一个 Go 文件" "func broken( {"
wait_for "后台编译没成" 1 "第 2 段：编译失败，接着用旧的"
cp "$H/main.go.good" $F
log "改回能用的（源码哈希回到在跑的那一版）"
sleep 5
s2=$(snap); report "编译失败" "$s1" "$s2"

echo before > crash-worker
edit "第 3 段（就绪前失败）：加一行注释，新程序一起来就退出" "// 改动 3"
wait_for "新工作进程没起来，旧的接着干" 1 "第 3 段：新工作进程没报就绪就退出，旧的接着干"
sleep 3
s3=$(snap); report "就绪前失败" "$s2" "$s3"

echo after > crash-worker
edit "第 4 段（就绪后崩溃）：加一行注释，新程序报就绪 3 秒后被 kill -9" "// 改动 4"
wait_for "$swap" 2 "第 4 段：会崩的新工作进程已就绪"
wait_for "工作进程崩溃，退回上一份跑过的程序" 1 "第 4 段：新工作进程崩溃，主进程退回"
wait_for "msg=工作进程已就绪.*restart=true" 1 "第 4 段：退回的工作进程已就绪"
log "第 4 段回退：$(grep -E '工作进程崩溃，退回|msg=工作进程已就绪.*restart=true' serve.log | grep -o 'time=[^ ]*' | tr '\n' ' ')"
rm -f crash-worker
sleep 5
s4=$(snap); report "就绪后崩溃（含会崩的那个接班的 3 秒）" "$s3" "$s4"

edit "第 5 段（正常排空）：加一行注释" "// 改动 5"
wait_for "$swap" 3 "第 5 段：换工作进程完成"
sleep 8
s5=$(snap); report "正常排空（第二次）" "$s4" "$s5"

write_cfg 1s
sleep 3
edit "第 6 段（排空超时）：drain_timeout 改成 1 秒，加一行注释" "// 改动 6"
wait_for "$swap" 4 "第 6 段：换工作进程完成"
wait_for "等手上的请求和流到了上限" 1 "第 6 段：旧工作进程到点强关"
log "第 6 段强关：$(grep '等手上的请求和流到了上限' serve.log | tail -1 | grep -o 'left=[0-9]*')"
sleep 5
s6=$(snap); report "排空超时" "$s5" "$s6"
write_cfg 30m
sleep 3

cur=$(pgrep -P $serve -f 'serve cfg' | head -1)
log "第 7 段（卡死）：SIGSTOP 在接请求的工作进程 $cur"
kill -STOP "$cur"
wait_for "工作进程卡死，强杀" 1 "第 7 段：主进程发现心跳停了，强杀，退回"
wait_for "msg=工作进程已就绪.*restart=true" 2 "第 7 段：退回的工作进程已就绪"
log "第 7 段回退：$(grep -E '工作进程卡死，强杀|msg=工作进程已就绪.*restart=true' serve.log | tail -2 | grep -o 'time=[^ ]*' | tr '\n' ' ')"
sleep 8
s7=$(snap); report "卡死（含心跳超时的 10 秒）" "$s6" "$s7"

# 第 8 段：转换器卡死（设计稿 5.8、9.2）：源码副本里让 Codex 转换器见到请求头 X-Test-Stuck: 1 就死循环，编好换上；
# 发一个这样的请求，核心的看门狗 5 秒后报主进程 hung，主进程强杀这个工作进程、退回上一份程序。
C=src/conv/codex/conv.go
sed -i 's|^func (Converter) Build(in core.Input\[ir.Request\], a \*core.Attempt) (\*core.OutRequest, core.UpstreamReader\[ir.Event\], error) {$|&\n\tfor in.Raw.Header.Get("X-Test-Stuck") == "1" {\n\t}|' $C
grep -q 'X-Test-Stuck' $C || { log "第 8 段：没改成转换器"; exit 1; }
log "改源码：第 8 段（转换器卡死）：Codex 转换器见到 X-Test-Stuck: 1 就死循环"
# 压测很重时，新程序自检开数据库可能等不到锁（SQLITE_BUSY）而没过：最多再改 2 次注释重编。
n8=$(count "$swap")
for try in 1 2 3; do
  f8=$(count "后台编译没成")
  until [ "$(count "$swap")" -gt "$n8" ] || [ "$(count "后台编译没成")" -gt "$f8" ]; do sleep 0.2; done
  [ "$(count "$swap")" -gt "$n8" ] && break
  log "第 8 段：第 $try 次后台编译没成（$(grep '后台编译没成' serve.log | tail -1 | grep -o 'SQLITE_BUSY\|err="[^"]\{0,40\}')），再改一次注释"
  printf '// 第 8 段重编 %s\n' "$try" >> $F
done
log "第 8 段：换上会卡的程序"
sleep 3
s8a=$(snap)
curl -s -m 30 -o /dev/null -w '%{http_code}' -H "x-api-key: $(sed -n 2p key.txt)" -H 'X-Test-Stuck: 1' -H 'content-type: application/json' \
  -d '{"model":"gpt-x","max_tokens":10,"stream":true,"messages":[{"role":"user","content":"hi"}]}' http://127.0.0.1:18790/v1/messages > stuck.code &
stuck=$!
wait_for "工作进程报卡死" 1 "第 8 段：看门狗发现请求卡在转换器里，工作进程报主进程，主进程强杀"
wait_for "msg=工作进程已就绪.*restart=true" 3 "第 8 段：退回的工作进程已就绪"
log "第 8 段回退：$(grep -E '请求卡在转换器里|工作进程报卡死|msg=工作进程已就绪.*restart=true' serve.log | tail -3 | grep -o 'time=[^ ]*' | tr '\n' ' ')"
sleep 8
wait $stuck
log "第 8 段：卡住的那个请求回 $(cat stuck.code)（000 表示连接断了）"
s8=$(snap); report "转换器卡死（含看门狗的 5 秒）" "$s8a" "$s8"

log "停压测"
kill -INT $load
wait $load
log "压测总计：$(grep "请求：成功" load.log)"
log "主进程下的工作进程：$(pgrep -P $serve | tr '\n' ' ')"
kill -TERM $serve
wait $serve
log "主进程退出码 $?；还在跑的 rosetta：$(pgrep -f "$H/(rosetta|build/).* serve cfg" | tr '\n' ' ')"
