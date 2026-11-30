// Package convgen 生成转换器的登记表（设计稿 plan-core-sdk.md 第十一节 1C）。
//
// 它扫源码目录 root 下的 conv/*（每个子目录一个包，只看一层），按 rosetta/sdk/llm/reg 的约定找登记：
// 包级、导出的变量，值是 reg.Upstream[选项]{…}（上游转换器）、reg.Client[选项]{…}（客户端转换器）
// 或 reg.Plugin{…}（插件的元数据）的字面量。检查约定，写 app/registry_gen.go。
// 只用 go/parser 读语法树，不跑 go 命令、不联网，同一份源码生成的字节相同。
//
// 两处用它：
//  1. 开发时 go run ./cmd/convgen，生成的文件提交进仓库；app 的测试比对它和 conv/* 是否一致；
//  2. 后台编译做源码快照时（app/compile.go）在快照里重新生成，再算哈希、改只读。所以编译工作区里加一个转换器只要放一个包。
package convgen

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/build"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// Out 是生成的文件（相对源码目录）。
const Out = "app/registry_gen.go"

// required 是登记必填的字段：上游转换器（reg.Upstream）、客户端转换器（reg.Client）和插件（reg.Plugin）各一组。
// 上游插件的 reg.Plugin 另要 Platforms（客户端插件没有平台），扫完按插件登记了哪种转换器再查（checkKinds）。
var required = map[string][]string{
	"Upstream": {"Name", "Converter", "Defaults", "Plugin", "Executor", "Auth"},
	"Client":   {"Name", "Client", "Defaults", "Plugin"},
	"Plugin":   {"Name", "Title"},
}

// Conv 是扫到的一个登记。
type Conv struct {
	Name   string // 实现名（插件是插件名）
	Pkg    string // 登记表里引用它的名字：包名；上传的插件（conv/up_<插件名>/）用目录名，导入时写别名（包名可以和预置的一样）
	Alias  bool   // 导入时要写别名 Pkg（包名和目录名不一样）
	Path   string // 导入路径
	Var    string // 登记的变量名
	Plugin bool   // 是插件的元数据（reg.Plugin），不是转换器
	Client bool   // 是客户端转换器（reg.Client）；Plugin、Client 都假时是上游转换器（reg.Upstream）
	// Owner 是它属于哪个插件：转换器是字面量里的 Plugin 字段，插件的元数据是 Name 自己。
	Owner string
	// Fields 是字面量里写了的字段：字段名 → 值（字符串字面量或本包的字符串常量时是它的值，别的写法是空串）。
	// 插件管理（app/plugindir.go）用它查上传的插件有没有元数据：显示名、说明、认证方式、默认地址。
	Fields map[string]string
}

// Scan 扫 root/conv/*，返回全部登记（按名字排序）。不合约定的一次全报出来。
func Scan(root string) ([]Conv, error) { return ScanKeep(root, nil) }

// ScanKeep 同 Scan，只留 keep 说留的登记（keep 为 nil 时全留）。插件管理用它把卸载了的、换成上传版本的插件从登记表里去掉：
// 包还在快照里（一个包里可能还有别的插件），但不登记就不会被导入、不进程序。
func ScanKeep(root string, keep func(Conv) bool) ([]Conv, error) {
	mod, err := modulePath(filepath.Join(root, "go.mod"))
	if err != nil {
		return nil, err
	}
	dirs, err := os.ReadDir(filepath.Join(root, "conv"))
	if err != nil {
		return nil, err
	}
	var out []Conv
	var errs []error
	pkgs := map[string]string{} // 包名 → 目录
	for _, d := range dirs {
		if !d.IsDir() || strings.HasPrefix(d.Name(), ".") || strings.HasPrefix(d.Name(), "_") || d.Name() == "testdata" {
			continue
		}
		rel := "conv/" + d.Name()
		cs, pkg, err := scanDir(root, rel, d.Name(), mod, keep)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if len(cs) == 0 {
			continue
		}
		if other, dup := pkgs[pkg]; dup {
			errs = append(errs, fmt.Errorf("%s 和 %s 的包名都是 %s：登记表里分不开，改一个包名", other, rel, pkg))
			continue
		}
		pkgs[pkg] = rel
		out = append(out, cs...)
	}
	errs = append(errs, sortCheck(out)...)
	errs = append(errs, checkKinds(out)...)
	if len(errs) == 0 && !slices.ContainsFunc(out, func(c Conv) bool { return !c.Plugin && !c.Client }) {
		errs = append(errs, errors.New("conv/ 下没有登记任何转换器（约定见 rosetta/sdk/llm/reg）"))
	}
	return out, errors.Join(errs...)
}

