// Package convgen 生成静态登记表 app/registry_gen.go。
//
// 它扫源码目录 root 下的 conv/*（每个子目录一个包，只看一层），按 rosetta/sdk/llm/reg 的约定找登记：
// 包级、导出的变量，值是 reg.Upstream[选项]{…}（上游转换器）、reg.Client[选项]{…}（客户端）
// 或 reg.Platform{…}（平台）的字面量，检查约定后写文件。
// 只用 go/parser 读语法树，不跑 go 命令、不联网，同一份源码生成的字节相同。
//
// 用法：go run ./cmd/convgen，生成的文件提交进仓库；app 的测试比对它和 conv/* 是否一致。
package convgen

import (
	"bufio"
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"go/ast"
	"go/build"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Out 是生成的文件（相对源码目录）。
const Out = "app/registry_gen.go"

// 登记的种类，也是登记类型在 reg 包里的名字。
const (
	kindUpstream = "Upstream"
	kindClient   = "Client"
	kindPlatform = "Platform"
)

// kinds 是全部种类，按登记表里的先后：必填的字段、中文名、登记表里的变量。
var kinds = []struct {
	name, title string
	required    []string
	doc, decl   string // 登记表里变量的说明和声明
	wrap        string // 每一项外面包的函数（空的直接写变量）
}{
	{kindUpstream, "上游转换器", []string{"Name", "Converter", "Defaults", "Platform", "Executor", "Auth"},
		"registry 是编进本程序的上游转换器，按名字排序。", "registry = []reg.UpstreamConv", "reg.OfUpstream"},
	{kindClient, "客户端", []string{"Name", "Title", "Client", "Defaults"},
		"clientRegistry 是编进本程序的客户端，按名字排序。", "clientRegistry = []reg.ClientConv", "reg.OfClient"},
	{kindPlatform, "平台", []string{"Name", "Title"},
		"platformRegistry 是编进本程序的平台，按名字排序。", "platformRegistry = []reg.Platform", ""},
}

// kindIndex 是种类 name 在 kinds 里的下标。
func kindIndex(name string) int {
	for i := range kinds {
		if kinds[i].name == name {
			return i
		}
	}
	return -1
}

// idRe 是平台名、客户端 ID 的写法（它们也是配置段的键）。
var idRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

// Conv 是扫到的一个登记。
type Conv struct {
	Kind     string // kindUpstream、kindClient、kindPlatform
	Name     string // 实现名、客户端 ID 或平台名
	Pkg      string // 包名
	Path     string // 导入路径
	Var      string // 登记的变量名
	Platform string // 上游转换器属于哪个平台；别的种类为空
}

// Scan 扫 root/conv/*，返回全部登记（按种类、名字排序）。不合约定的一次全报出来。
func Scan(root string) ([]Conv, error) {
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
		cs, pkg, err := scanPkg(filepath.Join(root, rel), rel, mod)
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
	slices.SortFunc(out, func(a, b Conv) int {
		return cmp.Or(cmp.Compare(kindIndex(a.Kind), kindIndex(b.Kind)), cmp.Compare(a.Name, b.Name))
	})
	if len(errs) == 0 { // 有包没扫成时登记不全，再查只会多报
		errs = check(out)
	}
	return out, errors.Join(errs...)
}

// check 查全部登记合起来对不对：同一种里名字不重复，平台名和客户端 ID 合规矩，转换器的平台登记了，每个平台都有转换器。
func check(cs []Conv) []error {
	var errs []error
	platforms, used := map[string]bool{}, map[string]bool{}
	for i, c := range cs {
		if i > 0 && cs[i-1].Kind == c.Kind && cs[i-1].Name == c.Name {
			p := cs[i-1]
			errs = append(errs, fmt.Errorf("%s名字 %s 重复：%s 的 %s 和 %s 的 %s", kinds[kindIndex(c.Kind)].title, c.Name, p.Path, p.Var, c.Path, c.Var))
		}
		switch {
		case c.Kind == kindUpstream:
			used[c.Platform] = true
			continue
		case !idRe.MatchString(c.Name):
			errs = append(errs, fmt.Errorf("%s 的 %s：名字 %q 要小写字母开头，只用小写字母、数字、下划线，最多 32 个字符", c.Path, c.Var, c.Name))
		}
		if c.Kind == kindPlatform {
			platforms[c.Name] = true
		}
	}
	for _, c := range cs {
		switch {
		case c.Kind == kindUpstream && !platforms[c.Platform]:
			errs = append(errs, fmt.Errorf("%s 的 %s：平台 %s 没有登记（reg.Platform）", c.Path, c.Var, c.Platform))
		case c.Kind == kindPlatform && !used[c.Name]:
			errs = append(errs, fmt.Errorf("平台 %s（%s 的 %s）没有转换器", c.Name, c.Path, c.Var))
		}
	}
	if len(used) == 0 {
		errs = append(errs, errors.New("conv/ 下没有登记任何转换器（约定见 rosetta/sdk/llm/reg）"))
	}
	return errs
}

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
	case lit == nil && k != "":
		return Conv{}, false, fmt.Errorf("登记要写成字面量 var %s = %s.%s{…}", name.Name, alias, k)
	case lit == nil:
		return Conv{}, false, nil
	case !name.IsExported():
		return Conv{}, false, errors.New("登记的变量要导出（首字母大写）")
	}
	fields, err := readDef(lit, kinds[kindIndex(kind)].required)
	if err != nil {
		return Conv{}, false, err
	}
	c := Conv{Kind: kind, Var: name.Name, Name: litValue(fields["Name"], consts)}
	if c.Name == "" {
		return Conv{}, false, errors.New("Name 要是不空的字符串常量（直接写 \"codex\"，或写本包的 const）")
	}
	if kind == kindUpstream {
		if c.Platform = litValue(fields["Platform"], consts); c.Platform == "" {
			return Conv{}, false, errors.New("Platform 要是不空的字符串常量（直接写平台名，或写本包的 const）")
		}
	}
	return c, true, nil
}

