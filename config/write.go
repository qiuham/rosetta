package config

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// 网页改配置（接入设置页保存平台默认设置、客户端接入设置）：先检查，再整份换掉 rosetta.yaml。网页改的配置不会自动提交 git（页面上写明）。

// ErrChanged 是文件在网页读到以后又被改过（别人改了，或手改了）：要刷新再改。
var ErrChanged = errors.New("rosetta.yaml 在你打开以后又被改过：刷新后再改")

// Text 返回配置文件现在的内容和它的 sha256。
func (l *Loader) Text() ([]byte, string, error) {
	b, err := os.ReadFile(filepath.Join(l.dir, File))
	if err != nil {
		return nil, "", err
	}
	return b, hashOf(b, nil), nil
}

// Try 对一份配置文件内容跑和热加载同样的检查（解析、宿主的检查、组装根给的 Check），不生效、不写文件。
func (l *Loader) Try(b []byte) error {
	_, err := l.parse(b, nil)
	return err
}

// Write 把配置文件换成 b：base 是调用方读到的文件 sha256，和磁盘上的不一样时返回 ErrChanged；先跑 Try，不过就不写；
// 先写临时文件再改名；然后马上重新加载一次（不等文件监听）。
func (l *Loader) Write(b []byte, base string) error {
	_, h, err := l.Text()
	if err != nil {
		return err
	}
	if base != h {
		return ErrChanged
	}
	if err := l.Try(b); err != nil {
		return err
	}
	p := filepath.Join(l.dir, File)
	mode := fs.FileMode(0o644)
	if st, err := os.Stat(p); err == nil {
		mode = st.Mode().Perm()
	}
	tmp, err := os.CreateTemp(l.dir, ".rosetta-*.yaml")
	if err != nil {
		return err
	}
	_, err = tmp.Write(b)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(tmp.Name(), mode)
	}
	if err == nil {
		err = os.Rename(tmp.Name(), p)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	return l.Reload()
}
