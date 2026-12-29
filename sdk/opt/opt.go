// Package opt 是转换器选项的声明和加载机制（设计稿 plan-core-sdk.md 6.2、6.4）。
//
// 一个转换器的选项是一个 Go 结构，用 yaml 标签声明字段；所有转换器都嵌 Base（请求头选项）。
// 加载按层叠：转换器默认值 → 上游配置 → 账号配置，后面的盖前面的；标量整个换，映射按键盖，列表整个换。
// 映射里值写 null 表示删掉上一层的这个键（v5-detail，用户 11-27：默认的键能删），例 model_map: {"claude-*": null}。
// YAML 里有没声明的字段、重复键，就拒绝加载。合完以后整份再校验一次（结构实现了 Validator 就调它）。
//
// 从结构生成 JSON Schema 见 Schema，选项值写成 JSON 见 JSON；网页表单在第 3 步做。
//
// 转换器包怎样交出名字、实现、默认值（Defaults）和它自己知道的事（固定头、只用 HTTP/1.1 等）：
// 大模型转换器的约定在 rosetta/sdk/llm/reg（登记类型要带中间格式，放不进 sdk）。登记表由 convgen 编译时生成，不用 init() 注册。
package opt

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"path"
	"reflect"
	"regexp"
	"strings"

	"go.yaml.in/yaml/v3"

	"rosetta/sdk/convert"
)

// Resourced 是选项结构可选实现的：选项里写了资源名（私有的长文本，例：官方客户端的提示原文；设计稿 6.2、6.4）。
// 业务包在加载配置时按 Resources 读出资源（只从配置目录读），用 SetResources 交进来；读不到时加载报错，报出资源名。
// 选项结构只存解析好的结果，Build 不读文件。
type Resourced interface {
	Resources() []string                  // 要的资源名
	SetResources(map[string][]byte) error // 交进读好的字节（键是资源名）；内容不对时报错
}

// Originals 是带 original 字段（jsonschema 标签 original：空着表示用资源里的官方原文）的选项结构实现的：
// SetResources 以后交出资源里的原文，写成和选项同形的映射（键是 yaml 名，只含 original 字段），例：
// {"agy": {"system": "You are …"}}。网页的“载入原文”把它填进文字框再改。没有资源时返回空映射。
type Originals interface {
	Originals() map[string]any
}

// Validator 是选项结构可选实现的跨字段校验。
type Validator interface {
	Validate() error
}

// Header 是 headers 选项的一项：改官方头的值、删官方头、加新头。
// 例子：{name: Originator, value: codex_cli_rs}；{name: Version, delete: true}。
type Header struct {
	Name   string `yaml:"name" jsonschema:"title=名称"`
	Value  string `yaml:"value" jsonschema:"title=值"`
	Delete bool   `yaml:"delete" jsonschema:"title=删除"`
}

// Base 是所有转换器都有的选项：请求头和 TLS 档案（设计稿叫 sdk.Common；Go 里一个结构不能同时嵌两个都叫 Common 的类型，所以改叫 Base）。
//
// 请求头按这个顺序叠，后面的盖前面的（以前 executor.HeaderLayers 的 ①②③④）：
// 转换器的默认身份头（ReplaceHeaders 时不要）→ 客户端转来的头（PassHeaders 挑的）→ Headers。转换器的固定头和凭据槽在最后，选项改不了。
type Base struct {
	// Headers 改官方头的值、删官方头、加新头。官方头的位置由转换器的 Go 代码定，新加的头按列表顺序排在官方头后面。
	Headers []Header `yaml:"headers" jsonschema:"title=请求头,description=添加、修改或删除请求头,section=header,order=10"`
	// ReplaceHeaders 为真时不用转换器的默认身份头，只发 Headers 里写的（加上固定头）。
	ReplaceHeaders bool `yaml:"replace_headers" jsonschema:"title=不发送官方头,description=仅发送上方的请求头,section=header,order=12"`
	// PassHeaders 是客户端请求里要原样转给上游的头：名字通配（path.Match 的写法），不分大小写。例：["x-trace-*"]。
	PassHeaders []string `yaml:"pass_headers" jsonschema:"title=透传请求头,description=原样转发客户端的这些头,section=header,order=14"`
	// TLS 是 TLS 档案（convert.TLSProfile）：照官方客户端写 ClientHello。转换器把它放进 OutRequest.TLS。
	// 没写（或写 tls: null）时用 Go 标准库的 TLS。分层合并时按字段盖（字段里的列表整个换），合完整份查一次（convert.TLSProfile.Check）。
	// 例：Codex 的第 1 层默认值（official.yaml）写了 Codex 0.180.0 的档案；上游层写 tls: {cipher_suites: [...]} 只换套件。
	TLS *convert.TLSProfile `yaml:"tls,omitempty" jsonschema:"title=TLS 档案,description=按官方客户端握手,section=connection,order=80"`
}