// scanDir 扫一个包目录 conv/<name>，返回留下的登记和登记表里引用它的名字。
func scanDir(root, rel, name, mod string, keep func(Conv) bool) ([]Conv, string, error) {
	cs, pkg, err := scanPkg(filepath.Join(root, rel), rel, mod)
	if err != nil {
		return nil, "", err
	}
	if strings.HasPrefix(name, "up_") && pkg != name && token.IsIdentifier(name) {
		pkg = name // 导入时写别名：上传的插件包名可以和预置的一样（例：新版 codex 放在 conv/up_codex/，包名还是 codex）
		for i := range cs {
			cs[i].Pkg, cs[i].Alias = pkg, true
		}
	}
	if keep != nil {
		cs = slices.DeleteFunc(cs, func(c Conv) bool { return !keep(c) })
	}
	return cs, pkg, nil
}

// sortCheck 把登记排好（上游转换器、客户端转换器、插件，各按名字），报出重复的名字。
func sortCheck(out []Conv) []error {
	sort.Slice(out, func(i, j int) bool {
		if ki, kj := out[i].kind(), out[j].kind(); ki != kj {
			return ki < kj
		}
		return out[i].Name < out[j].Name
	})
	var errs []error
	for i := 1; i < len(out); i++ {
		if a, b := out[i-1], out[i]; a.Name == b.Name && a.kind() == b.kind() {
			what := [...]string{"上游转换器", "客户端转换器", "插件"}[a.kind()]
			errs = append(errs, fmt.Errorf("%s名字 %s 重复：%s 的 %s 和 %s 的 %s", what, a.Name, a.Path, a.Var, b.Path, b.Var))
		}
	}
	return errs
}

// kind 是登记的种类，排序和查重名用：0 上游转换器、1 客户端转换器、2 插件。
func (c Conv) kind() int {
	switch {
	case c.Plugin:
		return 2
	case c.Client:
		return 1
	}
	return 0
}

// checkKinds 查每个插件只登记一种转换器（上游插件只有 reg.Upstream，客户端插件只有 reg.Client），上游插件写了 Platforms。
func checkKinds(out []Conv) []error {
	kinds := map[string]map[bool]bool{} // 插件名 → 登记了哪种（真是客户端转换器）
	for _, c := range out {
		if !c.Plugin {
			if kinds[c.Owner] == nil {
				kinds[c.Owner] = map[bool]bool{}
			}
			kinds[c.Owner][c.Client] = true
		}
	}
	var errs []error
	for _, c := range out {
		k := kinds[c.Name]
		switch {
		case !c.Plugin:
		case k[true] && k[false]:
			errs = append(errs, fmt.Errorf("插件 %s（%s）既登记了上游转换器又登记了客户端转换器：一个插件只做一种，分成两个插件", c.Name, c.Path))
		case k[false]:
			if _, ok := c.Fields["Platforms"]; !ok {
				errs = append(errs, fmt.Errorf("上游插件 %s（%s 的 %s）缺 Platforms", c.Name, c.Path, c.Var))
			}
		}
	}
	return errs
}

