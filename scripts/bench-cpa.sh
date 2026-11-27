#!/usr/bin/env bash
# 和 CPA 对比请求转换速度（docs/host.md 第十七节）。
#
# 口径相同：60 个抓包（testdata/private/cap/），每个跑 10 遍取最快，再取中位数和最大值。
#   - CPA：ConvertClaudeRequestToCodex("gpt-5.5", body, true)。
#   - rosetta：解析 + claude 解码 + responses 生成（Codex 吃的格式），报两行：
#       缓存已热（codec/perf_test.go 的 TestConvertSpeed）：从第 2 遍起工具 schema 都命中缓存。
#       缓存是冷的（codec/responses/perf_test.go 的 TestColdConvertSpeed）：每遍先清空 schema 缓存。CPA 没有这个缓存。
# 两边做的事不完全一样：CPA 还处理联网搜索工具、system 里附带的工具，用正则缩短工具名，
# 删含 \p{…} 的 pattern；rosetta 不做最后这件（docs/host.md 17.5）。
# CPA 那边临时放一个测试文件，跑完就删，不留改动。
# 没有 CPA 源码或私有抓包时跳过并说明，返回 0。
# CPA 源码位置用环境变量 CPA_SRC 给（CLIProxyAPI 仓库的根目录）；没给就跳过。
set -uo pipefail
cd "$(dirname "$0")/.."
root="$(pwd)"
cpa="${CPA_SRC:-}"
pkg="$cpa/internal/translator/codex/claude"
caps="$root/testdata/private/cap"

if [[ ! -d "$pkg" ]]; then
  echo "没有 CPA 源码（$pkg），跳过对比"
  exit 0
fi
if ! ls "$caps"/*.json >/dev/null 2>&1; then
  echo "没有私有抓包（$caps），跳过对比"
  exit 0
fi

tmp="$pkg/zz_rosetta_bench_test.go"
if [[ -e "$tmp" ]]; then
  echo "临时文件已经存在（$tmp），不覆盖，先手动删掉"
  exit 1
fi
trap 'rm -f "$tmp"' EXIT
cat >"$tmp" <<'GO'
package claude

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"
)

func TestZZRosettaCaptures(t *testing.T) {
	files, _ := filepath.Glob(filepath.Join(os.Getenv("ROSETTA_CAP_DIR"), "*.json"))
	sort.Strings(files)
	var best []time.Duration
	for _, f := range files {
		body, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		b := time.Duration(1<<63 - 1)
		for range 10 {
			t0 := time.Now()
			if _, err := ConvertClaudeRequestToCodex("gpt-5.5", body, true); err != nil {
				t.Fatal(err)
			}
			b = min(b, time.Since(t0))
		}
		best = append(best, b)
	}
	sort.Slice(best, func(i, j int) bool { return best[i] < best[j] })
	fmt.Printf("CPA_RESULT %d %.2f %.2f\n", len(best),
		float64(best[len(best)/2].Nanoseconds())/1e6, float64(best[len(best)-1].Nanoseconds())/1e6)
}
GO

cpa_line="$(cd "$cpa" && ROSETTA_CAP_DIR="$caps" go test ./internal/translator/codex/claude/ -run TestZZRosettaCaptures -count=1 -v 2>&1 | grep '^CPA_RESULT')"
rm -f "$tmp"
if [[ -z "$cpa_line" ]]; then
  echo "CPA 的测试没跑出结果"
  exit 1
fi
ros="$(ROSETTA_PERF=1 go test ./codec/ -run TestConvertSpeed -count=1 -v 2>&1)"
ros_line="$(grep '请求转换（解码+生成）' <<<"$ros")"
if [[ -z "$ros_line" ]]; then
  echo "rosetta 的测试没跑出结果："
  echo "$ros"
  exit 1
fi
cold="$(ROSETTA_PERF=1 go test ./codec/responses/ -run TestColdConvertSpeed -count=1 -v 2>&1)"
cold_line="$(grep '请求转换（缓存是冷的）中位数' <<<"$cold")"
if [[ -z "$cold_line" ]]; then
  echo "rosetta 冷缓存的测试没跑出结果："
  echo "$cold"
  exit 1
fi
read -r _ n cpa_med cpa_max <<<"$cpa_line"
med() { sed -E 's/.*中位数 ([0-9.]+).*/\1/' <<<"$1"; }
mx() { sed -E 's/.*最大 ([0-9.]+).*/\1/' <<<"$1"; }
echo "请求转换，$n 个抓包，每个 10 遍取最快；平均负载 $(cut -d' ' -f1-3 /proc/loadavg)"
echo "| 谁 | 中位数（毫秒） | 最大（毫秒） |"
echo "|---|---|---|"
echo "| CPA ConvertClaudeRequestToCodex | $cpa_med | $cpa_max |"
echo "| rosetta 解码 + 生成，缓存已热 | $(med "$ros_line") | $(mx "$ros_line") |"
echo "| rosetta 解码 + 生成，缓存是冷的 | $(med "$cold_line") | $(mx "$cold_line") |"
echo "rosetta 分项："
printf '%s\n%s\n' "$ros" "$cold" | grep -E '解码 |生成 |合成请求' | sed -E 's/^ *perf_test.go:[0-9]+: */  /'
echo "注意：两边做的事不完全一样，见脚本开头的说明。"
