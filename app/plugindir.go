package app

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"rosetta/account"
	"rosetta/admin"
	"rosetta/config"
	"rosetta/convgen"
	"rosetta/official"
)

// 插件目录（配置 compile.plugins，名字暂定；设计稿 ux-redesign-draft.md 第四节）。
//
// 布局：
//
//	<plugins>/state.json                     装上的插件：插件编号 → 插件类型、名称、描述、适用平台、现在用哪一版、卸载了没有
//	<plugins>/versions/<类型>/<版本>/          上传的源码（一个 Go 包），版本 = 内容 SHA-256 前 16 位；只留在用的那一版
//	<plugins>/versions/<类型>/<版本>.json      这一版的信息：包名、转换器、谁、何时上传
//	<plugins>/log.jsonl                      操作日志：谁、何时、哪个插件、哪个版本、结果
//
// 所有插件一视同仁（用户 11-26 定）：预置插件（源码目录 conv/* 里登记的）和上传的插件都是 state.json 里的条目，
// 都能卸载、上传同名的新版替换。每个插件的“版本”只有两种值：preset（源码目录里那份）或上传的版本号。
//   - 预置插件的源码留在源码目录（git）里，不复制进插件目录；state.json 没写的预置插件就是 preset、在用。
//   - 卸载：state.json 标 removed。做快照时登记表不登记它（convgen.WriteKeep）：程序不导入它的包，就不进程序。
//     预置插件的包还在快照里（一个包里可能有几个插件；测试也用它），
//     上传的插件不叠进快照。
//   - 上传新版：版本换成上传的那份。快照里叠上 conv/up_<插件名>/，登记表登记它、不登记源码里那份。
//   - 安装随程序带的插件（Install）：预置插件卸载了，源码还在源码目录里，插件页底部“可安装”列出它；装上就是换回源码目录里那份，
//     和上传一样等后台编译、换进程（状态“安装中”）。网页上不分预置、上传（用户 11-27 定：内置的也当成普通插件）。
//
// 改了 state.json 里的版本、卸载，后台编译（compile.go）看到签名变了就重做快照：断网编译 → 自检 → 换工作进程，崩了主进程退回。
//
// 插件编号和名称（用户 11-27 定）：每个装上的插件有一个编号（例 p_3f9a2c，暂定写法），装上时生成，之后不变；
// 号、插件设置的键、请求记录、接口参数都用编号。名称是网页显示的，用户能改，默认取插件声明的显示名（reg.Plugin.Title）。
// 插件声明的名字（reg.Plugin.Name，例 openai）是插件类型：只用来认出是哪个包（上传同类型的新版是升级，预置插件再安装），
// 网页上不显示。一个类型只装一个插件。编号和名称只存在 state.json。
//
// 插件元数据（用户 11-27 定）：名称、描述、适用平台都能在插件页改，改的只存在 state.json（同名称），不用重编；没改的取插件声明的
// （reg.Plugin 的 Title、Platforms）。适用平台从平台目录（platformCatalog：框架预置的平台加插件带来的平台）里选，
// 一个平台可以有几个插件。

// presetVersion 是“源码目录里那份”的版本名。
const presetVersion = "preset"

// 上传包的上限。
const (
	maxPluginFiles = 500
	maxPluginBytes = 32 << 20 // 解开后的总字节数
)

// pluginName 是上传的插件名：小写字母开头，小写字母、数字、下划线，最多 32 个字符（它也是快照里的目录名 up_<插件名>）。
var pluginName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

// stdAllowed 是插件能导入的标准库（docs/plan-core-sdk.md 9.2 的白名单，加上预置插件用到的 embed、encoding/json、
// unicode/utf16，和几个没有 IO 的包）。不许 os、net、syscall、unsafe、reflect、os/exec、sync、runtime。
var stdAllowed = map[string]bool{
	"bytes": true, "strings": true, "strconv": true, "unicode": true, "unicode/utf8": true, "unicode/utf16": true,
	"encoding/base64": true, "encoding/hex": true, "encoding/json": true, "encoding/binary": true, "crypto/sha256": true,
	"crypto/sha512": true, "crypto/hmac": true, "hash/crc32": true, "math": true, "math/bits": true, "slices": true,
	"maps": true, "sort": true, "cmp": true, "iter": true, "errors": true, "fmt": true, "time": true, "embed": true,
	"regexp": true, "io": true, "bufio": true,
}

// testAllowed 是插件的测试文件另外能导入的（测试不进程序，只在 go vet 时编译）。
var testAllowed = map[string]bool{"testing": true, "os": true, "path/filepath": true, "reflect": true}

// rosettaAllowed 是插件能导入的本仓库的包（前缀）：核心、llm、sdk。不许 app、admin、store、config、别的插件（conv/*）
// 和主进程（core/master）：卸载一个插件不能把别的插件编坏。
func rosettaAllowed(mod, p string) bool {
	if p == mod+"/core/master" || strings.HasPrefix(p, mod+"/core/master/") {
		return false
	}
	for _, pre := range []string{"core", "llm", "sdk"} {
		if p == mod+"/"+pre || strings.HasPrefix(p, mod+"/"+pre+"/") {
			return true
		}
	}
	return false
}

// pluginState 是一个插件在 state.json 里的状态（键是插件编号）。
type pluginState struct {
	Type string `json:"type"`           // 插件类型（reg.Plugin.Name，例 openai）
	Name string `json:"name"`           // 名称（网页显示，能改）；空时用插件声明的显示名
	Note string `json:"note,omitempty"` // 描述（能改）：用户自己写的一句话，空时不显示（11-27 用户定）
	// Platforms 是适用平台的平台名（能改，从平台目录里选）；nil 时用插件声明的（reg.Plugin.Platforms）。
	// 例 ["deepseek","kimi"]。改成和声明的一样时记 nil：插件升级后声明变了就跟着变。
	Platforms []string `json:"platforms,omitempty"`
	// Auths 是勾上的认证方式（暂定名，例 ["apikey"]）：只能从插件实现了的里选；nil 时是实现了的全部。
	// 改成和实现了的一样时记 nil（插件升级多实现了一种时跟着多）。没勾的认证方式，添加账号时不列这个插件。
	Auths []string `json:"auths,omitempty"`
	// Harnesses 是客户端插件适用的客户端（能改，从客户端目录里选，同 Platforms）；nil 时用插件声明的（reg.Plugin.Harnesses）。
	Harnesses []string `json:"harnesses,omitempty"`
	Version   string   `json:"version"` // preset 或上传的版本号
	// PluginVersion 是装的这一版插件自己声明的版本（reg.Plugin.Version，例 1.0.0）。随程序带的跟着源码目录、程序里的走。
	PluginVersion string `json:"plugin_version,omitempty"`
	Removed       bool   `json:"removed"`
}

// dirState 是 state.json：插件编号 → 状态。
type dirState struct {
	Plugins map[string]*pluginState `json:"plugins"`
}

// byType 是插件类型 t 的编号和状态；没有时是空串和 nil。
func (st *dirState) byType(t string) (string, *pluginState) {
	for id, s := range st.Plugins {
		if s.Type == t {
			return id, s
		}
	}
	return "", nil
}