// ScanPkg 读一个包目录 dir 的非测试文件，找登记（不排序、不查重名）。rel 是它在源码里的相对路径（例 conv/kimi），
// mod 是模块路径（例 rosetta）。返回登记和包名；目录里没有 .go 文件时包名是空串。插件管理查上传的包用它。
func ScanPkg(dir, rel, mod string) ([]Conv, string, error) { return scanPkg(dir, rel, mod) }

// scanPkg 读一个包的非测试文件，找登记。
func scanPkg(dir, rel, mod string) ([]Conv, string, error) {
	fset := token.NewFileSet()
	files, err := parseDir(fset, dir, rel)
	if err != nil || len(files) == 0 {
		return nil, "", err
	}
	pkg := files[0].Name.Name
	consts := stringConsts(files)
	var out []Conv
	var errs []error
	for _, f := range files {
		alias := importName(f, mod+"/sdk/llm/reg")
		if alias == "" {
			continue
		}
		for _, vs := range varSpecs(f) {
			for i, name := range vs.Names {
				where := fmt.Sprintf("%s 的 %s（%s）", rel, name.Name, fset.Position(name.Pos()))
				c, ok, err := readVar(vs, i, alias, consts)
				if err != nil {
					errs = append(errs, fmt.Errorf("%s：%w", where, err))
				}
				if ok {
					c.Pkg, c.Path = pkg, mod+"/"+rel
					out = append(out, c)
				}
			}
		}
	}
	return out, pkg, errors.Join(errs...)
}

// parseDir 解析目录里参与构建的非测试 .go 文件（按构建约束筛）。
func parseDir(fset *token.FileSet, dir, rel string) ([]*ast.File, error) {
	es, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var files []*ast.File
	for _, e := range es {
		n := e.Name()
		if e.IsDir() || !strings.HasSuffix(n, ".go") || strings.HasSuffix(n, "_test.go") {
			continue
		}
		if ok, err := build.Default.MatchFile(dir, n); err != nil || !ok {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(dir, n), nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, fmt.Errorf("%s：%w", rel, err)
		}
		files = append(files, f)
	}
	return files, nil
}

// varSpecs 是文件里包级 var 声明的每一项。
func varSpecs(f *ast.File) []*ast.ValueSpec {
	var out []*ast.ValueSpec
	for _, decl := range f.Decls {
		if g, ok := decl.(*ast.GenDecl); ok && g.Tok == token.VAR {
			for _, spec := range g.Specs {
				out = append(out, spec.(*ast.ValueSpec))
			}
		}
	}
	return out
}

// readVar 看 var 声明 vs 的第 i 个变量是不是登记。是登记返回 ok；是登记但不合约定、或声明成登记类型却不是字面量，返回错误。
func readVar(vs *ast.ValueSpec, i int, alias string, consts map[string]string) (Conv, bool, error) {
	name := vs.Names[i]
	var lit *ast.CompositeLit
	kind := ""
	if i < len(vs.Values) {
		if l, ok := vs.Values[i].(*ast.CompositeLit); ok {
			if kind = regKind(l.Type, alias); kind != "" {
				lit = l
			}
		}
	}
	switch k := regKind(vs.Type, alias); {
	case lit == nil && (k == "Upstream" || k == "Client"):
		return Conv{}, false, fmt.Errorf("登记要写成字面量 var %s = %s.%s[选项]{…}", name.Name, alias, k)
	case lit == nil && k == "Plugin":
		return Conv{}, false, fmt.Errorf("登记要写成字面量 var %s = %s.Plugin{…}", name.Name, alias)
	case lit == nil:
		return Conv{}, false, nil
	case !name.IsExported():
		return Conv{}, false, errors.New("登记的变量要导出（首字母大写）")
	}
	c, err := readDef(lit, required[kind], consts)
	if err != nil {
		return Conv{}, false, err
	}
	c.Var, c.Plugin, c.Client = name.Name, kind == "Plugin", kind == "Client"
	c.Owner = c.Name
	if !c.Plugin {
		if c.Owner = c.Fields["Plugin"]; c.Owner == "" {
			return Conv{}, false, errors.New("Plugin 要是不空的字符串常量（直接写插件名，或写本包的 const）")
		}
	}
	return c, true, nil
}

