#!/usr/bin/env bash
# 管理网页的端到端检查（暂定名）：编出带网页的 rosetta，再跑 web/e2e/run.mjs：
# 起假上游和 rosetta（端口 18810-18812）→ 无头浏览器登录管理网页 → 建 key → 用 key 发一条 /v1/messages（假上游回）
# → 请求记录里看到这一条；顺带把每一页和几个弹窗点一遍，打印看到的错误，存截图。全程合成数据，不连真上游。
#
# 浏览器：环境变量 E2E_BROWSER 给路径（Chrome、Chromium、Edge 都行）；默认用 WSL 里 Windows 的 Edge。
# 截图：E2E_SHOTS 给目录；不给时放在临时目录，成功后连临时目录一起删（E2E_KEEP=1 留着）。
# 不重新编译：E2E_NO_BUILD=1（用已有的 ./rosetta）。
set -euo pipefail
cd "$(dirname "$0")/.."

if [[ -z "${E2E_NO_BUILD:-}" ]]; then
  scripts/build.sh
fi
if [[ ! -d web/node_modules/playwright-core ]]; then
  (cd web && npm ci)
fi
exec node web/e2e/run.mjs
