package official

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"rosetta/sdk/cred"
)

// 查 GitHub 上最新正式版的约定照 sub2api（openai_codex_version_sync_service.go、claude_code_version_sync_service.go 两份一样）：
// 只认 tag 前缀对、不是草稿、不是预发布、版本号是纯 x.y.z 的；latest 不是这样的版本时，回退扫最近 30 个版本取最大的。
const releasesPerPage = 30

// release 是 GitHub releases 接口回复里用到的字段。
type release struct {
	TagName    string `json:"tag_name"`
	Draft      bool   `json:"draft"`
	Prerelease bool   `json:"prerelease"`
}

// LatestRelease 查 GitHub 上最新的正式版本号。base 是 releases 地址（例如 https://api.github.com/repos/openai/codex/releases），
// prefix 是 tag 前缀（例如 rust-v）。先查 {base}/latest，不合要求再扫 {base}?per_page=30。
func LatestRelease(ctx context.Context, client *http.Client, base, prefix string) (string, error) {
	var latest release
	errLatest := cred.GetJSON(ctx, client, base+"/latest", nil, &latest)
	if errLatest == nil {
		if v := stableVersion(latest, prefix); v != "" {
			return v, nil
		}
	}
	var list []release
	if err := cred.GetJSON(ctx, client, fmt.Sprintf("%s?per_page=%d", base, releasesPerPage), nil, &list); err != nil {
		return "", errors.Join(errLatest, err)
	}
	best := ""
	for _, r := range list {
		if v := stableVersion(r, prefix); v != "" && (best == "" || CompareVersions(v, best) > 0) {
			best = v
		}
	}
	if best == "" {
		return "", fmt.Errorf("最近 %d 个版本里没有 %s 开头的正式版", releasesPerPage, prefix)
	}
	return best, nil
}

// stableVersion 取正式版的版本号；不是正式版时返回空串。例子：前缀 rust-v，rust-v0.171.0 → 0.171.0。
func stableVersion(r release, prefix string) string {
	v, ok := strings.CutPrefix(strings.TrimSpace(r.TagName), prefix)
	if !ok || r.Draft || r.Prerelease || !ValidVersion(v) {
		return ""
	}
	return v
}

// ValidVersion 报告 s 是不是 x.y.z 写法（三段纯数字）。
func ValidVersion(s string) bool {
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return false
	}
	for _, p := range parts {
		if _, err := strconv.ParseUint(p, 10, 32); err != nil {
			return false
		}
	}
	return true
}

// CompareVersions 比两个 x.y.z 版本号：a 高返回 1，低返回 -1，一样返回 0。
// 写法不对的段当 0；调用方先用 ValidVersion 查。
func CompareVersions(a, b string) int {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := range max(len(pa), len(pb)) {
		var x, y uint64
		if i < len(pa) {
			x, _ = strconv.ParseUint(pa[i], 10, 32)
		}
		if i < len(pb) {
			y, _ = strconv.ParseUint(pb[i], 10, 32)
		}
		switch {
		case x > y:
			return 1
		case x < y:
			return -1
		}
	}
	return 0
}