// add 给插件类型 t 生成编号，记成预置、在用，名称是 name。返回编号。
func (st *dirState) add(t, name string) string {
	for {
		b := make([]byte, 3)
		_, _ = rand.Read(b)
		id := "p_" + hex.EncodeToString(b)
		if st.Plugins[id] == nil {
			st.Plugins[id] = &pluginState{Type: t, Name: name, Version: presetVersion}
			return id
		}
	}
}

// pluginID 是插件编号的写法：p_ 加 6 位小写十六进制。
var pluginID = regexp.MustCompile(`^p_[0-9a-f]{6}$`)

// stateMu 管 state.json 的读改写（同一个进程里：插件管理、加载配置时配编号）。换进程时新旧两个进程都可能读，写一律先写临时文件再改名。
var stateMu sync.Mutex

// pluginDir 是插件目录的操作。全部操作在 stateMu 下。
type pluginDir struct {
	cfg     func() *config.Config
	builder *builder // 后台编译：读正在跑的程序里每个插件的版本；nil 时（测试）程序里的插件都算预置
	now     func() time.Time
	// changed 在插件页改了元数据（Update）以后调：网关重拼快照（客户端插件的适用客户端在快照里）。nil 时不调。
	changed func()
}

var errNoCompile = &admin.PluginError{Status: http.StatusConflict,
	Msg: "后台编译没开（rosetta.yaml 的 compile.enabled、compile.source）：插件要编进程序才生效"}

func (d *pluginDir) root() string { return d.cfg().Compile.Plugins }

// readState 读 state.json（调用方拿着 stateMu）；没有时是空的。
// 11-27 以前的写法（键是插件类型、没有 type）在这里换成编号，马上写回：编号生成了就不能再变。
func readState(root string) (*dirState, error) {
	st := &dirState{Plugins: map[string]*pluginState{}}
	b, err := os.ReadFile(filepath.Join(root, "state.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, st); err != nil {
		return nil, fmt.Errorf("插件目录的 state.json 读不了：%w", err)
	}
	if st.Plugins == nil {
		st.Plugins = map[string]*pluginState{}
	}
	cleared := clearOldNotes(st)
	var old []string
	for k, s := range st.Plugins {
		if s.Type == "" {
			if err := config.Renamed(k); err != nil {
				return nil, fmt.Errorf("插件目录的 state.json：%w（键和 versions/%s 目录都要改）", err, k)
			}
			old = append(old, k)
		}
	}
	if len(old) == 0 {
		if cleared {
			return st, writeState(root, st)
		}
		return st, nil
	}
	slices.Sort(old)
	for _, t := range old {
		s := st.Plugins[t]
		delete(st.Plugins, t)
		id := st.add(t, "")
		s.Type = t
		st.Plugins[id] = s
	}
	return st, writeState(root, st)
}

// oldNotes 是 11-27 以前随程序带的插件声明的说明（reg.Plugin.Note，已删）：描述改成用户自己写的一句话、默认空（11-27 用户定），
// state.json 里记着的描述和其中一句一样的，读的时候清空。
var oldNotes = []string{
	"Claude 账号授权或 API Key", "ChatGPT 账号授权", "Google 账号授权", "DeepSeek API Key", "OpenAI 或 Anthropic 兼容的 API Key",
	"用 Claude 账号登录（Pro、Max），或填 Anthropic 官方 API key", "用 ChatGPT 账号登录（Plus、Pro、Team）", "用 Google 账号登录",
	"Claude 账号登录或 API key",
}

// clearOldNotes 清空 st 里等于旧的声明说明（oldNotes）的描述。清了返回真。
func clearOldNotes(st *dirState) bool {
	changed := false
	for _, s := range st.Plugins {
		if s.Note != "" && slices.Contains(oldNotes, s.Note) {
			s.Note, changed = "", true
		}
	}
	return changed
}

// presetPluginVersion 是随程序带的插件类型 typ 声明的版本：源码目录里有的照源码目录，没有的照程序里的。
func presetPluginVersion(typ string, pre map[string]*presetInfo) string {
	if p := pre[typ]; p != nil && p.version != "" {
		return p.version
	}
	if p := metaOf(typ); p != nil {
		return p.Version
	}
	return ""
}

// syncPresetVersions 把装的是随程序带的那份（Version 是 preset）的插件的 PluginVersion 对上声明的版本。改了返回真。
func syncPresetVersions(st *dirState, pre map[string]*presetInfo) bool {
	changed := false
	for _, s := range st.Plugins {
		if s.Version != presetVersion {
			continue
		}
		if v := presetPluginVersion(s.Type, pre); v != "" && v != s.PluginVersion {
			s.PluginVersion, changed = v, true
		}
	}
	return changed
}

// bindIDs 是 config.Wiring.IDs：读插件目录 root，本程序里的插件类型还没有编号的现在生成（名称取插件声明的显示名），
// 写回 state.json；返回本程序里的插件：插件编号 → 插件类型。
func bindIDs(root string) (map[string]string, error) {
	stateMu.Lock()
	defer stateMu.Unlock()
	st, err := readState(root)
	if err != nil {
		return nil, err
	}
	added := false
	for _, p := range pluginMeta {
		if id, _ := st.byType(p.Name); id == "" {
			st.add(p.Name, p.Title)
			added = true
		}
	}
	if syncPresetVersions(st, nil) {
		added = true
	}
	if added {
		if err := writeState(root, st); err != nil {
			return nil, fmt.Errorf("插件目录写不了（%s）：%w", root, err)
		}
	}
	out := map[string]string{}
	for id, s := range st.Plugins {
		if metaOf(s.Type) != nil {
			out[id] = s.Type
		}
	}
	return out, nil
}

func writeState(root string, st *dirState) error {
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(filepath.Join(root, "state.json"), append(b, '\n'))
}

// writeAtomic 先写临时文件再改名。
func writeAtomic(p string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(p), ".tmp-")
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		_ = os.Remove(f.Name())
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(f.Name())
		return err
	}
	return os.Rename(f.Name(), p)
}

