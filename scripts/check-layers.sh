#!/usr/bin/env bash
# 包分层检查（设计稿 plan-core-sdk.md 4.2；SDK 的边界见 docs/sdk.md）。按 go list 列出依赖（不含测试文件），出现不许的包就失败：
#   sdk/...    SDK 是单独的 Go 模块 rosetta/sdk（sdk/go.mod），只许标准库、SDK 自己，和第三方白名单
#              go.yaml.in/yaml/v3、santhosh-tekuri/jsonschema（连它用的 x/text）、klauspost/compress（sdk/zstd）。
#              不许导入主模块 rosetta 的任何包（模块之间也不许：sdk/go.mod 里不 require rosetta）。
#   sdk/convert 转换器和核心之间的协议：只许标准库，和 sdk/netguard（测试只准连本机的保护，也只用标准库；所有转换器的测试程序靠它链接保护）。
#   core       只许标准库、sdk/convert、sdk/netguard（拨号的唯一入口），和第三方白名单 golang.org/x/net、go.yaml.in/yaml/v3、github.com/refraction-networking/utls
#              （TLS 档案按官方客户端写 ClientHello，设计稿第十一节“以后再做”的 T 系列，11-24 做；连它自己用的
#              andybalholm/brotli、klauspost/compress（证书压缩）、golang.org/x/crypto、x/sys、x/text（x/net/idna 用））。
#              核心也直接用 andybalholm/brotli 解 br 回复体（11-24 用户批：utls 本来就依赖它，不多引依赖；照官方 Claude Code 报 br）。
#   转换器       conv/{anthropic,codex,antigravity,deepseek,minimax,zai,moonshot,aliyun}、executor/{anthropic,openai,google,deepseek,apikey}：直接导入的 rosetta 包
#              只许 SDK（rosetta/sdk/...）。不许 store、account、auth、config、app、core 和别的框架包。
#              暂时允许同一个转换器的执行器导入自己的转换器（converter_pairs；合成一个转换器包以后删）。
#   转换器     conv/... 另有标准库白名单（9.2）：只许下面 std_ok 里的；别的（os、net、unsafe、reflect、runtime 等）一律拦。
#             额度适配器（订阅套餐查额度，v4-presets）要用 HTTP 和进程内 token 缓存，白名单加了 context、io、net/http、net/url、regexp、sync、crypto/hmac、crypto/rand。
#             crypto/md5 是 MiniMax Code matrix 账号接口签名协议要用的（官方客户端就是 MD5），不是做安全哈希。
# 比设计稿 9.2 多两个：encoding/json（中间格式的工具参数是 json.RawMessage，转换器要用它的类型和 Valid、Unmarshal，不做 IO）；
# embed（第 1 层默认值 official.yaml 用 go:embed 编进程序，设计稿 6.4；编译时读，运行时不做 IO）。
# 要状态码文字、HTTP 日期用 convert.StatusText、convert.ParseTime；schema 缓存用 sdk/llm/schema.Cache；零复制写字符串用 sdk/jsonw。
# 用法：scripts/check-layers.sh；check.sh 调它。
set -uo pipefail
cd "$(dirname "$0")/.."

fail=0

# deps <目录> <包模式> 在目录所在的模块里列出这些包的全部依赖（每行一个导入路径，不含自己的测试依赖）。
deps() { (cd "$1" && go list -deps -f '{{if not .Standard}}{{.ImportPath}}{{end}}' "$2" 2>/dev/null | sort -u); }

check() { # check <层名> <目录> <包模式> <允许的正则>
  local name=$1 dir=$2 pat=$3 allow=$4 bad
  bad=$(deps "$dir" "$pat" | grep -Ev "$allow" || true)
  if [[ -n "$bad" ]]; then
    echo "$name 导入了不许的包："
    echo "$bad" | sed 's/^/  /'
    fail=1
  fi
}

