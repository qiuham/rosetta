// Package devkit 是开发时的检查：选项不遗漏（optlint）。
package devkit

import (
	"cmp"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// 选项不遗漏的检查（名字暂定 optlint；用户 11-27 定“转换器里每一个值都做成选项，只有请求的结构留代码”）。
//
// 扫转换器和执行器包的非测试代码，找出像“值”的字面量：
//   - url：字符串里有 http://、https://、ws://、wss://（地址、授权地址、令牌地址……）；
//   - header：请求头的值写死在代码里：convert.Field{Value: "…"}、opt.Set(h, 名字, "…")；
//   - path：上游请求的路径写死：convert.OutRequest{Path: "…"}；
//   - duration：time.Duration 常量：5 * time.Minute、time.Second、time.Duration(30)。
//
// 不在白名单（Allow，文件 devkit/optlint-allow.yaml）里的就算漏了：要么改成选项（默认值写进 official.yaml），
// 要么加进白名单并写明为什么是“结构”。白名单里没用上的行也报出来（值已经改成选项了，白名单要跟着删）。
// 头名、JSON 字段名、事件类型这些是结构，不查。

// Hit 是一处像“值”的字面量。同一个文件里同一种、同一段文字的算一处。
type Hit struct {
	File string `yaml:"file"` // 相对仓库根，例 conv/codex/conv.go
	Kind string `yaml:"kind"` // url、header、path、duration
	Text string `yaml:"text"` // 字面量原文；header 写成 "名字: 值"
	Line int    `yaml:"-"`    // 第一处的行号（只给人看，不进白名单：行号常变）
}

// Allow 是白名单的一行：Hit 的三项加上理由。
type Allow struct {
	File string `yaml:"file"`
	Kind string `yaml:"kind"`
	Text string `yaml:"text"`
	Why  string `yaml:"why"` // 为什么写死：“结构：…”或“值（暂留，未做成选项）：…”
}

func (a Allow) key() string { return a.File + "\x00" + a.Kind + "\x00" + a.Text }
func (h Hit) key() string   { return h.File + "\x00" + h.Kind + "\x00" + h.Text }

// ConvDirs 是要查的包（相对仓库根）：conv/ 下全部的包，加上各平台的执行器（框架自己的 executor、executor/oauth 不算），
// 加上平台登记的通用上游所在的 SDK 格式包（sdk/format/*，v5-deepseek 从 conv/anthropic、conv/codex、conv/chat 搬去）。
func ConvDirs(root string) ([]string, error) {
	es, err := os.ReadDir(filepath.Join(root, "conv"))
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range es {
		if e.IsDir() {
			out = append(out, "conv/"+e.Name())
		}
	}
	for _, n := range []string{"anthropic", "openai", "google", "deepseek", "apikey"} {
		out = append(out, "executor/"+n)
	}
	for _, n := range []string{"claude", "chat", "responses"} {
		out = append(out, "sdk/format/"+n)
	}
	return out, nil
}

// Scan 扫 root 下 dirs 里的非测试 .go 文件，返回全部 Hit（按文件、种类、文字排好）。
func Scan(root string, dirs []string) ([]Hit, error) {
	seen := map[string]bool{}
	var out []Hit
	fset := token.NewFileSet()
	for _, d := range dirs {
		ms, err := filepath.Glob(filepath.Join(root, d, "*.go"))
		if err != nil {
			return nil, err
		}
		for _, m := range ms {
			if strings.HasSuffix(m, "_test.go") {
				continue
			}
			f, err := parser.ParseFile(fset, m, nil, 0)
			if err != nil {
				return nil, err
			}
			rel := filepath.ToSlash(strings.TrimPrefix(m, root+string(filepath.Separator)))
			for _, h := range scanFile(fset, f, rel) {
				if !seen[h.key()] {
					seen[h.key()] = true
					out = append(out, h)
				}
			}
		}
	}
	slices.SortFunc(out, func(a, b Hit) int {
		return cmp.Or(cmp.Compare(a.File, b.File), cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Text, b.Text))
	})
	return out, nil
}

// durationUnits 是 time 包里的时长常量。
var durationUnits = map[string]bool{"Nanosecond": true, "Microsecond": true, "Millisecond": true, "Second": true, "Minute": true, "Hour": true}

func scanFile(fset *token.FileSet, f *ast.File, rel string) []Hit {
	var out []Hit
	ast.Inspect(f, func(n ast.Node) bool {
		kind, text, descend := classify(n)
		if kind != "" {
			out = append(out, Hit{File: rel, Kind: kind, Text: text, Line: fset.Position(n.Pos()).Line})
		}
		return descend
	})
	return out
}

// classify 看一个语法节点像不像“值”：返回种类、文字（不像时种类为空）和要不要往里看。
func classify(n ast.Node) (kind, text string, descend bool) {
	switch x := n.(type) {
	case *ast.BasicLit:
		if s, ok := str(x); ok && hasURL(s) {
			return "url", s, true
		}
	case *ast.CompositeLit:
		return literalHit(x)
	case *ast.CallExpr:
		return callHit(x)
	case *ast.BinaryExpr:
		return durationHit(x)
	case *ast.SelectorExpr:
		if isUnit(x) {
			return "duration", src(x), true
		}
	}
	return "", "", true
}

// literalHit：convert.Field{Value: "…"} 是请求头的值；convert.OutRequest{Path: "…"} 是路径。
func literalHit(x *ast.CompositeLit) (string, string, bool) {
	switch typeName(x.Type) {
	case "convert.Field":
		if v, ok := str(field(x, "Value")); ok && v != "" {
			name, _ := str(field(x, "Name"))
			return "header", name + ": " + v, true
		}
	case "convert.OutRequest":
		if v, ok := str(field(x, "Path")); ok && v != "" {
			return "path", v, true
		}
	}
	return "", "", true
}