// readDef 查一个 reg.Upstream、reg.Client 或 reg.Plugin 字面量：字段都按名字写、必填的（required）都有、Name 是不空的字符串常量。
func readDef(lit *ast.CompositeLit, required []string, consts map[string]string) (Conv, error) {
	fields := map[string]ast.Expr{}
	for _, e := range lit.Elts {
		kv, ok := e.(*ast.KeyValueExpr)
		if !ok {
			return Conv{}, errors.New("字段要按名字写（Name: …）")
		}
		if k, ok := kv.Key.(*ast.Ident); ok {
			fields[k.Name] = kv.Value
		}
	}
	var missing []string
	for _, k := range required {
		if fields[k] == nil {
			missing = append(missing, k)
		}
	}
	if len(missing) > 0 {
		return Conv{}, fmt.Errorf("缺 %s", strings.Join(missing, "、"))
	}
	vals := make(map[string]string, len(fields))
	for k, e := range fields {
		vals[k] = litValue(e, consts)
	}
	if vals["Name"] == "" {
		return Conv{}, errors.New("Name 要是不空的字符串常量（直接写 \"codex\"，或写本包的 const）")
	}
	return Conv{Name: vals["Name"], Fields: vals}, nil
}

// litValue 是字段值的字面量：字符串（或本包的字符串常量）、整数（例：reg.Plugin 的 Order: -30）；别的写法是空串。
func litValue(e ast.Expr, consts map[string]string) string {
	switch v := e.(type) {
	case *ast.BasicLit:
		switch v.Kind {
		case token.STRING:
			s, _ := strconv.Unquote(v.Value)
			return s
		case token.INT:
			return v.Value
		}
	case *ast.UnaryExpr:
		if lit, ok := v.X.(*ast.BasicLit); ok && v.Op == token.SUB && lit.Kind == token.INT {
			return "-" + lit.Value
		}
	case *ast.Ident:
		return consts[v.Name]
	}
	return ""
}

// regKind 报告 t 是不是登记类型：<alias>.Upstream[…]、<alias>.Client[…]、<alias>.Plugin 回类型名，别的回空串。
func regKind(t ast.Expr, alias string) string {
	var x ast.Expr
	switch v := t.(type) {
	case *ast.IndexExpr:
		x = v.X
	case *ast.IndexListExpr:
		x = v.X
	case *ast.SelectorExpr:
		x = v // Upstream、Client 没写类型参数：编译器会报
	default:
		return ""
	}
	sel, ok := x.(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	if id, ok := sel.X.(*ast.Ident); !ok || id.Name != alias {
		return ""
	}
	if n := sel.Sel.Name; n == "Upstream" || n == "Client" || n == "Plugin" {
		return n
	}
	return ""
}

// importName 是文件 f 导入 path 用的名字；没导入是空串。
func importName(f *ast.File, path string) string {
	for _, im := range f.Imports {
		p, _ := strconv.Unquote(im.Path.Value)
		if p != path {
			continue
		}
		if im.Name != nil {
			return im.Name.Name
		}
		return path[strings.LastIndex(path, "/")+1:]
	}
	return ""
}

// stringConsts 是包里写成字符串字面量的常量：名字 → 值。
func stringConsts(files []*ast.File) map[string]string {
	m := map[string]string{}
	for _, f := range files {
		for _, decl := range f.Decls {
			g, ok := decl.(*ast.GenDecl)
			if !ok || g.Tok != token.CONST {
				continue
			}
			for _, spec := range g.Specs {
				vs := spec.(*ast.ValueSpec)
				for i, n := range vs.Names {
					if i >= len(vs.Values) {
						continue
					}
					if b, ok := vs.Values[i].(*ast.BasicLit); ok && b.Kind == token.STRING {
						m[n.Name], _ = strconv.Unquote(b.Value)
					}
				}
			}
		}
	}
	return m
}

// ModulePath 读 go.mod 的 module 行（例 rosetta）。
func ModulePath(gomod string) (string, error) { return modulePath(gomod) }

// modulePath 读 go.mod 的 module 行。
func modulePath(gomod string) (string, error) {
	b, err := os.ReadFile(gomod)
	if err != nil {
		return "", err
	}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		if m, ok := strings.CutPrefix(strings.TrimSpace(sc.Text()), "module "); ok {
			return strings.Trim(strings.TrimSpace(m), `"`), nil
		}
	}
	return "", fmt.Errorf("%s 里没有 module 行", gomod)
}

