package main

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// google 平台以前有两处写请求头：agy.headers（整份列表，定名字、值和先后，换掉官方的整份）和 headers（逐项改、删、加）。
// 现在只有 headers。这里把 agy.headers 里和官方列表不一样的几项写成 headers 的写法；headers 表达不了的、
// 两处会互相盖的都报错，让人先改好再转换。

// agyHeaders 是 0.1.23 的官方列表（conv/antigravity/official.yaml 的 agy.headers）。
var agyHeaders = []struct{ name, value string }{
	{"Host", ""},
	{"User-Agent", "antigravity/cli/{version} (aidev_client; os_type=linux; arch=amd64; cl=1030252320; auth_method=consumer)"},
	{"Content-Length", ""},
	{"Authorization", ""},
	{"Content-Type", "application/json"},
	{"Accept-Encoding", "gzip"},
}

// headerUse 是一层设置（平台的，或一个号的）里请求头的写法。
type headerUse struct {
	agy   bool // 写了 agy.headers
	moved int  // 从 agy.headers 搬进 headers 的项数
	own   bool // 写了 headers、replace_headers 或 pass_headers
}

type header struct {
	Name   string `yaml:"name"`
	Value  string `yaml:"value,omitempty"`
	Delete bool   `yaml:"delete,omitempty"`
}

// moveAgyHeaders 把设置 m 里的 agy.headers 并进 headers。没写 agy.headers 时不改 m。
func moveAgyHeaders(m *yaml.Node) (headerUse, error) {
	if hasAlias(m) {
		return headerUse{}, errors.New("google 的设置里用了 YAML 锚点引用，先展开再转换")
	}
	var use headerUse
	for _, k := range []string{"headers", "replace_headers", "pass_headers"} {
		use.own = use.own || index(m, k) >= 0
	}
	agy := value(m, "agy")
	if agy == nil || index(agy, "headers") < 0 {
		return use, nil
	}
	use.agy = true
	var list, own []header
	if err := value(agy, "headers").Decode(&list); err != nil {
		return use, fmt.Errorf("agy.headers 读不了：%w", err)
	}
	diff, ua, err := diffAgyHeaders(list)
	if err != nil {
		return use, err
	}
	if len(diff) > 0 {
		for _, k := range []string{"replace_headers", "pass_headers"} {
			if index(m, k) >= 0 {
				return use, fmt.Errorf("agy.headers 和 %s 一起写了，合并后发出的头会变，先手动合成 headers", k)
			}
		}
		if h := value(m, "headers"); h != nil {
			if err := h.Decode(&own); err != nil {
				return use, fmt.Errorf("headers 读不了：%w", err)
			}
		}
		for _, d := range diff {
			if slices.ContainsFunc(own, func(o header) bool { return strings.EqualFold(o.Name, d.Name) }) {
				return use, fmt.Errorf("agy.headers 和 headers 都写了 %s，先手动合成一处", d.Name)
			}
		}
		if len(diff) > 0 {
			if err := prependHeaders(m, diff); err != nil {
				return use, err
			}
		}
	}
	if ua != "" {
		if u := value(agy, "user_agent"); u != nil {
			if u.Value != ua {
				return use, fmt.Errorf("agy.headers 的 User-Agent 和 agy.user_agent 不一样，先手动合成一处")
			}
		} else {
			agy.Content = append(agy.Content, scalar("user_agent"), scalar(ua))
		}
	}
	i := index(agy, "headers")
	agy.Content = slices.Delete(agy.Content, i, i+2)
	if len(agy.Content) == 0 {
		i := index(m, "agy")
		m.Content = slices.Delete(m.Content, i, i+2)
	}
	use.moved = len(diff)
	return use, nil
}

