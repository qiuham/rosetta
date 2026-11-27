package config

import (
	"bytes"
	"errors"
	"fmt"
	"reflect"
	"strings"

	"go.yaml.in/yaml/v3"
)

// 网页改插件设置（第 2 层，rosetta.yaml 的 plugin_settings.<插件>；设计稿 ux-redesign-draft.md 第四节“保存流程”）。
// 存盘仍是 YAML，网页和接口之间是 JSON（JSON 是 YAML 的子集，直接按 YAML 解）。写回时留住注释和别处的写法：
//  1. 按 yaml.Node 改：只换 plugin_settings.<插件> 这一个节点；映射按键改，没变的键原样留着（连注释、写法），
//     新键加在后面，删掉的键去掉（照 CPA 的 SaveConfigPreserveComments，internal/config/plugin_config_test.go:179-192）；
//  2. yaml.v3 写回整个文件时会丢空行（实测），所以不直接用它的输出：把“原文件解析后原样写回”和“改后写回”逐行比，
//     只把差的那几行改到原文件上，别的行（空行、缩进）一字不动。原文件原样写回和原文件去掉空行对不上时（少见的写法），
//     退回整份用 yaml.v3 的输出。

// SettingsJSON 是 rosetta.yaml 文本 text 里 plugin_settings.<name> 的内容（按 YAML 解成普通值，可以写成 JSON），
// 和这一段的 YAML 原文（带注释，缩进按段内对齐；没写时是空串）。没写这个插件时值是 nil。
func SettingsJSON(text []byte, name string) (any, string, error) {
	doc, err := parseDoc(text)
	if err != nil {
		return nil, "", err
	}
	_, n := settingsNode(doc, name)
	if n == nil {
		return nil, "", nil
	}
	var v any
	if err := n.Decode(&v); err != nil {
		return nil, "", err
	}
	out, err := encodeNode(n)
	if err != nil {
		return nil, "", err
	}
	if n.Kind != yaml.MappingNode || len(n.Content) == 0 {
		out = ""
	}
	return plain(v), out, nil
}

// plain 把 YAML 解出的 map[any]any 换成 map[string]any（写 JSON 用）。
func plain(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			x[k] = plain(e)
		}
	case map[any]any:
		m := make(map[string]any, len(x))
		for k, e := range x {
			m[fmt.Sprint(k)] = plain(e)
		}
		return m
	case []any:
		for i, e := range x {
			x[i] = plain(e)
		}
	}
	return v
}

// SetSettings 返回把 rosetta.yaml 文本 text 里 plugin_settings.<name> 换成 value 后的文本。value 是一段 JSON（或 YAML）文本，
// 写的是这个插件的设置（映射）；空的、null、{} 表示删掉这个插件的设置（plugin_settings 空了也删掉）。
// 按键合到旧节点上，留住旧注释，写成块写法。只改这一段，别处一字不动（见文件开头）。
func SetSettings(text []byte, name string, value []byte) ([]byte, error) {
	doc, err := parseDoc(text)
	if err != nil {
		return nil, err
	}
	nn, empty, err := settingsValue(value)
	if err != nil {
		return nil, err
	}
	before, err := encodeNode(doc)
	if err != nil {
		return nil, err
	}
	top := doc.Content[0]
	ps, old := settingsNode(doc, name)
	switch {
	case empty && old == nil:
		return text, nil
	case empty:
		removeKey(ps, name)
		if len(ps.Content) == 0 {
			removeKey(top, "plugin_settings")
		}
	default:
		put(top, ps, old, name, nn)
	}
	after, err := encodeNode(doc)
	if err != nil {
		return nil, err
	}
	return patch(text, before, after), nil
}

// TopJSON 是 rosetta.yaml 文本 text 的顶层键 key 的值（解成普通值，能写成 JSON）；没写时是 nil。
func TopJSON(text []byte, key string) (any, error) {
	doc, err := parseDoc(text)
	if err != nil {
		return nil, err
	}
	n := getKey(doc.Content[0], key)
	if n == nil {
		return nil, nil
	}
	var v any
	if err := n.Decode(&v); err != nil {
		return nil, err
	}
	return plain(v), nil
}

