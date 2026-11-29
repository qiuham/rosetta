// Package buildinfo 是这个程序的版本号和装法。命令行（rosetta version）、日志和管理网页（版本号、检查更新）都用它。
package buildinfo

import (
	_ "embed"
	"os"
	"regexp"
	"strings"
)

// versionText 是版本号（例 v0.1.0）。仓库里是 dev；发布（.github/workflows/release.yml）和构建镜像（Dockerfile）时
// 先把版本号写进 version.txt 再编译。写在源码里而不是 -ldflags：容器里装插件后重新编译（docs/compile.md）用的是同一份源码，
// 编出来的程序版本号不丢。
//
//go:embed version.txt
var versionText string

// Version 是这个程序的版本号，例 v0.1.5；main 分支的镜像是 git describe 的结果，例 v0.1.5-3-g1a2b3c4；
// version.txt 是空的时候是 dev。
func Version() string {
	if v := strings.TrimSpace(versionText); v != "" {
		return v
	}
	return "dev"
}

// 装法（Install 的值）。照 sub2api 的 build_type（source、release），多一种 docker：镜像里的程序不能自己换，
// 要换镜像（docker compose pull）。
const (
	InstallRelease = "release" // GitHub Release 的程序包：能在网页上一键更新、回退
	InstallDocker  = "docker"  // Docker 镜像（Dockerfile 设环境变量 ROSETTA_INSTALL=docker）
	InstallSource  = "source"  // 自己从源码编的（版本号是 dev 或不是正式的 vX.Y.Z）：用 git pull 更新
)

var release = regexp.MustCompile(`^v\d+\.\d+\.\d+$`)

// Install 是这个程序的装法：镜像里是 docker；版本号是正式的 vX.Y.Z 是 release；别的是 source。
func Install() string {
	switch {
	case os.Getenv("ROSETTA_INSTALL") == InstallDocker:
		return InstallDocker
	case release.MatchString(Version()):
		return InstallRelease
	default:
		return InstallSource
	}
}
