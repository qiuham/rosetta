package main

import (
	_ "embed"
	"strings"
)

// versionText 是版本号（例 v0.1.0）。仓库里是 dev；发布（.github/workflows/release.yml）和构建镜像（Dockerfile）时
// 先把标签写进 version.txt 再编译。写在源码里而不是 -ldflags：容器里装插件后重新编译（docs/compile.md）用的是同一份源码，
// 编出来的程序版本号不丢。
//
//go:embed version.txt
var versionText string

// version 是这个程序的版本号；version.txt 是空的时候是 dev。
func version() string {
	if v := strings.TrimSpace(versionText); v != "" {
		return v
	}
	return "dev"
}