// SetTop 返回把 rosetta.yaml 文本 text 的顶层键 key 换成 value 后的文本（例：网页改检查更新的表 client_updates）。
// value 是一段 JSON（或 YAML）；空的、null 表示删掉这个键。旧的有就按 merge 合（留住注释），写成块写法；别处一字不动。
func SetTop(text []byte, key string, value []byte) ([]byte, error) {
	doc, err := parseDoc(text)
	if err != nil {
		return nil, err
	}
	var nv yaml.Node
	if err := yaml.Unmarshal(value, &nv); err != nil {
		return nil, fmt.Errorf("%s 写法不对：%w", key, err)
	}
	before, err := encodeNode(doc)
	if err != nil {
		return nil, err
	}
	top := doc.Content[0]
	old := getKey(top, key)
	switch {
	case len(nv.Content) == 0 || (nv.Content[0].Kind == yaml.ScalarNode && nv.Content[0].Tag == "!!null"):
		if old == nil {
			return text, nil
		}
		removeKey(top, key)
	case old == nil:
		block(nv.Content[0])
		top.Content = append(top.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, nv.Content[0])
	default:
		block(nv.Content[0])
		setKey(top, key, merge(old, nv.Content[0]))
	}
	after, err := encodeNode(doc)
	if err != nil {
		return nil, err
	}
	return patch(text, before, after), nil
}

// settingsValue 解析发来的设置：返回节点，和它是不是“空”（空的、null、{}：删掉这个插件的设置）。不是映射时报错。
func settingsValue(value []byte) (*yaml.Node, bool, error) {
	var nv yaml.Node
	if err := yaml.Unmarshal(value, &nv); err != nil {
		return nil, false, fmt.Errorf("插件设置写法不对：%w", err)
	}
	if len(nv.Content) == 0 {
		return nil, true, nil
	}
	nn := nv.Content[0]
	empty := (nn.Kind == yaml.ScalarNode && nn.Tag == "!!null") || (nn.Kind == yaml.MappingNode && len(nn.Content) == 0)
	if !empty && nn.Kind != yaml.MappingNode {
		return nil, false, errors.New("插件设置要写成映射（键: 值）")
	}
	return nn, empty, nil
}

// put 把插件 name 的设置写成 nn：没有 plugin_settings 就加上；旧的有就换（whole）或按键合（见 merge）。
func put(top, ps, old *yaml.Node, name string, nn *yaml.Node) {
	block(nn)
	if ps == nil {
		ps = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		top.Content = append(top.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "plugin_settings"}, ps)
	}
	switch {
	case old == nil:
		ps.Content = append(ps.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: name}, nn)
	default:
		setKey(ps, name, merge(old, nn))
	}
}

// parseDoc 解析整个文件；空文件当成空映射。
func parseDoc(text []byte) (*yaml.Node, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(text, &doc); err != nil {
		return nil, fmt.Errorf("%s %w", File, err)
	}
	if len(doc.Content) == 0 {
		doc = yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}}
	}
	if doc.Content[0].Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s 顶层要是映射", File)
	}
	return &doc, nil
}

// settingsNode 找 plugin_settings 映射和其中 name 的值节点（没有时 nil）。
func settingsNode(doc *yaml.Node, name string) (ps, v *yaml.Node) {
	ps = getKey(doc.Content[0], "plugin_settings")
	if ps == nil || ps.Kind != yaml.MappingNode {
		return nil, nil
	}
	return ps, getKey(ps, name)
}

func getKey(m *yaml.Node, k string) *yaml.Node {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == k {
			return m.Content[i+1]
		}
	}
	return nil
}

func setKey(m *yaml.Node, k string, v *yaml.Node) {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == k {
			m.Content[i+1] = v
			return
		}
	}
}