// callHit：opt.Set(h, 名字, "…") 是请求头的值；time.Duration(数字) 是时长。
func callHit(x *ast.CallExpr) (string, string, bool) {
	switch typeName(x.Fun) {
	case "opt.Set":
		if len(x.Args) == 3 {
			if v, ok := str(x.Args[2]); ok && v != "" {
				name, _ := str(x.Args[1])
				return "header", name + ": " + v, true
			}
		}
	case "time.Duration":
		if len(x.Args) != 1 {
			break
		}
		if _, ok := x.Args[0].(*ast.BasicLit); ok {
			return "duration", src(x), false
		}
	}
	return "", "", true
}

// durationHit：数字乘时长常量（5 * time.Minute）是值；变量乘、除时长常量（time.Duration(o.Wait) * time.Second）是换单位，是结构。
func durationHit(x *ast.BinaryExpr) (string, string, bool) {
	if !isUnit(x.X) && !isUnit(x.Y) {
		return "", "", true
	}
	_, litX := x.X.(*ast.BasicLit)
	_, litY := x.Y.(*ast.BasicLit)
	if x.Op == token.MUL && (litX || litY) {
		return "duration", src(x), false
	}
	return "", "", false
}

// src 是时长表达式的原文。
func src(e ast.Expr) string {
	var b strings.Builder
	_ = printExpr(&b, e)
	return b.String()
}

// isUnit：e 是 time.Second 这类时长常量。
func isUnit(e ast.Expr) bool {
	s, ok := e.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	id, ok := s.X.(*ast.Ident)
	return ok && id.Name == "time" && durationUnits[s.Sel.Name]
}

func hasURL(s string) bool {
	for _, p := range []string{"http://", "https://", "ws://", "wss://"} {
		if strings.Contains(s, p) {
			return true
		}
	}
	return false
}

func str(e ast.Expr) (string, bool) {
	l, ok := e.(*ast.BasicLit)
	if !ok || l.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(l.Value)
	return s, err == nil
}

func field(c *ast.CompositeLit, name string) ast.Expr {
	for _, e := range c.Elts {
		if kv, ok := e.(*ast.KeyValueExpr); ok {
			if id, ok := kv.Key.(*ast.Ident); ok && id.Name == name {
				return kv.Value
			}
		}
	}
	return nil
}

// typeName 是 pkg.Name 形式的名字；不是这种形式时为空。
func typeName(e ast.Expr) string {
	s, ok := e.(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	id, ok := s.X.(*ast.Ident)
	if !ok {
		return ""
	}
	return id.Name + "." + s.Sel.Name
}

// printExpr 写出时长表达式的原文（只认数字、时长常量、乘法、括号、标识符和 time.Duration(…)）。
func printExpr(b *strings.Builder, e ast.Expr) error {
	switch x := e.(type) {
	case *ast.BasicLit:
		b.WriteString(x.Value)
	case *ast.Ident:
		b.WriteString(x.Name)
	case *ast.SelectorExpr:
		if err := printExpr(b, x.X); err != nil {
			return err
		}
		b.WriteString("." + x.Sel.Name)
	case *ast.BinaryExpr:
		_ = printExpr(b, x.X)
		b.WriteString(" " + x.Op.String() + " ")
		_ = printExpr(b, x.Y)
	case *ast.ParenExpr:
		b.WriteString("(")
		_ = printExpr(b, x.X)
		b.WriteString(")")
	case *ast.CallExpr:
		_ = printExpr(b, x.Fun)
		b.WriteString("(")
		for i, a := range x.Args {
			if i > 0 {
				b.WriteString(", ")
			}
			_ = printExpr(b, a)
		}
		b.WriteString(")")
	default:
		b.WriteString("…")
	}
	return nil
}

// LoadAllow 读白名单。每行都要写理由；同一项不许写两次。
func LoadAllow(path string) ([]Allow, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var out []Allow
	if err := yaml.Unmarshal(b, &out); err != nil {
		return nil, fmt.Errorf("%s：%w", path, err)
	}
	seen := map[string]bool{}
	for _, a := range out {
		switch {
		case strings.TrimSpace(a.Why) == "":
			return nil, fmt.Errorf("%s：%s 的 %q 没写理由", path, a.File, a.Text)
		case seen[a.key()]:
			return nil, fmt.Errorf("%s：%s 的 %q 写了两次", path, a.File, a.Text)
		}
		seen[a.key()] = true
	}
	return out, nil
}

// Check 拿 hits 和白名单比：返回不在白名单里的（漏了的值）和白名单里没用上的。
func Check(hits []Hit, allow []Allow) (missing []Hit, unused []Allow) {
	in := map[string]bool{}
	for _, a := range allow {
		in[a.key()] = true
	}
	used := map[string]bool{}
	for _, h := range hits {
		if in[h.key()] {
			used[h.key()] = true
		} else {
			missing = append(missing, h)
		}
	}
	for _, a := range allow {
		if !used[a.key()] {
			unused = append(unused, a)
		}
	}
	return missing, unused
}

// Baseline 把 hits 写成白名单：已有的行留着原来的理由，新的写 why。
func Baseline(hits []Hit, old []Allow, why string) []Allow {
	reasons := map[string]string{}
	for _, a := range old {
		reasons[a.key()] = a.Why
	}
	out := make([]Allow, 0, len(hits))
	for _, h := range hits {
		a := Allow{File: h.File, Kind: h.Kind, Text: h.Text, Why: why}
		if r, ok := reasons[a.key()]; ok {
			a.Why = r
		}
		out = append(out, a)
	}
	return out
}