// readDef 读登记字面量的字段：都要按名字写，必填的（required）都有。
func readDef(lit *ast.CompositeLit, required []string) (map[string]ast.Expr, error) {
	fields := map[string]ast.Expr{}
	for _, e := range lit.Elts {
		kv, ok := e.(*ast.KeyValueExpr)
		if !ok {
			return nil, errors.New("字段要按名字写（Name: …）")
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
		return nil, fmt.Errorf("缺 %s", strings.Join(missing, "、"))
	}
	return fields, nil
}

// litValue 是字段值的字符串：字面量，或本包的字符串常量；别的写法是空串。
func litValue(e ast.Expr, consts map[string]string) string {
	switch v := e.(type) {
	case *ast.BasicLit:
		if v.Kind == token.STRING {
			s, _ := strconv.Unquote(v.Value)
			return s
		}
	case *ast.Ident:
		return consts[v.Name]
	}
	return ""
}

// regKind 报告 t 是不是登记类型：<alias>.Upstream[…]、<alias>.Client[…]、<alias>.Platform 回类型名，别的回空串。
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
	if n := sel.Sel.Name; kindIndex(n) >= 0 {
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
func Generate(root string) ([]byte, error) {
	cs, err := Scan(root)
	if err != nil {
		return nil, fmt.Errorf("登记不合约定：\n%w", err)
	}
	mod, err := modulePath(filepath.Join(root, "go.mod"))
	if err != nil {
		return nil, err
	}
	paths := []string{mod + "/sdk/llm/reg"}
	for _, c := range cs {
		paths = append(paths, c.Path)
	}
	slices.Sort(paths)
	var b bytes.Buffer
	b.WriteString("// Code generated by convgen from conv/*. DO NOT EDIT.\n")
	b.WriteString("// 重新生成：go run ./cmd/convgen（约定见 rosetta/sdk/llm/reg）。\n\npackage app\n\nimport (\n")
	for _, p := range slices.Compact(paths) {
		fmt.Fprintf(&b, "\t%q\n", p)
	}
	b.WriteString(")\n")
	for _, k := range kinds {
		fmt.Fprintf(&b, "\n// %s\nvar %s{\n", k.doc, k.decl)
		for _, c := range cs {
			if c.Kind != k.name {
				continue
			}
			item := c.Pkg + "." + c.Var
			if k.wrap != "" {
				item = k.wrap + "(" + item + ")"
			}
			fmt.Fprintf(&b, "\t%s, // %s\n", item, c.Name)
		}
		b.WriteString("}\n")
	}
	return format.Source(b.Bytes())
}

// Write 生成登记表，写进 root/app/registry_gen.go。
func Write(root string) error {
	b, err := Generate(root)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(root, Out), b, 0o644)
}