func removeKey(m *yaml.Node, k string) {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == k {
			m.Content = append(m.Content[:i], m.Content[i+2:]...)
			return
		}
	}
}

// block 把 JSON 解出的节点改成块写法（JSON 的 {…}、[…] 解出来是流写法，字符串是双引号）：
// 去掉流写法和引号，写回时由 yaml.v3 按需要加引号（例 "123" 这种字符串）。
func block(n *yaml.Node) {
	n.Style &^= yaml.FlowStyle | yaml.DoubleQuotedStyle | yaml.SingleQuotedStyle
	for _, c := range n.Content {
		block(c)
	}
}

// merge 把新值 nn 合到旧节点 old 上，尽量留住旧节点（注释、写法）：值没变的原样留着；映射按键合；列表按位置合；
// 别的换成新节点，留住旧节点的注释。
func merge(old, nn *yaml.Node) *yaml.Node {
	if same(old, nn) {
		return old
	}
	if old.Kind == yaml.MappingNode && nn.Kind == yaml.MappingNode {
		out := &yaml.Node{Kind: yaml.MappingNode, Tag: old.Tag, Style: old.Style, HeadComment: old.HeadComment,
			LineComment: old.LineComment, FootComment: old.FootComment}
		for i := 0; i+1 < len(old.Content); i += 2 { // 旧键按旧的顺序；删掉的不要
			if v := getKey(nn, old.Content[i].Value); v != nil {
				out.Content = append(out.Content, old.Content[i], merge(old.Content[i+1], v))
			}
		}
		for i := 0; i+1 < len(nn.Content); i += 2 { // 新键加在后面
			if getKey(old, nn.Content[i].Value) == nil {
				out.Content = append(out.Content, nn.Content[i], nn.Content[i+1])
			}
		}
		return out
	}
	if old.Kind == yaml.SequenceNode && nn.Kind == yaml.SequenceNode {
		out := &yaml.Node{Kind: yaml.SequenceNode, Tag: old.Tag, Style: old.Style, HeadComment: old.HeadComment,
			LineComment: old.LineComment, FootComment: old.FootComment}
		for i, c := range nn.Content {
			if i < len(old.Content) {
				c = merge(old.Content[i], c)
			}
			out.Content = append(out.Content, c)
		}
		return out
	}
	nn.HeadComment, nn.LineComment, nn.FootComment = old.HeadComment, old.LineComment, old.FootComment
	return nn
}

// same 判断两个节点的值一样（解成普通值比）。
func same(a, b *yaml.Node) bool {
	var x, y any
	if a.Decode(&x) != nil || b.Decode(&y) != nil {
		return false
	}
	return reflect.DeepEqual(x, y)
}

func encodeNode(n *yaml.Node) (string, error) {
	var buf bytes.Buffer
	e := yaml.NewEncoder(&buf)
	e.SetIndent(2)
	if err := e.Encode(n); err != nil {
		return "", err
	}
	if err := e.Close(); err != nil {
		return "", err
	}
	return buf.String(), nil
}

// patch 把 before → after 的逐行差异改到原文 text 上。before 是 text 解析后原样写回的（yaml.v3 只丢空行），
// 去掉 text 的空行后两者要逐行对得上（空白多少不算），才能按行改；对不上时返回 after。
func patch(text []byte, before, after string) []byte {
	orig := splitLines(string(text))
	var idx []int // before 的第 i 行是原文的第 idx[i] 行
	for i, l := range orig {
		if strings.TrimSpace(l) != "" {
			idx = append(idx, i)
		}
	}
	bl, al := splitLines(before), splitLines(after)
	if len(bl) != len(idx) {
		return []byte(after)
	}
	for i, l := range bl {
		if squash(orig[idx[i]]) != squash(l) {
			return []byte(after)
		}
	}
	var out []string
	next := 0 // 原文里下一行要处理的
	for _, op := range Diff(bl, al) {
		switch op.Op {
		case ' ':
			for ; next <= idx[op.A]; next++ {
				out = append(out, orig[next])
			}
		case '-':
			for ; next < idx[op.A]; next++ {
				out = append(out, orig[next])
			}
			next = idx[op.A] + 1
		case '+':
			out = append(out, op.Text)
		}
	}
	out = append(out, orig[next:]...)
	s := strings.Join(out, "\n")
	if s != "" {
		s += "\n"
	}
	return []byte(s)
}

