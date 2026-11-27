#!/usr/bin/env bash
# 编出带管理网页的 rosetta：先构建网页（web/ → admin/dist/app），再 go build。
# 网页的依赖没装时先 npm ci（npm 用默认源）。编出的程序是仓库根的 ./rosetta。
set -euo pipefail
cd "$(dirname "$0")/.."

if [[ ! -d web/node_modules ]]; then
  (cd web && npm ci)
fi
(cd web && npm run build)
go build -o rosetta ./cmd/rosetta
echo "编好了：./rosetta（管理网页在 /admin/）"