// CheckFixed 查 headers、pass_headers 有没有碰转换器自己写的固定头 fixed（以前配置检查的 checkFixed）：写了就报错。
func (c *Base) CheckFixed(fixed []string) error {
	var errs []error
	for _, f := range fixed {
		for _, h := range c.Headers {
			if strings.EqualFold(h.Name, f) {
				errs = append(errs, fmt.Errorf("headers：%s 由转换器写，不能配置", f))
			}
		}
		for _, p := range c.PassHeaders {
			if ok, err := path.Match(strings.ToLower(p), strings.ToLower(f)); err == nil && ok {
				errs = append(errs, fmt.Errorf("pass_headers：%q 会转 %s，它由转换器写，不能配置", p, f))
			}
		}
	}
	return errors.Join(errs...)
}

// BaseOptions 返回自己。嵌了 Base 的选项结构靠它让业务包改通用选项（例：把配置的请求头拼进 Headers），不用反射。
func (c *Base) BaseOptions() *Base { return c }

// Profile 返回默认身份头的副本；ReplaceHeaders 时返回空。
func (c *Base) Profile(p convert.Header) convert.Header {
	if c.ReplaceHeaders {
		return convert.Header{}
	}
	return append(make(convert.Header, 0, len(p)+8), p...)
}

// Pass 把客户端头里名字匹配 PassHeaders 的转进 h：同名的整个换成客户端的值（客户端有几个就几个）。
func (c *Base) Pass(h convert.Header, client convert.Header) convert.Header {
	if len(c.PassHeaders) == 0 {
		return h
	}
	for i := 0; i < len(client); i++ {
		name := client[i].Name
		if !c.passes(name) || client[:i].Has(name) {
			continue
		}
		h = Without(h, name)
		for _, f := range client[i:] {
			if strings.EqualFold(f.Name, name) {
				h = append(h, convert.Field{Name: f.Name, Value: f.Value})
			}
		}
	}
	return h
}

func (c *Base) passes(name string) bool {
	lower := strings.ToLower(name)
	for _, p := range c.PassHeaders {
		if ok, err := path.Match(strings.ToLower(p), lower); err == nil && ok {
			return true
		}
	}
	return false
}

// Without 去掉 h 里同名（不分大小写）的普通头，凭据槽不动。
func Without(h convert.Header, name string) convert.Header {
	out := h[:0]
	for _, f := range h {
		if f.Slot == convert.NoSlot && strings.EqualFold(f.Name, name) {
			continue
		}
		out = append(out, f)
	}
	return out
}

// Set 把同名（不分大小写）的普通头换成一个值：写在第一个同名项的位置，别的同名项删掉；没有就加在最后。
func Set(h convert.Header, name, value string) convert.Header {
	for i, f := range h {
		if f.Slot == convert.NoSlot && strings.EqualFold(f.Name, name) {
			h[i].Value = value
			rest := Without(h[i+1:], name)
			return h[:i+1+len(rest)]
		}
	}
	return append(h, convert.Field{Name: name, Value: value})
}

// Validate 查 headers：不许写传输管的头；名字不能为空。凭据槽的名字由转换器另外查（它知道哪些是槽）。
func (c *Base) Validate() error {
	var errs []error
	for i, h := range c.Headers {
		switch {
		case strings.TrimSpace(h.Name) == "":
			errs = append(errs, fmt.Errorf("headers[%d]：name 不能为空", i))
		case convert.IsTransportHeader(h.Name):
			errs = append(errs, fmt.Errorf("headers[%d]：%s 由传输写，不能配置", i, h.Name))
		case h.Delete && h.Value != "":
			errs = append(errs, fmt.Errorf("headers[%d]：%s 写了 delete 就不能写 value", i, h.Name))
		}
	}
	for i, p := range c.PassHeaders {
		if _, err := path.Match(p, ""); err != nil || strings.TrimSpace(p) == "" {
			errs = append(errs, fmt.Errorf("pass_headers[%d]：%q 写法不对", i, p))
		}
	}
	if c.TLS != nil {
		if err := c.TLS.Check(); err != nil {
			errs = append(errs, fmt.Errorf("tls：%w", err))
		}
	}
	return errors.Join(errs...)
}

// Apply 把 headers 选项用到官方头上：同名（不分大小写）的换成一个值或删掉，没有的按顺序加在后面。
// 凭据槽不改（选项不能碰凭据）。
func (c *Base) Apply(h convert.Header) convert.Header {
	for _, o := range c.Headers {
		if o.Delete {
			h = Without(h, o.Name)
			continue
		}
		h = Set(h, o.Name, o.Value)
	}
	return h
}

