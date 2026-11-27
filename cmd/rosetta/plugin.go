package main

import (
	"cmp"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"rosetta/app"
	"rosetta/devkit"
)

// pluginCmd 是插件开发者的命令（v4-devkit，名字暂定；docs/plugin-dev.md）：
//
//	rosetta plugin new <名字> [--dir 目录] [--sdk SDK 目录]   生成插件骨架
//	rosetta plugin pack <目录> [-o 输出的 zip]                打成能上传的 zip（照上传的规矩查）
func pluginCmd(args []string) error {
	if len(args) == 0 {
		return errUsage
	}
	flags, pos, err := splitFlags(args[1:], map[string]bool{"--dir": true, "--sdk": true, "-o": true})
	if err != nil {
		return err
	}
	switch args[0] {
	case "new":
		if len(pos) != 1 {
			return errUsage
		}
		return pluginNew(os.Stdout, pos[0], flags["--dir"], flags["--sdk"])
	case "pack":
		if len(pos) != 1 {
			return errUsage
		}
		return pluginPack(os.Stdout, pos[0], flags["-o"])
	}
	return errUsage
}

// splitFlags 分开“--名字 值”和位置参数；只认 known 里的名字。
func splitFlags(args []string, known map[string]bool) (map[string]string, []string, error) {
	flags := map[string]string{}
	var pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "-") {
			pos = append(pos, a)
			continue
		}
		if !known[a] || i+1 >= len(args) {
			return nil, nil, fmt.Errorf("不认识的参数 %s（或缺值）", a)
		}
		flags[a] = args[i+1]
		i++
	}
	return flags, pos, nil
}

func pluginNew(w io.Writer, name, dir, sdk string) error {
	dir = cmp.Or(dir, name)
	if sdk == "" {
		sdk = os.Getenv("ROSETTA_SDK")
	}
	if sdk == "" {
		var err error
		if sdk, err = devkit.FindSDK("."); err != nil {
			return err
		}
	}
	if err := devkit.New(dir, name, sdk); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(w, "生成了插件 %s：%s（SDK 用 %s）\n接着：cd %s && go test ./... && go run ./dev fake；说明见 README.md\n", name, dir, sdk, dir)
	return nil
}

func pluginPack(w io.Writer, dir, out string) error {
	p, err := app.PackPlugin(dir)
	if err != nil {
		return err
	}
	out = cmp.Or(out, p.Version.Plugin+".zip")
	if err := os.WriteFile(out, p.Zip, 0o644); err != nil {
		return err
	}
	abs, _ := filepath.Abs(out)
	_, _ = fmt.Fprintf(w, "打好了 %s：插件 %s，转换器 %s，版本 %s，%d 个文件，%d 字节\n", abs, p.Version.Plugin,
		strings.Join(p.Version.Converters, "、"), p.Version.ID, p.Version.Files, len(p.Zip))
	if len(p.Skipped) > 0 {
		_, _ = fmt.Fprintf(w, "没打进去（开发用）：%s\n", strings.Join(p.Skipped, "、"))
	}
	if p.Replace {
		_, _ = fmt.Fprintf(w, "这个程序里已经有插件 %s：上传时网页会问要不要替换\n", p.Version.Plugin)
	}
	_, _ = fmt.Fprintln(w, "上传：管理网页“插件”页点“安装插件”，选这个文件")
	return nil
}