// diffAgyHeaders 是列表 list 和官方列表的差别，写成 headers 的写法：改值、删掉、加在最后。
func diffAgyHeaders(list []header) ([]header, string, error) {
	var out []header
	var userAgent string
	seen := map[string]header{}
	last := -1 // 上一个官方头在官方列表里的位置
	for _, h := range list {
		k := strings.ToLower(h.Name)
		if _, dup := seen[k]; dup || k == "" {
			return nil, "", fmt.Errorf("agy.headers 里 %q 写了两次或没写名字", h.Name)
		}
		seen[k] = h
		at := -1
		for i, o := range agyHeaders {
			if strings.EqualFold(o.name, h.Name) {
				at = i
			}
		}
		switch {
		case at < 0 && strings.Contains(h.Value, "{version}"):
			return nil, "", fmt.Errorf("agy.headers 的 %s 用了 {version}，headers 不会替换它", h.Name)
		case at < 0:
			last = len(agyHeaders) // 新加的只能在官方的后面
			out = append(out, header{Name: h.Name, Value: h.Value})
		case at < last || agyHeaders[at].name != h.Name:
			return nil, "", fmt.Errorf("agy.headers 改了 %s 的先后或大小写，headers 表达不了", h.Name)
		default:
			last = at
		}
	}
	var changed []header
	for _, o := range agyHeaders {
		h, ok := seen[strings.ToLower(o.name)]
		slot := o.value == "" // 只占位置，值由程序写
		switch {
		case ok && (slot || h.Value == o.value):
		case slot, o.name == "Content-Type":
			return nil, "", fmt.Errorf("agy.headers 改掉了 %s，它由程序写，headers 不能改", o.name)
		case !ok:
			changed = append(changed, header{Name: o.name, Delete: true})
		case strings.Contains(h.Value, "{version}"):
			if o.name != "User-Agent" {
				return nil, "", fmt.Errorf("agy.headers 的 %s 用了 {version}，headers 不会替换它", o.name)
			}
			userAgent = h.Value
		default:
			changed = append(changed, header{Name: o.name, Value: h.Value})
		}
	}
	return append(changed, out...), userAgent, nil
}

// prependHeaders 把 hs 加在设置 m 的 headers 前面（以前 agy.headers 先于 headers 起作用）。
func prependHeaders(m *yaml.Node, hs []header) error {
	var n yaml.Node
	if err := n.Encode(hs); err != nil {
		return err
	}
	if old := value(m, "headers"); old != nil && old.Kind == yaml.SequenceNode {
		old.Content = append(n.Content, old.Content...)
		return nil
	}
	if i := index(m, "headers"); i >= 0 { // headers: null
		m.Content[i+1] = &n
		return nil
	}
	m.Content = append(m.Content, scalar("headers"), &n)
	return nil
}

// crossHeaders 查两层：号的 headers 整个换掉平台的 headers，以前 agy.headers 和 headers 各换各的，合并后可能互相盖掉。
func crossHeaders(platform, acct headerUse) error {
	if acct.agy && (platform.agy || platform.own) || platform.moved > 0 && acct.own {
		return errors.New("平台设置和这个号都写了请求头，其中有 agy.headers，合并后号的会盖掉平台的，先手动合成一处")
	}
	return nil
}

// moveOptions 转换一个 google 号的设置文本。没写 agy.headers 时原样返回。
func moveOptions(text string, platform headerUse) (string, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(text), &doc); err != nil {
		return "", fmt.Errorf("设置读不了：%w", err)
	}
	if len(doc.Content) == 0 {
		return text, nil
	}
	use, err := moveAgyHeaders(doc.Content[0])
	if err != nil {
		return "", err
	}
	if err := crossHeaders(platform, use); err != nil {
		return "", err
	}
	if !use.agy {
		return text, nil
	}
	b, err := encode(&doc)
	return string(b), err
}

func encode(doc *yaml.Node) ([]byte, error) {
	var b bytes.Buffer
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	err := errors.Join(enc.Encode(doc), enc.Close())
	return b.Bytes(), err
}

func hasAlias(n *yaml.Node) bool {
	return n.Kind == yaml.AliasNode || slices.ContainsFunc(n.Content, hasAlias)
}