// Load 按层加载选项：先放 defaults，再按顺序把每一层 YAML 解到同一个结构上。空的层跳过。
// 没声明的字段、重复键报错；合完以后调 Validate。
func Load[T any](defaults T, layers ...[]byte) (*T, error) {
	v := defaults
	cloneMaps(reflect.ValueOf(&v).Elem()) // 映射按键合并：解到新的一份上，不改 defaults 指着的映射
	if b, ok := any(&v).(interface{ BaseOptions() *Base }); ok {
		b.BaseOptions().TLS = b.BaseOptions().TLS.Clone() // 后面的层解到这份上，不改 defaults 指着的档案
	}
	for i, b := range layers {
		if len(bytes.TrimSpace(b)) == 0 {
			continue
		}
		d := yaml.NewDecoder(bytes.NewReader(b))
		d.KnownFields(true)
		if err := d.Decode(&v); err != nil && !errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("第 %d 层：%w", i+1, yamlError(err))
		}
		var n yaml.Node
		if yaml.Unmarshal(b, &n) == nil && len(n.Content) > 0 {
			dropNulls(n.Content[0], reflect.ValueOf(&v).Elem())
		}
	}
	if err := checkSchema(&v); err != nil {
		return nil, err
	}
	if err := validate(&v); err != nil {
		return nil, err
	}
	return &v, nil
}

// cloneMaps 把 v 里（结构的字段、里层的结构）的映射换成新的一份。YAML 解映射时往已有的映射里加键，不换成新的：
// 不先换，平台设置写一次 model_map 就把转换器的默认值改了。切片整个换、指针（TLS 档案）另外拷，不用管。
func cloneMaps(v reflect.Value) {
	switch v.Kind() {
	case reflect.Map:
		if !v.IsNil() && v.CanSet() {
			c := reflect.MakeMapWithSize(v.Type(), v.Len())
			it := v.MapRange()
			for it.Next() {
				c.SetMapIndex(it.Key(), it.Value())
			}
			v.Set(c)
		}
	case reflect.Struct:
		for i := range v.NumField() {
			if f := v.Field(i); f.CanSet() {
				cloneMaps(f)
			}
		}
	}
}

// dropNulls 顺着这一层的 YAML 节点 n 走解好的值 v：映射里值写成 null 的键从 v 里删掉（删上一层的键）。
func dropNulls(n *yaml.Node, v reflect.Value) {
	for v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return
		}
		v = v.Elem()
	}
	if n.Kind != yaml.MappingNode {
		return
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, c := n.Content[i], n.Content[i+1]
		switch v.Kind() {
		case reflect.Map:
			if c.Kind == yaml.ScalarNode && c.Tag == "!!null" && v.Type().Key().Kind() == reflect.String {
				v.SetMapIndex(reflect.ValueOf(k.Value).Convert(v.Type().Key()), reflect.Value{})
			}
		case reflect.Struct:
			if f, ok := yamlField(v, k.Value); ok {
				dropNulls(c, f)
			}
		}
	}
}

// yamlField 是结构 v 里 yaml 名为 name 的字段（yaml:",inline" 的嵌入结构往里找）。
func yamlField(v reflect.Value, name string) (reflect.Value, bool) {
	t := v.Type()
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		n, opts, _ := strings.Cut(f.Tag.Get("yaml"), ",")
		if strings.Contains(opts, "inline") {
			fv := v.Field(i)
			for fv.Kind() == reflect.Pointer && !fv.IsNil() {
				fv = fv.Elem()
			}
			if fv.Kind() == reflect.Struct {
				if x, ok := yamlField(fv, name); ok {
					return x, true
				}
			}
			continue
		}
		if n == "" {
			n = strings.ToLower(f.Name)
		}
		if n == name {
			return v.Field(i), true
		}
	}
	return reflect.Value{}, false
}

func validate(v any) error {
	if x, ok := v.(Validator); ok {
		return x.Validate()
	}
	return nil
}

// Of 取出这次尝试的选项。节点没给选项时返回 nil。
func Of[T any](a *convert.Attempt) *T {
	t, _ := a.Opts.(*T)
	return t
}

var (
	reUnknown = regexp.MustCompile(`line (\d+): field (\S+) not found in type \S+`)
	reDup     = regexp.MustCompile(`line (\d+): mapping key "([^"]*)" already defined at line \d+`)
)

// yamlError 把 yaml.v3 的英文错误改成中文：没声明的字段、重复的键。别的照原样。
func yamlError(err error) error {
	msg := err.Error()
	if m := reUnknown.FindAllStringSubmatch(msg, -1); m != nil {
		var parts []string
		for _, x := range m {
			parts = append(parts, fmt.Sprintf("第 %s 行：字段 %s 没有声明", x[1], x[2]))
		}
		return errors.New(strings.Join(parts, "；"))
	}
	if m := reDup.FindStringSubmatch(msg); m != nil {
		return fmt.Errorf("第 %s 行：键 %s 写了两次", m[1], m[2])
	}
	return err
}
