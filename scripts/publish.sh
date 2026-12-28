#!/usr/bin/env bash
# 发一个版本到公开仓库（用户 11-27 定：公开仓库只放干净提交，不带开发历史）。
#
# 用法：scripts/publish.sh <版本，例 v0.1.0> [--dry-run]
#
# 做的事：
#   1. 取公开仓库的 main（不加 remote，取到 refs/publish/main）。
#   2. 把本地 main 现在的代码做成一个提交，父提交是公开仓库的 main：公开仓库一个版本一个提交。
#   3. 这一版改了什么：本地 main 上，从“代码和公开仓库上次一样的那个提交”到现在的提交标题，写进提交说明和标签说明。
#      标签说明就是 GitHub Release 的说明（.github/workflows/release.yml）。
#   4. 打带说明的标签 <版本>，把提交和标签推上去。推上去以后 image.yml 构建镜像，release.yml 建 Release。
# 作者、打标签的人用 GitHub 的隐私邮箱（<编号>+<登录名>@users.noreply.github.com，从 gh 取），不用本机 git 配置的邮箱。
# 环境变量：PUBLISH_REPO（默认 qiuham/rosetta）；PUBLISH_NAME、PUBLISH_EMAIL（不用 gh 时自己给）。
# --dry-run：只打印要推的提交说明，不推，不留标签。
set -euo pipefail
cd "$(dirname "$0")/.."

ver=${1:-}
dry=${2:-}
if [[ ! $ver =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$ ]] || [[ -n $dry && $dry != --dry-run ]]; then
  echo "用法：scripts/publish.sh <版本，例 v0.1.0> [--dry-run]" >&2
  exit 2
fi
repo=${PUBLISH_REPO:-qiuham/rosetta}
url="https://github.com/$repo.git"

[[ $(git branch --show-current) == main ]] || { echo "要在 main 上发" >&2; exit 1; }
if ! git diff --quiet || ! git diff --cached --quiet; then
  echo "有没提交的改动，先提交" >&2
  exit 1
fi
git rev-parse -q --verify "refs/tags/$ver" >/dev/null && { echo "本地已有标签 $ver" >&2; exit 1; }
if git ls-remote --exit-code --tags "$url" "refs/tags/$ver" >/dev/null 2>&1; then
  echo "公开仓库已有标签 $ver" >&2; exit 1
fi

name=${PUBLISH_NAME:-}
email=${PUBLISH_EMAIL:-}
if [[ -z $name || -z $email ]]; then
  read -r id login < <(gh api user --jq '"\(.id) \(.login)"')
  name=$login
  email="$id+$login@users.noreply.github.com"
fi
export GIT_AUTHOR_NAME=$name GIT_COMMITTER_NAME=$name GIT_AUTHOR_EMAIL=$email GIT_COMMITTER_EMAIL=$email

tree=$(git rev-parse 'main^{tree}')
parent=""
if git fetch -q "$url" "+refs/heads/main:refs/publish/main" 2>/dev/null; then
  parent=$(git rev-parse refs/publish/main)
fi

# 上次公开的代码对应本地 main 上的哪个提交：代码（树）一样的最近一个。
since=""
if [[ -n $parent ]]; then
  ptree=$(git rev-parse "$parent^{tree}")
  since=$(git log --format='%H %T' main | awk -v t="$ptree" '$2 == t {print $1; exit}' || true)
fi
if [[ -z $parent ]]; then
  notes="首个公开版本。"
elif [[ -z $since ]]; then
  echo "本地 main 上找不到和公开仓库代码一样的提交，算不出这一版改了什么" >&2
  exit 1
else
  notes=$(git log --no-merges --reverse --format='- %s' "$since..main")
  [[ -n $notes ]] || notes="代码和上一版一样。"
fi
msg="rosetta $ver

$notes"

if [[ -n $parent && $(git rev-parse "$parent^{tree}") == "$tree" ]]; then
  commit=$parent # 代码没变：只打标签
else
  commit=$(git commit-tree "$tree" ${parent:+-p "$parent"} -m "$msg")
fi

echo "要推的提交 $commit（父提交 ${parent:-无}），说明："
echo "$msg"
if [[ $dry == --dry-run ]]; then
  echo "（--dry-run：没推）"
  exit 0
fi

git tag -a "$ver" "$commit" -m "$msg"
git push "$url" "$commit:refs/heads/main" "refs/tags/$ver"
git update-ref refs/publish/main "$commit"
echo "推好了：https://github.com/$repo/releases/tag/$ver（Release 和镜像几分钟后由 GitHub Actions 建好）"