// pluginsSig 是插件目录的签名：每个插件类型用哪一版、卸载了没有（名称、编号不算：改名不用重编）。后台编译把它和
// 源码签名合在一起判断要不要重做快照。版本目录只增不改，这些不变，叠进快照的东西就不变。
// 预置、在用的插件和没记的一样，不算进去（给新的预置插件配编号也不用重编）。
func pluginsSig(root string) string {
	b, err := os.ReadFile(filepath.Join(root, "state.json"))
	if err != nil {
		return ""
	}
	var st dirState
	if json.Unmarshal(b, &st) != nil {
		sum := sha256.Sum256(b)
		return hex.EncodeToString(sum[:])
	}
	var lines []string
	for k, s := range st.Plugins {
		t := cmp.Or(s.Type, k)
		if s.Version != presetVersion || s.Removed {
			lines = append(lines, fmt.Sprintf("%s %s %v", t, s.Version, s.Removed))
		}
	}
	if len(lines) == 0 {
		return ""
	}
	slices.Sort(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(sum[:])
}

// presetInfo 是源码目录里登记的一个插件。
type presetInfo struct {
	title      string
	version    string   // reg.Plugin 的 Version（插件自己的版本）
	client     string   // reg.Plugin 的 Client（模拟的官方客户端名）
	order      int      // reg.Plugin 的 Order
	dir        string   // 包目录，例 conv/anthropic
	converters []string // 它的转换器
	isClient   bool     // 是客户端插件（登记的是客户端转换器）
}

// presets 扫源码目录 conv/*：插件名 → 预置的插件。
func presets(source string) (map[string]*presetInfo, error) {
	cs, err := convgen.Scan(source)
	if err != nil {
		return nil, err
	}
	m := map[string]*presetInfo{}
	for _, c := range cs {
		p := m[c.Owner]
		if p == nil {
			p = &presetInfo{}
			m[c.Owner] = p
		}
		rel := strings.TrimPrefix(c.Path, mustModule(source)+"/")
		if c.Plugin {
			p.title, p.dir = c.Fields["Title"], rel
			p.version, p.client = c.Fields["Version"], c.Fields["Client"]
			p.order, _ = strconv.Atoi(c.Fields["Order"]) // 不写或写的不是整数常量时是 0
		} else {
			p.converters, p.isClient = append(p.converters, c.Name), p.isClient || c.Client
			if p.dir == "" {
				p.dir = rel
			}
		}
	}
	return m, nil
}

func mustModule(source string) string {
	m, err := convgen.ModulePath(filepath.Join(source, "go.mod"))
	if err != nil {
		return "rosetta"
	}
	return m
}

// upDir 是上传的插件在快照里的目录（相对源码根）。
func upDir(name string) string { return "conv/up_" + name }

// overlay 把插件目录叠进快照目录 snap（已经复制好源码）：生效的上传版本复制成 conv/up_<插件名>/；
// 返回 keep（登记表登记哪些：卸载了的、换成上传版本的预置插件不登记）和快照里每个插件的版本（写进构建清单）。
// 插件目录不存在时什么都不叠，全部预置插件都登记。
func overlay(root, snap string) (func(convgen.Conv) bool, map[string]string, error) {
	stateMu.Lock()
	st, err := readState(root)
	stateMu.Unlock()
	if err != nil {
		return nil, nil, err
	}
	mod := mustModule(snap)
	types := map[string]*pluginState{} // 插件类型 → 状态
	for _, s := range st.Plugins {
		types[s.Type] = s
		if s.Removed || s.Version == presetVersion {
			continue
		}
		from := filepath.Join(root, "versions", s.Type, s.Version)
		to := filepath.Join(snap, filepath.FromSlash(upDir(s.Type)))
		if err := copyTree(from, to); err != nil {
			return nil, nil, fmt.Errorf("插件 %s 的版本 %s：%w", s.Type, s.Version, err)
		}
	}
	keep := func(c convgen.Conv) bool {
		s := types[c.Owner]
		uploaded := strings.HasPrefix(c.Path, mod+"/conv/up_")
		switch {
		case s == nil:
			return !uploaded
		case s.Removed:
			return false
		case uploaded:
			return c.Path == mod+"/"+upDir(c.Owner) && s.Version != presetVersion
		default:
			return s.Version == presetVersion
		}
	}
	cs, err := convgen.ScanKeep(snap, keep)
	if err != nil {
		return nil, nil, err
	}
	vers := map[string]string{}
	for _, c := range cs {
		if s := types[c.Owner]; s != nil && !s.Removed {
			vers[c.Owner] = s.Version
		} else {
			vers[c.Owner] = presetVersion
		}
	}
	return keep, vers, nil
}

// copyTree 把目录 from 里的普通文件复制到 to（可写）。
func copyTree(from, to string) error {
	return filepath.WalkDir(from, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(from, p)
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(to, rel), 0o755)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(to, rel), b, 0o644)
	})
}

// ---- 上传 ----

// srcFile 是上传包里的一个文件（路径已去掉包外面那层目录）。
type srcFile struct {
	name string // 斜杠分隔的相对路径
	data []byte
}

func badPkg(format string, a ...any) error {
	return &admin.PluginError{Status: http.StatusBadRequest, Msg: "拒收：" + fmt.Sprintf(format, a...)}
}

func conflict(format string, a ...any) error {
	return &admin.PluginError{Status: http.StatusConflict, Msg: fmt.Sprintf(format, a...)}
}

// unpack 解开 zip 或 tar.gz。只收普通文件和目录；路径不许绝对、不许 ..；文件数、总字节数有上限。
// 包外面套了一层目录（例 kimi/conv.go、kimi/official.yaml）时去掉这一层。
func unpack(data []byte) ([]srcFile, error) {
	u := &unpacker{}
	var err error
	switch {
	case bytes.HasPrefix(data, []byte("PK\x03\x04")):
		err = u.unzip(data)
	case bytes.HasPrefix(data, []byte{0x1f, 0x8b}):
		err = u.untar(data)
	default:
		err = badPkg("只收 zip 或 tar.gz")
	}
	if err != nil {
		return nil, err
	}
	files := u.files
	if len(files) == 0 {
		return nil, badPkg("包里没有文件")
	}
	// 去掉外面那一层目录：全部文件都在同一个顶层目录下，且这个目录不是 testdata。
	top, _, _ := strings.Cut(files[0].name, "/")
	if top != "testdata" && slices.IndexFunc(files, func(f srcFile) bool { return !strings.HasPrefix(f.name, top+"/") }) < 0 {
		for i := range files {
			files[i].name = strings.TrimPrefix(files[i].name, top+"/")
		}
	}
	sort.Slice(files, func(i, j int) bool { return files[i].name < files[j].name })
	return files, nil
}

// unpacker 收解开的文件，查路径、类型、个数、大小。
type unpacker struct {
	files []srcFile
	total int64
}

func (u *unpacker) add(name string, r io.Reader, size int64, regular, dir bool) error {
	clean := path.Clean(strings.ReplaceAll(name, "\\", "/"))
	switch {
	case strings.HasPrefix(name, "/") || clean == ".." || strings.HasPrefix(clean, "../") || path.IsAbs(clean):
		return badPkg("包里的路径 %q 不合规矩（不许绝对路径、不许 ..）", name)
	case dir:
		return nil
	case !regular:
		return badPkg("包里的 %s 不是普通文件（不许软链接、设备文件）", name)
	case len(u.files) >= maxPluginFiles:
		return badPkg("文件太多：最多 %d 个", maxPluginFiles)
	}
	u.total += size
	if u.total > maxPluginBytes {
		return badPkg("解开后太大：最多 %d MB", maxPluginBytes>>20)
	}
	b, err := io.ReadAll(io.LimitReader(r, maxPluginBytes+1))
	if err != nil {
		return badPkg("读 %s：%v", name, err)
	}
	u.files = append(u.files, srcFile{clean, b})
	return nil
}

