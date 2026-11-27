// convgen 生成上游转换器的登记表 app/registry_gen.go（约定见 rosetta/sdk/llm/reg，生成器在 rosetta/convgen）。
//
// 用法：在仓库根目录 go run ./cmd/convgen [源码目录，默认 .]。加、删、改名转换器以后跑一次，把生成的文件一起提交。
// 不合约定时不写文件，报出哪个包哪个变量缺什么，退出码 1。
package main

import (
	"fmt"
	"os"

	"rosetta/convgen"
)

func main() {
	root := "."
	if len(os.Args) > 1 {
		root = os.Args[1]
	}
	if err := convgen.Write(root); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
