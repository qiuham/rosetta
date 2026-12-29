package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"

	"go.yaml.in/yaml/v3"
)

// oldConfig 是旧的 rosetta.yaml。
type oldConfig struct {
	doc      yaml.Node
	top      *yaml.Node // 顶层映射
	database string     // 数据库文件的路径
	plugins  string     // 插件目录的路径
	google   headerUse  // google 平台设置里请求头的写法（convert 填）
}

// hostKeys 是旧插件设置里宿主读的键：对客户端插件从来不起作用，客户端设置里也没有它们。
var hostKeys = []string{"base_url", "count_tokens", "disable_cooling"}

func readConfig(dir string, text []byte) (*oldConfig, error) {
	c := &oldConfig{}
	if err := yaml.Unmarshal(text, &c.doc); err != nil {
		return nil, fmt.Errorf("%s：%w", configFile, err)
	}
	if len(c.doc.Content) == 0 || c.doc.Content[0].Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s 顶层要是映射", configFile)
	}
	c.top = c.doc.Content[0]
	if value(c.top, "platforms") != nil || value(c.top, "clients") != nil {
		return nil, fmt.Errorf("%s 里已经有 platforms 或 clients，像是转换过了", configFile)
	}
	db := value(c.top, "database")
	if db == nil || db.Value == "" {
		return nil, fmt.Errorf("%s 没写 database", configFile)
	}
	c.database, c.plugins = under(dir, db.Value), filepath.Join(dir, "plugins")
	if compile := value(c.top, "compile"); compile != nil {
		if p := value(compile, "plugins"); p != nil && p.Value != "" {
			c.plugins = under(dir, p.Value)
		}
	}
	return c, nil
}

func under(dir, p string) string {
	if filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(dir, p)
}

// convert 返回新的 rosetta.yaml：plugin_settings 换成 platforms 和 clients（选项原样搬），google 的 agy.headers 并进 headers，
// compile 只留交班的两个时长（挪到顶层），client_updates 去掉。注释跟着各自的键走。
func (c *oldConfig) convert(plugins pluginTypes, report func(string, ...any)) ([]byte, error) {
	platforms, clients := &yaml.Node{Kind: yaml.MappingNode}, &yaml.Node{Kind: yaml.MappingNode}
	var errs []error
	if old := value(c.top, "plugin_settings"); old != nil {
		if old.Kind != yaml.MappingNode && old.Tag != "!!null" {
			return nil, fmt.Errorf("%s 第 %d 行：plugin_settings 要是映射（不能用锚点引用）", configFile, old.Line)
		}
		for i := 0; i+1 < len(old.Content); i += 2 {
			errs = append(errs, moveSettings(old.Content[i], old.Content[i+1], plugins, platforms, clients, report))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	if google := value(platforms, "google"); google != nil {
		var err error
		if c.google, err = moveAgyHeaders(google); err != nil {
			return nil, fmt.Errorf("%s 的 platforms.google：%w", configFile, err)
		}
		if c.google.agy {
			report("%s：platforms.google.agy.headers 并进 headers（和官方不同的 %d 项）", configFile, c.google.moved)
		}
	}
	var sections []*yaml.Node
	add := func(name string, m *yaml.Node) {
		if len(m.Content) > 0 {
			sections = append(sections, scalar(name), m)
		}
	}
	add("platforms", platforms)
	add("clients", clients)
	at := index(c.top, "plugin_settings")
	if at < 0 {
		at = len(c.top.Content)
	} else {
		if len(sections) > 0 { // plugin_settings 上面的注释留给接替它的那一段
			sections[0].HeadComment = c.top.Content[at].HeadComment
		}
		c.top.Content = slices.Delete(c.top.Content, at, at+2)
	}
	c.top.Content = slices.Insert(c.top.Content, at, sections...)
	if err := c.dropCompile(report); err != nil {
		return nil, err
	}
	b, err := encode(&c.doc)
	if err != nil {
		return nil, err
	}
	// 用了锚点的设置换了先后可能就对不上：写出来的要能再读回来。
	if err := yaml.Unmarshal(b, new(yaml.Node)); err != nil {
		return nil, fmt.Errorf("转换后的 %s 读不回来：%w", configFile, err)
	}
	return b, nil
}

// dropCompile 去掉 compile 和 client_updates；compile 里交班的两个时长挪到顶层，放在 compile 原来的地方。
func (c *oldConfig) dropCompile(report func(string, ...any)) error {
	if i := index(c.top, "compile"); i >= 0 {
		compile := c.top.Content[i+1]
		if compile.Kind == yaml.AliasNode {
			return fmt.Errorf("%s 的 compile 用了 YAML 锚点引用，先展开再转换", configFile)
		}
		var drain []*yaml.Node
		for _, k := range []string{"drain", "drain_timeout"} {
			if j := index(compile, k); j >= 0 {
				drain = append(drain, compile.Content[j:j+2]...)
				report("%s：compile.%s → 顶层 %s", configFile, k, k)
			}
		}
		c.top.Content = slices.Replace(c.top.Content, i, i+2, drain...)
		report("%s：去掉 compile", configFile)
	}
	if i := index(c.top, "client_updates"); i >= 0 {
		c.top.Content = slices.Delete(c.top.Content, i, i+2)
		report("%s：去掉 client_updates", configFile)
	}
	return nil
}

// moveSettings 把一个插件的设置搬到它的平台或客户端下面。
func moveSettings(key, v *yaml.Node, plugins pluginTypes, platforms, clients *yaml.Node, report func(string, ...any)) error {
	t, ok := plugins.typeOf(key.Value)
	if !ok {
		return fmt.Errorf("%s 第 %d 行：plugin_settings 里的插件 %s（类型 %s）没有对应的平台或客户端；先把这一段删掉或改到别的插件下面", configFile, key.Line, key.Value, t)
	}
	if v.Kind != yaml.MappingNode && v.Tag != "!!null" {
		return fmt.Errorf("%s 第 %d 行：plugin_settings.%s 要是映射（不能用锚点引用）", configFile, v.Line, key.Value)
	}
	if len(v.Content) == 0 {
		report("%s：plugin_settings.%s 是空的，去掉", configFile, key.Value)
		return nil
	}
	section, to, name := "platforms", platforms, platformOfType[t]
	if name == "" {
		section, to, name = "clients", clients, clientOfType[t]
		for _, k := range hostKeys {
			if i := index(v, k); i >= 0 {
				v.Content = slices.Delete(v.Content, i, i+2)
				report("%s：去掉 plugin_settings.%s.%s，它对客户端不起作用", configFile, key.Value, k)
			}
		}
	}
	if index(to, name) >= 0 {
		return fmt.Errorf("%s 第 %d 行：plugin_settings 里有两段都对应 %s.%s，先手动合成一段", configFile, key.Line, section, name)
	}
	report("%s：plugin_settings.%s → %s.%s（%d 个键）", configFile, key.Value, section, name, len(v.Content)/2)
	key.Value = name
	to.Content = append(to.Content, key, v)
	return nil
}

func scalar(s string) *yaml.Node { return &yaml.Node{Kind: yaml.ScalarNode, Value: s} }

// index 是映射 m 里键 k 在 Content 里的位置；没有时 -1。
func index(m *yaml.Node, k string) int {
	if m.Kind != yaml.MappingNode {
		return -1
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == k {
			return i
		}
	}
	return -1
}

func value(m *yaml.Node, k string) *yaml.Node {
	if i := index(m, k); i >= 0 {
		return m.Content[i+1]
	}
	return nil
}