func (u *unpacker) unzip(data []byte) error {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return badPkg("zip 读不了：%v", err)
	}
	for _, f := range zr.File {
		if f.UncompressedSize64 > maxPluginBytes {
			return badPkg("%s 太大", f.Name)
		}
		rc, err := f.Open()
		if err != nil {
			return badPkg("zip 里的 %s 读不了：%v", f.Name, err)
		}
		m := f.Mode()
		err = u.add(f.Name, rc, int64(f.UncompressedSize64), m.IsRegular(), m.IsDir() || strings.HasSuffix(f.Name, "/"))
		_ = rc.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func (u *unpacker) untar(data []byte) error {
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return badPkg("gzip 读不了：%v", err)
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return badPkg("tar 读不了：%v", err)
		}
		if h.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		if err := u.add(h.Name, tr, h.Size, h.Typeflag == tar.TypeReg, h.Typeflag == tar.TypeDir); err != nil {
			return err
		}
	}
}

// checkLayout 查包里的文件：只许一个包（顶层的 .go 文件）、它的说明文件（.yaml、.json、.md、.txt）、平台图标（.svg）和 testdata/ 下的测试材料；
// 不许 go.mod、go.sum、go.work（带了编译就要联网下载，docs/compile.md 断网编译）。
func checkLayout(files []srcFile) error {
	goFiles := 0
	for _, f := range files {
		base := path.Base(f.name)
		switch {
		case base == "go.mod" || base == "go.sum" || base == "go.work" || base == "go.work.sum":
			return badPkg("不许带 %s：插件用 rosetta 的依赖断网编译，不能自己带依赖", f.name)
		case strings.HasPrefix(f.name, "testdata/"):
		case strings.Contains(f.name, "/"):
			return badPkg("%s 在子目录里：一个插件只许一个 Go 包（测试材料放 testdata/）", f.name)
		case strings.HasSuffix(base, ".go"):
			goFiles++
		case slices.Contains([]string{".yaml", ".yml", ".json", ".md", ".txt", ".svg"}, path.Ext(base)):
		default:
			return badPkg("%s：只许 .go、.yaml、.json、.md、.txt、.svg 和 testdata/", f.name)
		}
	}
	if goFiles == 0 {
		return badPkg("包里没有 .go 文件")
	}
	return nil
}

// checkImports 查每个 .go 文件的导入：标准库只许白名单里的；本仓库只许 core、llm、sdk；别的模块只许 rosetta 已经依赖的
// （go.mod 的 require）。返回包名（非测试文件的 package 名，要一致）。
func checkImports(dir string, files []srcFile, mod string, deps []string) (string, error) {
	fset := token.NewFileSet()
	pkg := ""
	var bad []string
	for _, f := range files {
		if strings.Contains(f.name, "/") || !strings.HasSuffix(f.name, ".go") {
			continue
		}
		af, err := parser.ParseFile(fset, filepath.Join(dir, f.name), f.data, parser.ImportsOnly)
		if err != nil {
			return "", badPkg("%s 解析不了：%v", f.name, err)
		}
		test := strings.HasSuffix(f.name, "_test.go")
		if !test {
			if pkg != "" && af.Name.Name != pkg {
				return "", badPkg("包名不一致：%s 是 %s，别的文件是 %s", f.name, af.Name.Name, pkg)
			}
			pkg = af.Name.Name
		}
		for _, im := range af.Imports {
			if p, _ := strconv.Unquote(im.Path.Value); !importOK(mod, p, test, deps) {
				bad = append(bad, fmt.Sprintf("%s 导入了 %s", f.name, p))
			}
		}
	}
	if len(bad) > 0 {
		return "", badPkg("导入不在白名单里（标准库只许没有 IO 的几个包；本仓库只许 core、llm、sdk；别的只许 rosetta 已有的依赖）：%s",
			strings.Join(bad, "；"))
	}
	if pkg == "" {
		return "", badPkg("包里只有测试文件")
	}
	return pkg, nil
}

// importOK：标准库只许白名单里的（测试文件另加几个）；本仓库只许 core、llm、sdk；别的模块只许 deps 里的；cgo 不许。
func importOK(mod, p string, test bool, deps []string) bool {
	first, _, _ := strings.Cut(p, "/")
	switch {
	case p == "C":
		return false
	case !strings.Contains(first, "."): // 标准库（或本仓库：模块名没有点）
		return stdAllowed[p] || (test && testAllowed[p]) || rosettaAllowed(mod, p)
	default:
		return slices.ContainsFunc(deps, func(d string) bool { return p == d || strings.HasPrefix(p, d+"/") })
	}
}

// requires 是 go.mod 里 require 的模块路径。
func requires(gomod string) []string {
	b, err := os.ReadFile(gomod)
	if err != nil {
		return nil
	}
	var out []string
	in := false
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		l := strings.TrimSpace(sc.Text())
		switch {
		case l == "require (":
			in = true
		case in && l == ")":
			in = false
		case in && l != "" && !strings.HasPrefix(l, "//"):
			out = append(out, strings.Fields(l)[0])
		case strings.HasPrefix(l, "require ") && !strings.HasSuffix(l, "("):
			out = append(out, strings.Fields(l)[1])
		}
	}
	return out
}

