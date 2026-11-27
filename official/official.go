// Package official 手动查官方客户端的最新版（rosetta official check，名字暂定）：只报告，不改任何东西。
//
// rosetta 照官方客户端的某一版组装请求，那一版写在各转换器 official.yaml 的 client_version 里。
// 官方升级以后要重录样本、跑第四关、改 official.yaml（docs/host.md 第十八节）。这个包告诉人什么时候该做这件事：
// 每家查公开发布渠道的最新版，再读本机装的版本，和 rosetta 照的版本比。
//
// 去哪查是框架配置里的一张表（Source，rosetta.yaml 的 client_updates；没写用 Defaults）。命令行 rosetta official check
// 和管理网页插件页的“检查更新”用同一套（Check）；结果存进配置目录的 .official-check.json（Save），插件卡片读它显示“最新 x.y.z”。
// 不带任何号的令牌。只在人点的时候查，后台不查（11-25 用户定：后台不再定时同步版本号）。只提示，不自动升级。
package official

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"regexp"
	"strings"
	"text/tabwriter"
	"time"

	"rosetta/sdk/cred"
)

// Source 是一个官方客户端去哪查最新版（框架配置 rosetta.yaml 的 client_updates 的一行，名字暂定；用户 11-27 定：框架统一查，
// 插件不另声明）。Client 对上插件声明的模拟客户端名（reg.Plugin.Client），插件卡片按它显示“最新 x.y.z”。
// 例：{client: Codex, kind: github, url: https://api.github.com/repos/openai/codex/releases, prefix: rust-v, command: codex}。
type Source struct {
	Client string `yaml:"client" json:"client" jsonschema:"title=客户端"`
	// Kind：json 是 GET url、读回复的 version（npm 的 /latest、agy 自动更新的 manifest 都是这样）；
	// github 是 GitHub releases 接口（url 是 releases 地址，prefix 是 tag 前缀；照 sub2api）。
	Kind   string `yaml:"kind" json:"kind" jsonschema:"title=方式,enum=json:JSON 地址,enum=github:GitHub 发布"`
	URL    string `yaml:"url" json:"url" jsonschema:"title=地址"`
	Prefix string `yaml:"prefix" json:"prefix" jsonschema:"title=版本前缀"`
	// Command 是本机命令（rosetta official check 读本机装的版本用：<命令> --version）；网页的检查更新不用。
	Command string `yaml:"command" json:"command" jsonschema:"title=本机命令"`
}

// 查最新版的方式（Source.Kind）。
const (
	KindJSON   = "json"
	KindGitHub = "github"
)

// Defaults 是 rosetta.yaml 没写 client_updates 时用的表：
//   - Claude Code：npm 上 @anthropic-ai/claude-code 的 latest（官方 npm 安装方式装的就是它）。
//   - Codex：GitHub openai/codex 的 release，tag 前缀 rust-v（照 sub2api，以前执行器同步版本号也这样查）。
//   - agy：它自己自动更新查的 manifest。地址在 agy 程序字符串里（https://antigravity-cli-auto-updater-…run.app），
//     路径和回复照本机抓到的 agy 1.5.16 实际请求：GET /manifests/linux_amd64.json，回 {"version":"1.5.16","url":…,"sha512":…}
//     （testdata/private/official/agy/1.5.16/p-unset/plain/side/003-manifests_linux_amd64.json.*）。
var Defaults = []Source{
	{Client: "Claude Code", Kind: KindJSON, URL: "https://registry.npmjs.org/@anthropic-ai/claude-code/latest", Command: "claude"},
	{Client: "Codex", Kind: KindGitHub, URL: "https://api.github.com/repos/openai/codex/releases", Prefix: "rust-v", Command: "codex"},
	{Client: "agy", Kind: KindJSON, URL: "https://antigravity-cli-auto-updater-974169037036.us-central1.run.app/manifests/linux_amd64.json", Command: "agy"},
}

// Validate 查表的写法：客户端名不空、不重复；方式是 json 或 github；地址是 http(s)。
func Validate(sources []Source) error {
	seen := map[string]bool{}
	var errs []error
	for i, s := range sources {
		at := fmt.Sprintf("client_updates 第 %d 行", i+1)
		switch {
		case strings.TrimSpace(s.Client) == "":
			errs = append(errs, fmt.Errorf("%s：客户端不能为空", at))
		case seen[s.Client]:
			errs = append(errs, fmt.Errorf("%s：客户端 %s 重复", at, s.Client))
		}
		seen[s.Client] = true
		if s.Kind != KindJSON && s.Kind != KindGitHub {
			errs = append(errs, fmt.Errorf("%s：方式要是 %s 或 %s，不能是 %q", at, KindJSON, KindGitHub, s.Kind))
		}
		if !strings.HasPrefix(s.URL, "https://") && !strings.HasPrefix(s.URL, "http://") {
			errs = append(errs, fmt.Errorf("%s：地址要以 http:// 或 https:// 开头", at))
		}
	}
	return errors.Join(errs...)
}

// Latest 按 s 查官方最新正式版，写成 x.y.z。
func (s Source) Latest(ctx context.Context, client *http.Client) (string, error) {
	if s.Kind == KindGitHub {
		return LatestRelease(ctx, client, s.URL, s.Prefix)
	}
	return LatestJSON(ctx, client, s.URL)
}