// Generate 扫 root，返回登记表文件的内容。
func Generate(root string) ([]byte, error) { return GenerateKeep(root, nil) }

// GenerateKeep 同 Generate，只登记 keep 说留的（见 ScanKeep）。
func GenerateKeep(root string, keep func(Conv) bool) ([]byte, error) {
	cs, err := ScanKeep(root, keep)
	if err != nil {
		return nil, fmt.Errorf("转换器登记不合约定：\n%w", err)
	}
	mod, err := modulePath(filepath.Join(root, "go.mod"))
	if err != nil {
		return nil, err
	}
	imports := map[string]bool{mod + "/sdk/llm/reg": true}
	alias := map[string]string{}
	for _, c := range cs {
		imports[c.Path] = true
		if c.Alias {
			alias[c.Path] = c.Pkg + " "
		}
	}
	paths := make([]string, 0, len(imports))
	for p := range imports {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	var b bytes.Buffer
	b.WriteString("// Code generated by convgen from conv/*. DO NOT EDIT.\n")
	b.WriteString("// 重新生成：go run ./cmd/convgen（约定见 rosetta/sdk/llm/reg）。\n\npackage app\n\nimport (\n")
	for _, p := range paths {
		fmt.Fprintf(&b, "\t%s%q\n", alias[p], p)
	}
	b.WriteString(")\n\n// registry 是编进本程序的上游转换器，按名字排序。\nvar registry = []reg.UpstreamConv{\n")
	for _, c := range cs {
		if c.kind() == 0 {
			fmt.Fprintf(&b, "\treg.OfUpstream(%s.%s), // %s\n", c.Pkg, c.Var, c.Name)
		}
	}
	b.WriteString("}\n\n// clientRegistry 是编进本程序的客户端转换器，按名字排序。\nvar clientRegistry = []reg.ClientConv{\n")
	for _, c := range cs {
		if c.Client {
			fmt.Fprintf(&b, "\treg.OfClient(%s.%s), // %s\n", c.Pkg, c.Var, c.Name)
		}
	}
	b.WriteString("}\n\n// pluginMeta 是编进本程序的插件的元数据，按名字排序。\nvar pluginMeta = []reg.Plugin{\n")
	for _, c := range cs {
		if c.Plugin {
			fmt.Fprintf(&b, "\t%s.%s, // %s\n", c.Pkg, c.Var, c.Name)
		}
	}
	b.WriteString("}\n")
	return format.Source(b.Bytes())
}

// Write 生成登记表，写进 root/app/registry_gen.go（已有的先删掉，只读的也能换）。
func Write(root string) error { return WriteKeep(root, nil) }

// WriteKeep 同 Write，只登记 keep 说留的（见 ScanKeep）。
func WriteKeep(root string, keep func(Conv) bool) error {
	b, err := GenerateKeep(root, keep)
	if err != nil {
		return err
	}
	p := filepath.Join(root, Out)
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return os.WriteFile(p, b, 0o644)
}