// squash 把一行里连着的空白并成一个空格、去掉行尾空白：yaml.v3 写回时行尾注释前只留一个空格。
func squash(l string) string { return strings.Join(strings.Fields(l), " ") }

func splitLines(s string) []string {
	s = strings.TrimRight(s, "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

// DiffLine 是逐行差异的一行：Op 是 ' '（没变）、'-'（删掉）、'+'（加上）；A 是它在旧文本里的行号（从 0 起，'+' 行是 -1）。
type DiffLine struct {
	Op   byte
	A    int
	Text string
}

// Diff 是 a → b 的逐行差异（最长公共子序列；配置文件几百行，O(n·m) 够用）。
func Diff(a, b []string) []DiffLine {
	n, m := len(a), len(b)
	lcs := make([][]int, n+1)
	for i := range lcs {
		lcs[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if a[i] == b[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}
	var out []DiffLine
	i, j := 0, 0
	for i < n && j < m {
		switch {
		case a[i] == b[j]:
			out = append(out, DiffLine{' ', i, a[i]})
			i++
			j++
		case lcs[i+1][j] >= lcs[i][j+1]:
			out = append(out, DiffLine{'-', i, a[i]})
			i++
		default:
			out = append(out, DiffLine{'+', -1, b[j]})
			j++
		}
	}
	for ; i < n; i++ {
		out = append(out, DiffLine{'-', i, a[i]})
	}
	for ; j < m; j++ {
		out = append(out, DiffLine{'+', -1, b[j]})
	}
	return out
}

// TextDiff 是两段文本的逐行差异，写成统一差异的样子（每行前面一个“ ”“-”“+”），只留改动前后 context 行；没改动时是空串。
func TextDiff(a, b string, context int) string {
	ops := Diff(splitLines(a), splitLines(b))
	keep := make([]bool, len(ops))
	changed := false
	for i, op := range ops {
		if op.Op != ' ' {
			changed = true
			for k := max(0, i-context); k <= min(len(ops)-1, i+context); k++ {
				keep[k] = true
			}
		}
	}
	if !changed {
		return ""
	}
	var sb strings.Builder
	gap := false
	for i, op := range ops {
		if !keep[i] {
			gap = true
			continue
		}
		if gap && sb.Len() > 0 {
			sb.WriteString("…\n")
		}
		gap = false
		sb.WriteByte(op.Op)
		sb.WriteString(op.Text)
		sb.WriteByte('\n')
	}
	return sb.String()
}

// RenameSettingsKeys 返回把 rosetta.yaml 文本 text 里 plugin_settings 的键按 to（旧键 → 新键，例 openai → p_3f9a2c）
// 改名后的文本，和改了没有。只改键，值、注释、别处一字不动（同 SetSettings 的写法）。迁移插件编号时用。
func RenameSettingsKeys(text []byte, to map[string]string) ([]byte, bool, error) {
	doc, err := parseDoc(text)
	if err != nil {
		return nil, false, err
	}
	ps, _ := settingsNode(doc, "")
	if ps == nil {
		return text, false, nil
	}
	before, err := encodeNode(doc)
	if err != nil {
		return nil, false, err
	}
	changed := false
	for i := 0; i+1 < len(ps.Content); i += 2 {
		if n, ok := to[ps.Content[i].Value]; ok {
			ps.Content[i].Value, changed = n, true
		}
	}
	if !changed {
		return text, false, nil
	}
	after, err := encodeNode(doc)
	if err != nil {
		return nil, false, err
	}
	return patch(text, before, after), true, nil
}