core_tp='golang.org/x/net(/.*)?|go.yaml.in/yaml/v3|github.com/refraction-networking/utls(/.*)?|github.com/andybalholm/brotli(/.*)?|github.com/klauspost/compress(/.*)?|golang.org/x/crypto(/.*)?|golang.org/x/sys(/.*)?|golang.org/x/text(/.*)?'
check core . ./core "^(rosetta/core|rosetta/sdk/convert|rosetta/sdk/netguard|$core_tp)$"
check sdk/convert sdk ./convert "^rosetta/sdk/(convert|netguard)$"
# santhosh-tekuri/jsonschema 自己用 golang.org/x/text（错误文字的本地化），跟着它进白名单。
check sdk sdk ./... "^(rosetta/sdk(/.*)?|go.yaml.in/yaml/v3|github.com/santhosh-tekuri/jsonschema(/.*)?|golang.org/x/text(/.*)?|github.com/klauspost/compress(/.*)?)$"
if grep -n 'rosetta ' sdk/go.mod | grep -v '^1:module'; then
  echo "sdk/go.mod 引用了主模块 rosetta（SDK 不许依赖框架）"
  fail=1
fi

# 转换器：只看每个转换器包自己的直接导入（不含测试文件）。
converters='./conv/anthropic ./conv/codex ./conv/antigravity ./conv/deepseek ./conv/minimax ./conv/zai ./conv/moonshot ./conv/aliyun ./conv/claudecode ./conv/codexcli ./conv/antigravitycli ./executor/anthropic ./executor/openai ./executor/google ./executor/deepseek ./executor/apikey'
# 暂时允许的“转换器 → 同一转换器的另一半”（执行器和转换器还没合成一个包；deepseek 的 Claude 格式拉模型清单用 anthropic 执行器的翻页）。
converter_pairs=' rosetta/executor/anthropic>rosetta/conv/anthropic rosetta/executor/google>rosetta/conv/antigravity rosetta/executor/openai>rosetta/conv/codex '
for p in $(go list $converters); do
  for imp in $(go list -f '{{join .Imports "\n"}}' "$p"); do
    case "$imp" in
      rosetta/sdk/*) ;;
      rosetta/*)
        if [[ "$converter_pairs" != *" $p>$imp "* ]]; then
          echo "转换器 $p 导入了 $imp（转换器只许导入 SDK：rosetta/sdk/...）"
          fail=1
        fi ;;
    esac
  done
done

# 转换器：标准库白名单、不许第三方包。
std_ok='^(bytes|strings|strconv|unicode(/.*)?|encoding/base64|encoding/hex|encoding/json|crypto/sha256|crypto/hmac|crypto/md5|crypto/rand|math|slices|maps|sort|errors|fmt|time|embed|context|io|net/http|net/url|regexp|sync)$'
for p in $(go list ./conv/... 2>/dev/null); do
  for imp in $(go list -f '{{join .Imports "\n"}}' "$p"); do
    case "$imp" in
      rosetta/*) ;; # 上面查过
      *.*/*)
        echo "转换器 $p 导入了第三方包 $imp"
        fail=1 ;;
      *)
        if [[ ! "$imp" =~ $std_ok ]]; then
          echo "转换器 $p 用了标准库 $imp（不在 9.2 的白名单里）"
          fail=1
        fi ;;
    esac
  done
done
for p in $(go list ./conv/... 2>/dev/null); do
  case " $converters " in *" ./${p#rosetta/} "*) continue ;; esac
  echo "conv 下多了包 $p：转换器包要加进本脚本的 converters"
  fail=1
done

# 请求类别（llm.Class*，应用层的概念）：核心、SDK 的通用部分只转交字符串，不许出现类别的名字（查只有类别才用的三个：main、title、summary
# 太常见，不查）
if grep -rnE 'quota_probe|followup|subagent' --include=*.go ./core ./sdk --exclude-dir=llm --exclude-dir=format | grep -v '_test.go:'; then
  echo "核心、SDK 的通用部分里出现了请求类别的名字（类别归 sdk/llm）"
  fail=1
fi

if [[ $fail -ne 0 ]]; then
  echo "包分层检查没通过"
  exit 1
fi
echo "包分层检查通过"
