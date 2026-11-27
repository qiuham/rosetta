package app

import (
	"archive/zip"
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"rosetta/admin"
)

// 打包插件（rosetta plugin pack，v4-devkit，名字暂定）：把开发中的插件目录打成能在管理网页上传的 zip，打之前照上传的规矩查一遍
// （同一套函数：checkLayout、stage 里的导入白名单和登记检查），上传时不会再因为这些被拒。

// packSkip 是开发用、不打进包的：开发用的 go.mod、go.sum、go.work（上传不许带，rosetta 用自己的依赖断网编译），
// 调试宿主和假上游 dev/，点开头的文件和目录（.git、编辑器的文件）。
func packSkip(rel string, dir bool) bool {
	base := path.Base(rel)
	switch {
	case strings.HasPrefix(base, "."):
		return true
	case dir && rel == "dev":
		return true
	case !dir && !strings.Contains(rel, "/") && slices.Contains([]string{"go.mod", "go.sum", "go.work", "go.work.sum"}, base):
		return true
	}
	return false
}

// Packed 是打包的结果。
type Packed struct {
	Zip     []byte
	Version admin.PluginVersion // 插件名、转换器、版本号（同上传后的版本号）
	Skipped []string            // 没打进去的（开发用的文件和目录）
	Replace bool                // 这个程序里已经有同类型的插件：上传时网页会问要不要替换
}

// PackPlugin 打包插件目录 dir：收文件（去掉 packSkip 的）→ 照上传的规矩查 → 写成 zip（文件按路径排好，修改时刻固定，同样的内容打出同样的包）。
// 第三方依赖按正在跑的 rosetta 程序带的模块查（上传时按源码目录的 go.mod 查，正常是同一套）。
func PackPlugin(dir string) (*Packed, error) {
	p := &Packed{}
	files, skipped, err := collect(dir)
	if err != nil {
		return nil, err
	}
	p.Skipped = skipped
	slices.SortFunc(files, func(a, b srcFile) int { return strings.Compare(a.name, b.name) })
	if err := checkLayout(files); err != nil {
		return nil, err
	}
	var total int64
	for _, f := range files {
		total += int64(len(f.data))
	}
	if len(files) > maxPluginFiles || total > maxPluginBytes {
		return nil, badPkg("太大：最多 %d 个文件、解开后 %d MB", maxPluginFiles, maxPluginBytes>>20)
	}
	tmp, err := os.MkdirTemp("", "rosetta-pack-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	mod, deps := buildDeps()
	if p.Version, err = stage(tmp, files, mod, deps); err != nil {
		return nil, err
	}
	if p.Version.PluginVersion == "" {
		return nil, badPkg("缺插件元数据：reg.Plugin 的 Version（插件自己的版本，例 \"1.0.0\"）要写成不空的字符串")
	}
	if err := convClash(p.Version); err != nil {
		return nil, err
	}
	_, p.Replace = plugins[p.Version.Plugin]
	if p.Zip, err = zipFiles(files); err != nil {
		return nil, err
	}
	if len(p.Zip) > admin.MaxPluginUpload {
		return nil, badPkg("压缩后 %d 字节，超过上传上限 %d MB", len(p.Zip), admin.MaxPluginUpload>>20)
	}
	return p, nil
}

// collect 收插件目录里要打进包的文件（去掉 packSkip 的），返回文件和去掉的路径。
func collect(dir string) ([]srcFile, []string, error) {
	var files []srcFile
	var skipped []string
	err := filepath.WalkDir(dir, func(fp string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, fp)
		if err != nil || rel == "." {
			return err
		}
		rel = filepath.ToSlash(rel)
		if packSkip(rel, d.IsDir()) {
			skipped = append(skipped, rel)
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return badPkg("%s 不是普通文件（不许软链接）", rel)
		}
		b, err := os.ReadFile(fp)
		if err != nil {
			return err
		}
		files = append(files, srcFile{name: rel, data: b})
		return nil
	})
	if err == nil && len(files) == 0 {
		err = badPkg("%s 里没有文件", dir)
	}
	return files, skipped, err
}

// convClash 查转换器名没和这个程序里别的插件的撞（上传时按插件目录查，见 admit）。
func convClash(v admin.PluginVersion) error {
	for _, c := range v.Converters {
		if e, ok := convByName[c]; ok && e.Plugin != v.Plugin {
			return conflict("转换器名 %s 和插件 %s 的重名：换一个名字", c, e.Plugin)
		}
	}
	return nil
}

// buildDeps 是正在跑的程序的模块路径和它带的第三方模块。
func buildDeps() (string, []string) {
	bi, ok := debug.ReadBuildInfo()
	if !ok || bi.Main.Path == "" {
		return "rosetta", nil
	}
	var deps []string
	for _, d := range bi.Deps {
		deps = append(deps, d.Path)
	}
	return bi.Main.Path, deps
}

// packTime 是包里每个文件的修改时刻：固定，同样的内容打出同样的字节。
var packTime = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func zipFiles(files []srcFile) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, f := range files {
		w, err := zw.CreateHeader(&zip.FileHeader{Name: f.name, Method: zip.Deflate, Modified: packTime})
		if err != nil {
			return nil, err
		}
		if _, err := w.Write(f.data); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, fmt.Errorf("写 zip：%w", err)
	}
	return buf.Bytes(), nil
}