// LatestJSON 查一个回 JSON 的地址，读 version。不是 x.y.z 就报错。例：npm 的 {仓库}/{包名}/latest、agy 的 manifest。
func LatestJSON(ctx context.Context, client *http.Client, u string) (string, error) {
	var body struct {
		Version string `json:"version"`
	}
	if err := cred.GetJSON(ctx, client, u, nil, &body); err != nil {
		return "", err
	}
	if !ValidVersion(body.Version) {
		return "", fmt.Errorf("%s 回的 version 是 %q，不是 x.y.z", u, body.Version)
	}
	return body.Version, nil
}

// ErrNotInstalled 是本机没装这个命令。
var ErrNotInstalled = errors.New("没装")

// versionRe 找输出里的第一个 x.y.z。例子：“2.1.332 (Claude Code)”“codex-cli 0.172.0”“1.5.16”。
var versionRe = regexp.MustCompile(`\b\d+\.\d+\.\d+\b`)

// localTimeout 是跑一次 <命令> --version 的上限。
const localTimeout = 10 * time.Second

// LocalVersion 读本机命令的版本：跑 <命令> --version，取输出里的第一个 x.y.z。PATH 里找不到命令时返回 ErrNotInstalled。
func LocalVersion(ctx context.Context, command string) (string, error) {
	path, err := exec.LookPath(command)
	if err != nil {
		return "", ErrNotInstalled
	}
	ctx, cancel := context.WithTimeout(ctx, localTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, "--version").Output()
	if err != nil {
		return "", fmt.Errorf("%s --version 失败：%w", command, err)
	}
	v := versionRe.FindString(string(out))
	if v == "" {
		return "", fmt.Errorf("%s --version 的输出里没有 x.y.z：%q", command, strings.TrimSpace(string(out)))
	}
	return v, nil
}

// Row 是表里的一行。
type Row struct {
	Name      string // 客户端名（Source.Client）
	Ours      string // rosetta 照的版本（official.yaml 的 client_version）
	Latest    string // 官方最新版；查不到时为空
	LatestErr string // 没有来源、或查失败的原因
	Local     string // 本机装的版本；没装、读不到时为空
	LocalErr  string // 没装、或读不到的原因
	Status    string
}

// 状态的写法。
const (
	StatusSame    = "一样"
	StatusBehind  = "落后：要重录样本"
	StatusAhead   = "比官方最新还新：核对 official.yaml"
	StatusUnknown = "不知道：查不到官方最新版"
)

// Deps 是 Check 用到的外部能力。测试换成假的。
type Deps struct {
	HTTP *http.Client               // 查发布渠道用；不带任何令牌
	Ours func(client string) string // rosetta 照的这个客户端的版本
	// Local 读本机版本（例 LocalVersion）；nil 时不读（管理网页的检查更新）。
	Local func(ctx context.Context, command string) (string, error)
}

// Check 按 sources 查每个客户端，一个客户端一行，顺序同 sources。某一家查失败只记在它那一行。
func Check(ctx context.Context, sources []Source, d Deps) []Row {
	rows := make([]Row, 0, len(sources))
	for _, s := range sources {
		r := Row{Name: s.Client, Ours: d.Ours(s.Client)}
		if v, err := s.Latest(ctx, d.HTTP); err != nil {
			r.LatestErr = err.Error()
		} else {
			r.Latest = v
		}
		switch {
		case d.Local == nil:
		case s.Command == "":
			r.LocalErr = ErrNotInstalled.Error()
		default:
			if v, err := d.Local(ctx, s.Command); err != nil {
				r.LocalErr = err.Error()
			} else {
				r.Local = v
			}
		}
		r.Status = status(r)
		rows = append(rows, r)
	}
	return rows
}

// status 比 rosetta 照的版本和官方最新版。本机装的比照的新时也提一句：可以用本机的录。
func status(r Row) string {
	if r.Latest == "" {
		if r.Local != "" && CompareVersions(r.Local, r.Ours) > 0 {
			return StatusUnknown + "（本机 " + r.Local + " 比照的新）"
		}
		return StatusUnknown
	}
	switch CompareVersions(r.Ours, r.Latest) {
	case 0:
		return StatusSame
	case 1:
		return StatusAhead
	}
	if r.Local == "" || CompareVersions(r.Local, r.Latest) < 0 {
		return StatusBehind + "（本机要先升到 " + r.Latest + "）"
	}
	return StatusBehind
}

// Print 打印表，查失败的原因列在表下面。
func Print(w io.Writer, rows []Row) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "上游\trosetta 照的\t官方最新\t本机装的\t状态")
	for _, r := range rows {
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", r.Name, r.Ours, cell(r.Latest, r.LatestErr), cell(r.Local, r.LocalErr), r.Status)
	}
	_ = tw.Flush()
	for _, r := range rows {
		if r.LatestErr != "" {
			_, _ = fmt.Fprintf(w, "%s 查官方最新版失败：%s\n", r.Name, r.LatestErr)
		}
		if r.LocalErr != "" && r.LocalErr != ErrNotInstalled.Error() {
			_, _ = fmt.Fprintf(w, "%s 读本机版本失败：%s\n", r.Name, r.LocalErr)
		}
	}
}

// cell 是一格：有值写值；没装照写；别的失败写“失败”（原因列在表下面）。
func cell(v, errText string) string {
	switch {
	case v != "":
		return v
	case errText == ErrNotInstalled.Error():
		return errText
	}
	return "失败"
}