// versionID 是一版的版本号：按路径排好的“路径 \0 长度 \0 内容”的 SHA-256 前 16 位。
func versionID(files []srcFile) string {
	h := sha256.New()
	for _, f := range files {
		fmt.Fprintf(h, "%s\x00%d\x00", f.name, len(f.data))
		h.Write(f.data)
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// Upload 见 admin.PluginManager。检查（失败不落盘）：
//  1. 是 zip 或 tar.gz；路径、文件类型、大小（unpack）；
//  2. 只许一个包，不许 go.mod（checkLayout）；
//  3. 导入白名单（checkImports，docs/compile.md、docs/plan-core-sdk.md 9.2）；
//  4. 插件元数据：正好一个 reg.Plugin（显示名 Title 不空），至少一个转换器，转换器都属于它、写了认证方式 Auth
//     和默认地址 BaseURL（没有默认地址的写空串，号上必填）；
//  5. 同类型的插件已经装了（预置的也算，卸载了的不算）：replace 为假时回 *admin.ExistsError，为真时替换（升级，编号、名称不变）；
//     转换器名不能和别的插件的撞（适用平台和别的插件的撞时，新程序自检过不了，旧程序照跑）；
//  6. 和现在用的是同一版时拒收。
//
// 收下后插件目录里只留这一版的文件（不留旧版：没有“换回”，用户 11-26 定）。同类型的插件卸载过的，用回原来的编号。
func (d *pluginDir) Upload(_ context.Context, by string, replace bool, data []byte) (v admin.PluginVersion, err error) {
	stateMu.Lock()
	defer stateMu.Unlock()
	defer func() {
		e := logEntry{Action: "upload", By: by, Plugin: v.Plugin, Version: v.ID, OK: err == nil, Result: "收下了，后台编译、换进程"}
		if err != nil {
			e.Result = err.Error()
		}
		d.log(e)
	}()
	c := d.cfg().Compile
	if !c.Enabled || c.Source == "" {
		return v, errNoCompile
	}
	files, err := unpack(data)
	if err != nil {
		return v, err
	}
	if err := checkLayout(files); err != nil {
		return v, err
	}
	if err := os.MkdirAll(d.root(), 0o755); err != nil {
		return v, err
	}
	tmp, err := os.MkdirTemp(d.root(), ".up-")
	if err != nil {
		return v, err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	if v, err = stage(tmp, files, mustModule(c.Source), requires(filepath.Join(c.Source, "go.mod"))); err != nil {
		return v, err
	}
	v.UploadedAt, v.By = d.now().Format(time.RFC3339), by
	st, pre, err := d.load()
	if err != nil {
		return v, err
	}
	if err := d.admit(st, pre, v, replace); err != nil {
		return v, err
	}
	return d.keep(st, v, tmp)
}

// keep 收下查过的一版 v（源码在 tmp）：同类型的插件已有就用它的编号（升级、卸载过的再装），没有就生成；放进版本目录，
// state.json 记成这一版，删掉旧版。返回的 v.Plugin 是插件编号。
func (d *pluginDir) keep(st *dirState, v admin.PluginVersion, tmp string) (admin.PluginVersion, error) {
	typ := v.Plugin
	id, s := st.byType(typ)
	if s == nil {
		id = st.add(typ, v.Title)
	}
	v.Plugin = id
	vdir := filepath.Join(d.root(), "versions", typ, v.ID)
	if _, err := os.Stat(vdir); errors.Is(err, fs.ErrNotExist) {
		meta, _ := json.MarshalIndent(v, "", "  ")
		if err := writeAtomic(vdir+".json", append(meta, '\n')); err != nil {
			return v, err
		}
		if err := os.Rename(tmp, vdir); err != nil {
			return v, err
		}
	}
	s = st.Plugins[id]
	s.Version, s.PluginVersion, s.Removed = v.ID, v.PluginVersion, false
	if err := writeState(d.root(), st); err != nil {
		return v, err
	}
	d.dropOld(typ, v.ID)
	return v, nil
}

// dropOld 删掉插件类型 typ 在插件目录里除了 keep 以外的版本（keep 为空时全删）。删不掉不算错：只占地方。
func (d *pluginDir) dropOld(typ, keep string) {
	ms, _ := filepath.Glob(filepath.Join(d.root(), "versions", typ, "*"))
	for _, m := range ms {
		if id := strings.TrimSuffix(filepath.Base(m), ".json"); id != keep {
			_ = os.RemoveAll(m)
		}
	}
}

// stage 把文件写进临时目录 tmp，查导入、登记和元数据，返回这一版的信息（插件名查出来了就填上，出错时也带着）。
// mod 是 rosetta 的模块路径，deps 是 rosetta 依赖的模块（插件只许导入这些第三方模块）。上传和打包（PackPlugin）都用它。
func stage(tmp string, files []srcFile, mod string, deps []string) (admin.PluginVersion, error) {
	var v admin.PluginVersion
	for _, f := range files {
		p := filepath.Join(tmp, filepath.FromSlash(f.name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return v, err
		}
		if err := os.WriteFile(p, f.data, 0o644); err != nil {
			return v, err
		}
	}
	pkg, err := checkImports(tmp, files, mod, deps)
	if err != nil {
		return v, err
	}
	cs, _, err := convgen.ScanPkg(tmp, "conv/upload", mod)
	if err != nil {
		return v, badPkg("登记不合约定（见 rosetta/sdk/llm/reg）：%v", err)
	}
	m, convs, err := checkMeta(cs)
	v.Plugin = m.Name
	if err != nil {
		return v, err
	}
	v = admin.PluginVersion{ID: versionID(files), Plugin: m.Name, Kind: kindOfConvs(cs), Package: pkg, Title: m.Fields["Title"], Converters: convs, Files: len(files),
		PluginVersion: m.Fields["Version"], Client: m.Fields["Client"]}
	for _, f := range files {
		v.Bytes += int64(len(f.data))
	}
	return v, nil
}

// admit 查这一版和现状冲不冲突：同类型的插件已有又没说替换、转换器重名、和现在用的是同一版。
func (d *pluginDir) admit(st *dirState, pre map[string]*presetInfo, v admin.PluginVersion, replace bool) error {
	typ := v.Plugin
	id, s := st.byType(typ)
	exists := s != nil && !s.Removed // 卸载了的插件再传一版不算重名
	switch {
	case s != nil && !s.Removed && s.Version == v.ID:
		return conflict("插件 %s 现在用的就是这一版（%s）", nameOf(id, s, pre[typ]), v.ID)
	case exists && !replace:
		return &admin.ExistsError{Name: id, Title: nameOf(id, s, pre[typ])}
	}
	owners := convOwners(pre, st, d.root())
	for _, cv := range v.Converters {
		if o, ok := owners[cv]; ok && o != typ {
			return conflict("转换器名 %s 和插件 %s 的重名：换一个名字", cv, o)
		}
	}
	return nil
}

// nameOf 是插件的名称：state.json 记的；没记时取插件声明的显示名（程序里的，否则源码目录里的），都没有时是编号。
func nameOf(id string, s *pluginState, p *presetInfo) string {
	switch {
	case s != nil && s.Name != "":
		return s.Name
	case s != nil && metaOf(s.Type) != nil:
		return metaOf(s.Type).Title
	case p != nil && p.title != "":
		return p.title
	}
	return id
}

// checkMeta 查上传包的登记：正好一个插件的元数据，至少一个转换器，都属于这个插件，必填的元数据都写了。
// 返回插件的元数据（Name 是插件名，Fields 里有 Title、Version、Client……）和转换器名。
func checkMeta(cs []convgen.Conv) (convgen.Conv, []string, error) {
	var meta []convgen.Conv
	var convs []convgen.Conv
	for _, c := range cs {
		if c.Plugin {
			meta = append(meta, c)
		} else {
			convs = append(convs, c)
		}
	}
	if len(meta) != 1 {
		return convgen.Conv{}, nil, badPkg("缺插件元数据：要正好一个 var X = reg.Plugin{Name, Title（显示名）…}，现在有 %d 个", len(meta))
	}
	m := meta[0]
	if !pluginName.MatchString(m.Name) {
		return m, nil, badPkg("插件名 %q 不合规矩：小写字母开头，只用小写字母、数字、下划线，最多 32 个字符", m.Name)
	}
	if m.Fields["Title"] == "" {
		return m, nil, badPkg("缺插件元数据：reg.Plugin 的 Title（显示名）要写成不空的字符串")
	}
	if len(convs) == 0 {
		return m, nil, badPkg("包里没有转换器：上游插件登记 reg.Upstream，客户端插件登记 reg.Client")
	}
	if err := checkConvs(m, convs); err != nil {
		return m, nil, err
	}
	var names []string
	for _, c := range convs {
		names = append(names, c.Name)
	}
	sort.Strings(names)
	return m, names, nil
}

// checkConvs 查上传包的转换器：都属于这个包的插件；只有一种（上游插件只登记 reg.Upstream，客户端插件只登记 reg.Client）；
// 上游插件要写适用平台，上游转换器要写默认地址。
func checkConvs(m convgen.Conv, convs []convgen.Conv) error {
	client := convs[0].Client
	for _, c := range convs {
		switch {
		case c.Owner != m.Name:
			return badPkg("转换器 %s 属于插件 %s，不是这个包的插件 %s：一个包只放一个插件", c.Name, c.Owner, m.Name)
		case c.Client != client:
			return badPkg("插件 %s 既登记了上游转换器又登记了客户端转换器：一个插件只做一种，分成两个插件", m.Name)
		}
		if _, ok := c.Fields["BaseURL"]; !ok && !c.Client {
			return badPkg("缺插件元数据：转换器 %s 没写默认地址 BaseURL（没有默认地址的写 BaseURL: \"\"，号上必填）", c.Name)
		}
	}
	if _, ok := m.Fields["Platforms"]; !ok && !client {
		return badPkg("缺插件元数据：上游插件的 reg.Plugin 要写 Platforms（适用平台）")
	}
	return nil
}

// convOwners 是现在生效的转换器名 → 插件类型（预置的，加上上传后在用的版本）。
func convOwners(pre map[string]*presetInfo, st *dirState, root string) map[string]string {
	out := map[string]string{}
	for typ, p := range pre {
		if _, s := st.byType(typ); s != nil && (s.Removed || s.Version != presetVersion) {
			continue
		}
		for _, c := range p.converters {
			out[c] = typ
		}
	}
	for _, s := range st.Plugins {
		if s.Removed || s.Version == presetVersion {
			continue
		}
		if v, err := readVersion(root, s.Type, s.Version); err == nil {
			for _, c := range v.Converters {
				out[c] = s.Type
			}
		}
	}
	return out
}

func readVersion(root, typ, id string) (admin.PluginVersion, error) {
	var v admin.PluginVersion
	b, err := os.ReadFile(filepath.Join(root, "versions", typ, id+".json"))
	if err != nil {
		return v, err
	}
	return v, json.Unmarshal(b, &v)
}

func (d *pluginDir) isPreset(typ string) bool {
	pre, err := presets(d.cfg().Compile.Source)
	return err == nil && pre[typ] != nil
}

// notFound 是没有插件 id 的错误。
func notFound(id string) error {
	return &admin.PluginError{Status: http.StatusNotFound, Msg: "插件 " + id + " 不存在"}
}

// Remove 见 admin.PluginManager。
func (d *pluginDir) Remove(_ context.Context, by, id string) (err error) {
	stateMu.Lock()
	defer stateMu.Unlock()
	ver := ""
	defer func() {
		e := logEntry{Action: "remove", By: by, Plugin: id, Version: ver, OK: err == nil, Result: "卸载了，后台编一个不带它的程序"}
		if err != nil {
			e.Result = err.Error()
		}
		d.log(e)
	}()
	c := d.cfg().Compile
	if !c.Enabled || c.Source == "" {
		return errNoCompile
	}
	st, _, err := d.load()
	if err != nil {
		return err
	}
	s := st.Plugins[id]
	switch {
	case s == nil:
		return notFound(id)
	case s.Removed:
		return conflict("插件 %s 已经卸载了", nameOf(id, s, nil))
	}
	ver = s.Version
	s.Removed = true
	if ver != presetVersion { // 上传的：版本文件也删（要用再上传）；随程序带的同类型插件不跟着回来
		d.dropOld(s.Type, "")
	}
	return writeState(d.root(), st)
}

// Install 见 admin.PluginManager：装上卸载了的、随程序带的插件（源码目录里那份）。编号、名称、描述、适用平台不变。
func (d *pluginDir) Install(_ context.Context, by, id string) (err error) {
	stateMu.Lock()
	defer stateMu.Unlock()
	defer func() {
		e := logEntry{Action: "install", By: by, Plugin: id, Version: presetVersion, OK: err == nil, Result: "装上了，后台编译、换进程"}
		if err != nil {
			e.Result = err.Error()
		}
		d.log(e)
	}()
	c := d.cfg().Compile
	if !c.Enabled || c.Source == "" {
		return errNoCompile
	}
	st, _, err := d.load()
	if err != nil {
		return err
	}
	s := st.Plugins[id]
	switch {
	case s == nil:
		return notFound(id)
	case !d.isPreset(s.Type):
		return &admin.PluginError{Status: http.StatusNotFound, Msg: "插件 " + nameOf(id, s, nil) + " 不在程序里：请上传安装"}
	case !s.Removed:
		return conflict("插件 %s 已安装", nameOf(id, s, nil))
	}
	s.Version, s.Removed = presetVersion, false
	return writeState(d.root(), st)
}

// 名称、描述的长度上限（字数）。
const (
	maxPluginName = 32
	maxPluginNote = 200
)

// Update 见 admin.PluginManager：改插件 id 的名称、描述、适用平台（只改 state.json，号、插件设置不动，不用重编）。
//   - 名称：去掉两头空白后 1 到 32 个字，不能和别的插件的名称相同（不分大小写）。
//   - 描述：去掉两头空白后最多 200 个字；空串表示用插件声明的说明。
//   - 适用平台：至少一个，不重复，都在平台目录里；插件要在程序里（声明的平台读得到）。和声明的一样时记 nil。
//
// 有没有号用着要去掉的平台由调用方先查（admin 有数据库）。
func (d *pluginDir) Update(ctx context.Context, by, id string, ch admin.PluginChange) error {
	if err := d.update(ctx, by, id, ch); err != nil {
		return err
	}
	if d.changed != nil {
		d.changed() // 放了 stateMu 再调：重拼快照要读 state.json（harnessesOf）
	}
	return nil
}

// update 是 Update 改 state.json 的那一半，拿着 stateMu。
func (d *pluginDir) update(_ context.Context, by, id string, ch admin.PluginChange) (err error) {
	stateMu.Lock()
	defer stateMu.Unlock()
	defer func() {
		e := logEntry{Action: "update", By: by, Plugin: id, OK: err == nil, Result: changeText(ch)}
		if err != nil {
			e.Result = err.Error()
		}
		d.log(e)
	}()
	st, _, err := d.load()
	if err != nil {
		return err
	}
	s := st.Plugins[id]
	if s == nil {
		return notFound(id)
	}
	for _, apply := range []func() error{
		func() error { return applyName(st, id, ch.Name) },
		func() error { return applyNote(s, ch.Note) },
		func() error { return applyPlatforms(id, s, ch.Platforms) },
		func() error { return applyAuths(id, s, ch.Auths) },
		func() error { return applyHarnesses(id, s, ch.Harnesses) },
	} {
		if err := apply(); err != nil {
			return err
		}
	}
	return writeState(d.root(), st)
}

// badChange 是改元数据不合规矩（400）。
func badChange(format string, a ...any) error {
	return &admin.PluginError{Status: http.StatusBadRequest, Msg: fmt.Sprintf(format, a...)}
}

// applyName 把插件 id 的名称改成 name（nil 不改）：去掉两头空白后 1 到 32 个字，不和别的插件的名称相同（不分大小写）。
func applyName(st *dirState, id string, name *string) error {
	if name == nil {
		return nil
	}
	n := strings.TrimSpace(*name)
	if c := len([]rune(n)); c == 0 || c > maxPluginName {
		return badChange("名称要 1 到 %d 个字", maxPluginName)
	}
	for other, o := range st.Plugins {
		if other != id && !(o.Removed && o.Version != presetVersion) && strings.EqualFold(nameOf(other, o, nil), n) {
			return conflict("名称 %s 已被别的插件使用", n)
		}
	}
	st.Plugins[id].Name = n
	return nil
}

// applyNote 改描述（nil 不改）：去掉两头空白后最多 200 个字；空串表示不写描述。
func applyNote(s *pluginState, note *string) error {
	if note == nil {
		return nil
	}
	n := strings.TrimSpace(*note)
	if len([]rune(n)) > maxPluginNote {
		return badChange("描述最多 %d 个字", maxPluginNote)
	}
	s.Note = n
	return nil
}

// applyAuths 改认证方式（nil 不改）：插件要在程序里；至少一个、不重复、都是插件实现了的；按实现了的先后记；
// 和实现了的一样时记 nil。
func applyAuths(id string, s *pluginState, auths *[]string) error {
	if auths == nil {
		return nil
	}
	p := plugins[s.Type]
	if p == nil {
		return conflict("插件 %s 安装完成后才能修改认证方式", nameOf(id, s, nil))
	}
	if len(*auths) == 0 {
		return badChange("请选择至少一种认证方式")
	}
	var out []string
	for _, a := range p.auths {
		if slices.Contains(*auths, string(a)) {
			out = append(out, string(a))
		}
	}
	for _, a := range *auths {
		if !slices.Contains(out, a) {
			return badChange("插件 %s 不支持认证方式 %q", nameOf(id, s, nil), a)
		}
	}
	if len(out) != len(*auths) {
		return badChange("认证方式重复")
	}
	if len(out) == len(p.auths) {
		out = nil
	}
	s.Auths = out
	return nil
}

// applyPlatforms 改适用平台（nil 不改）：插件要在程序里；平台见 checkApplicable；和声明的一样时记 nil。
func applyPlatforms(id string, s *pluginState, pfs *[]string) error {
	if pfs == nil {
		return nil
	}
	p := plugins[s.Type]
	if p == nil {
		return conflict("插件 %s 安装完成后才能修改适用平台", nameOf(id, s, nil))
	}
	names, err := checkApplicable(*pfs)
	if err != nil {
		return badChange("%v", err)
	}
	if slices.Equal(names, p.Platforms) {
		names = nil
	}
	s.Platforms = names
	return nil
}

// applyHarnesses 改客户端插件的适用客户端（nil 不改）：插件要在程序里、是客户端插件；客户端要在客户端目录里、不重复、至少一个；
// 和声明的一样时记 nil。
func applyHarnesses(id string, s *pluginState, hs *[]string) error {
	if hs == nil {
		return nil
	}
	p := clientPlugins[s.Type]
	if p == nil {
		return conflict("插件 %s 不是客户端插件，或还没安装完成：不能改适用客户端", nameOf(id, s, nil))
	}
	names, err := checkHarnesses(*hs)
	if err != nil {
		return badChange("%v", err)
	}
	if slices.Equal(names, p.Harnesses) {
		names = nil
	}
	s.Harnesses = names
	return nil
}

// changeText 是改元数据的操作日志：改了哪几项。
func changeText(ch admin.PluginChange) string {
	var parts []string
	if ch.Name != nil {
		parts = append(parts, "名称改成 "+strings.TrimSpace(*ch.Name))
	}
	if ch.Note != nil {
		parts = append(parts, "描述改了")
	}
	if ch.Platforms != nil {
		parts = append(parts, "适用平台改成 "+strings.Join(*ch.Platforms, "、"))
	}
	if ch.Harnesses != nil {
		parts = append(parts, "适用客户端改成 "+strings.Join(*ch.Harnesses, "、"))
	}
	if ch.Auths != nil {
		parts = append(parts, "认证方式改成 "+strings.Join(*ch.Auths, "、"))
	}
	return strings.Join(parts, "；")
}

// checkApplicable 查改成的适用平台：至少一个、不重复、都在平台目录里。返回去掉两头空白的平台名。
func checkApplicable(in []string) ([]string, error) {
	if len(in) == 0 {
		return nil, errors.New("请选择至少一个适用平台")
	}
	out := make([]string, 0, len(in))
	for _, n := range in {
		n = strings.TrimSpace(n)
		switch {
		case platformByName[n] == nil:
			return nil, fmt.Errorf("没有平台 %q", n)
		case slices.Contains(out, n):
			return nil, fmt.Errorf("平台 %s 重复", n)
		}
		out = append(out, n)
	}
	return out, nil
}

// editedMeta 是 state.json 里记的一个插件改过的元数据：名称（没改时是声明的显示名）、描述（没写是空串）、适用平台、
// 认证方式（没改是 nil）。
type editedMeta struct {
	name, note string
	platforms  []string
	auths      []string
}

// meta 是插件编号 → 改过的元数据（插件目录里记着的全部插件）。
func (d *pluginDir) meta() (map[string]editedMeta, error) {
	stateMu.Lock()
	defer stateMu.Unlock()
	st, _, err := d.load()
	if err != nil {
		return nil, err
	}
	out := map[string]editedMeta{}
	for id, s := range st.Plugins {
		out[id] = editedMeta{name: nameOf(id, s, nil), note: s.Note, platforms: s.Platforms, auths: s.Auths}
	}
	return out, nil
}

// load 读 state.json 和源码目录里预置的插件（调用方拿着 stateMu）：源码目录里新出现的预置插件在这里配上编号
// （名称取声明的显示名，同 bindIDs），写回 state.json。没开后台编译、没有源码目录时预置的是空的。
func (d *pluginDir) load() (*dirState, map[string]*presetInfo, error) {
	st, err := readState(d.root())
	if err != nil {
		return nil, nil, err
	}
	pre := map[string]*presetInfo{}
	if src := d.cfg().Compile.Source; src != "" {
		if p, err := presets(src); err == nil {
			pre = p
		}
	}
	added := false
	for _, typ := range slices.Sorted(maps.Keys(pre)) {
		if id, _ := st.byType(typ); id == "" {
			st.add(typ, pre[typ].title)
			added = true
		}
	}
	if syncPresetVersions(st, pre) {
		added = true
	}
	if added {
		if err := writeState(d.root(), st); err != nil {
			return nil, nil, err
		}
	}
	return st, pre, nil
}

// States 见 admin.PluginManager：插件目录里记着的、源码目录里预置的插件，合在一起按插件的 Order 排。
func (d *pluginDir) States() ([]admin.PluginState, error) {
	stateMu.Lock()
	defer stateMu.Unlock()
	cfg := d.cfg()
	st, pre, err := d.load()
	if err != nil {
		return nil, err
	}
	running := d.runningVersions()
	latest := official.Load(cfg.Dir)
	out := []admin.PluginState{}
	for id, s := range st.Plugins {
		if retiredPlugins[s.Type] != "" { // 退役的插件（例 compatible）只留在 state.json 里认旧数据，不列出来
			continue
		}
		ps := d.stateOf(id, s, pre[s.Type], running[s.Type], latest)
		if ps.Status == "removed" && ps.Origin == "upload" { // 上传的插件卸载完就没了（要用再上传）；随程序带的留着，在“可安装”里
			continue
		}
		out = append(out, ps)
	}
	slices.SortFunc(out, func(a, b admin.PluginState) int {
		ta, tb := st.Plugins[a.ID].Type, st.Plugins[b.ID].Type
		return cmp.Or(cmp.Compare(orderOf(ta, pre), orderOf(tb, pre)), cmp.Compare(ta, tb))
	})
	return out, nil
}

// stateOf 是插件 id 的状态：s 是插件目录里记的，p 是源码目录里的（没有是 nil），running 是程序里的版本。
func (d *pluginDir) stateOf(id string, s *pluginState, p *presetInfo, running string, latest official.Saved) admin.PluginState {
	var v admin.PluginVersion
	if s.Version != presetVersion && s.Version != "" {
		v, _ = readVersion(d.root(), s.Type, s.Version) // 读不到时是零值：算上游插件
	}
	ps := admin.PluginState{ID: id, Kind: kindOf(s.Type, p, v), Name: nameOf(id, s, p), Note: s.Note, Origin: "upload", Version: s.Version,
		Removed: s.Removed, Running: running, Harnesses: []string{}}
	if c := clientPlugins[s.Type]; c != nil {
		ps.Harnesses = append(ps.Harnesses, c.Harnesses...)
		if len(s.Harnesses) > 0 {
			ps.Harnesses = append([]string{}, s.Harnesses...) // 插件页改过的
		}
	}
	if p != nil || running == presetVersion { // 没开后台编译时没有源码目录：程序里的预置插件也算预置
		ps.Origin = "preset"
	}
	officialOf(&ps, d.cfg(), s.Type, latest)
	d.versionOf(&ps, s, p)
	if s.Version == presetVersion && p == nil && running != presetVersion {
		ps.Version = "" // 程序里有、源码目录里没有、插件目录记的是预置
	}
	ps.Status = statusOf(ps)
	return ps
}

// kindOf 是插件类型 typ 的种类：程序里有的照程序，没有的照源码目录 p，再没有的照上传的这一版 v（零值时算上游插件）。
func kindOf(typ string, p *presetInfo, v admin.PluginVersion) string {
	switch {
	case clientPlugins[typ] != nil:
		return admin.KindClient
	case plugins[typ] != nil:
		return admin.KindUpstream
	case p != nil && p.isClient, p == nil && v.Kind == admin.KindClient:
		return admin.KindClient
	}
	return admin.KindUpstream
}

// kindOfConvs 是上传包的种类：登记的是客户端转换器就是客户端插件（checkMeta 查过只有一种）。
func kindOfConvs(cs []convgen.Conv) string {
	for _, c := range cs {
		if c.Client {
			return admin.KindClient
		}
	}
	return admin.KindUpstream
}

// versionOf 填插件自己的版本（state.json 记的；没记时照声明的）和模拟的官方客户端名（程序里没有时照源码目录、上传的这一版）。
// 上传了还没编进程序的，显示名（没改过时）也取这一版的信息。
func (d *pluginDir) versionOf(ps *admin.PluginState, s *pluginState, p *presetInfo) {
	ps.PluginVersion = s.PluginVersion
	if ps.PluginVersion == "" {
		ps.PluginVersion = presetPluginVersion(s.Type, map[string]*presetInfo{s.Type: p})
	}
	if ps.Client == "" && p != nil {
		ps.Client = p.client
	}
	if metaOf(s.Type) != nil || p != nil || s.Version == presetVersion {
		return
	}
	if v, err := readVersion(d.root(), s.Type, s.Version); err == nil {
		if s.Name == "" && v.Title != "" {
			ps.Name = v.Title
		}
		ps.Client = v.Client
	}
}

// orderOf 是插件类型 typ 的 Order：程序里有的照程序；没有的照源码目录 pre；都没有（上传了还没编进来）是 0。
func orderOf(typ string, pre map[string]*presetInfo) int {
	if p := metaOf(typ); p != nil {
		return p.Order
	}
	if p := pre[typ]; p != nil {
		return p.order
	}
	return 0
}

// officialOf 填模拟的官方客户端（名字，和选项 client_version 现在的值：默认值加插件设置 cfg）
// 和检查更新存的最新版（official.Save）。编进程序的插件才有。
func officialOf(ps *admin.PluginState, cfg *config.Config, typ string, latest official.Saved) {
	p, ok := plugins[typ]
	if !ok {
		return
	}
	ps.Client = p.Client
	if p.Client == "" {
		return
	}
	for _, e := range p.convs {
		if e.Version == "" {
			continue
		}
		ps.ClientVersion, ps.Latest = e.Version, latest.Clients[p.Client].Latest
		if cfg != nil {
			if o, err := options(cfg, e, account.Account{Plugin: ps.ID}, nil); err == nil {
				if v := clientVersionOf(o); v != "" {
					ps.ClientVersion = v
				}
			}
		}
	}
}

// clientVersionOf 取选项结构里的 client_version（llm.Common 的 ClientVersion）；没有时是空串。
func clientVersionOf(o any) string {
	v := reflect.ValueOf(o)
	for v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return ""
		}
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct {
		return ""
	}
	if f := v.FieldByName("ClientVersion"); f.IsValid() && f.Kind() == reflect.String {
		return f.String()
	}
	return ""
}

// statusOf：卸载了还在程序里是 removing；卸载了是 removed；版本和程序里的一样是 active；别的是 pending（等编译、换进程）。
func statusOf(ps admin.PluginState) string {
	switch {
	case ps.Removed && ps.Running != "":
		return "removing"
	case ps.Removed:
		return "removed"
	case ps.Running != "" && (ps.Version == "" || ps.Running == ps.Version):
		return "active"
	default:
		return "pending"
	}
}

// runningVersions 是正在跑的程序里每个插件的版本：有构建清单时照清单，没有时（手工编的、发布的）程序里的插件都算 preset。
func (d *pluginDir) runningVersions() map[string]string {
	if d.builder != nil {
		if m := d.builder.Status().Manifest; m != nil && m.Plugins != nil {
			return m.Plugins
		}
	}
	out := map[string]string{}
	for _, p := range pluginMeta { // 上游插件和客户端插件都算（以前只算上游插件，客户端插件一直显示“安装中”）
		out[p.Name] = presetVersion
	}
	return out
}

// ---- 操作日志 ----

type logEntry = admin.PluginLogEntry

// log 追加一条操作日志（写不了只记进 rosetta 日志，不影响操作本身）。
func (d *pluginDir) log(e logEntry) {
	e.At = d.now().Format(time.RFC3339)
	b, _ := json.Marshal(e)
	root := d.root()
	if root == "" {
		return
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return
	}
	f, err := os.OpenFile(filepath.Join(root, "log.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	_, _ = f.Write(append(b, '\n'))
	_ = f.Close()
}

// Log 见 admin.PluginManager。
func (d *pluginDir) Log(limit int) ([]admin.PluginLogEntry, error) {
	b, err := os.ReadFile(filepath.Join(d.root(), "log.jsonl"))
	if errors.Is(err, fs.ErrNotExist) {
		return []admin.PluginLogEntry{}, nil
	}
	if err != nil {
		return nil, err
	}
	var out []admin.PluginLogEntry
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	for i := len(lines) - 1; i >= 0 && len(out) < limit; i-- {
		var e admin.PluginLogEntry
		if json.Unmarshal([]byte(lines[i]), &e) == nil {
			out = append(out, e)
		}
	}
	return out, nil
}
