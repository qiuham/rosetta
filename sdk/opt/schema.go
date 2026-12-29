package opt

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"sync"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"go.yaml.in/yaml/v3"
)

// Schema 从选项结构生成 JSON Schema（draft 2020-12，设计稿 6.2、6.5）：网页按它画表单，加载时按它校验，两边用同一份。
//
// 怎么生成：
//   - 字段名取 yaml 标签；yaml:",inline" 的嵌入结构把字段摊平；yaml:"-" 和没导出的字段不要。
//   - 结构是 object，additionalProperties: false（没声明的字段不许写）；映射是 object，值的类型照映射的值；切片是 array。
//   - 标签 jsonschema:"…" 写网页和校验用的说明（逗号分开；值里不能有英文逗号）：
//     title=中文名（网页上显示它，不显示英文键名）、description=一句说明、
//     enum=值（可写几个；写成 enum=local:本地估 时冒号后面是网页上显示的中文，写进 x-enum-titles）、minimum=…、maximum=…、
//     section=connection（网页上放在哪一组，写进 x-section；组见 Sections，同一个选项在所有转换器里永远同一组）、
//     order=10（组内的先后，数小的在前，写进 x-section-order；没写的排在组的最后，按字段先后）、
//     unit=秒（数的单位，写进 x-unit；网页按它把秒显示成分钟、小时）、
//     keytitle=…、valuetitle=…（映射两列的中文名，写进 x-key-title、x-value-title）、
//     multiline（长文字，网页用多行框，写进 x-multiline）、
//     original（长文字，空着表示用资源里的官方原文，写进 x-original；原文由 Originals 交出，网页“载入原文”用）、
//     secret（敏感值，例 client secret：网页只显示后 4 位，写进 x-secret）、
//     ordered（有先后的字符串列表，例请求头顺序：网页用编号行，能上移下移、批量粘贴，写进 x-ordered）、
//     catalog（模型目录：映射的键是模型名，写进 x-catalog；接入设置页拿它和号同步到的模型清单比，提示新模型）。
//   - 结构字段写了 section 时整个结构放在那一组（例 TLS 档案）；没写时网页把它的字段按各自的 section 分到各组
//     （例 Google 的 agy：请求头顺序在“请求头”，提示文字在“系统提示”）。叶子字段都没写 section 时放进“其他”。
//   - 根上写 x-sections：组的先后和中文名（Sections），网页按它排目录。
//   - 结构的字段先后写进 x-order（网页按它排；JSON 的对象不保留先后）。
//   - 切片类型实现了 RowKeyed（例：错误表）时写 x-row-keys：分层时按这几个键逐行合并，不整个换。
//     另实现了 RowDeletable 时写 x-row-delete（删除标记的字段名）：网页删上一层的行就写一行带这个字段为真的。
//   - defaults 是第 1 层默认值，写进每个字段的 default。
func Schema[T any](defaults T) ([]byte, error) {
	s, err := schemaOf(reflect.TypeFor[T](), "")
	if err != nil {
		return nil, err
	}
	s["$schema"] = "https://json-schema.org/draft/2020-12/schema"
	s["x-sections"] = Sections
	if dv, err := plain(defaults); err == nil {
		putDefaults(s, dv)
	}
	return json.MarshalIndent(s, "", "  ")
}

// Section 是设置页的一组（名字暂定）：Key 写在标签 section= 里，Title 是网页目录上的中文名。
type Section struct {
	Key   string `json:"key"`
	Title string `json:"title"`
}

// Sections 是设置页的组，按一次请求的先后排（接入设置页改版方案“分组”，用户 11-27 批）：
// 连接（地址、路径、发送方式、TLS）→ 模型（白名单、映射、排除、模型目录）→ 请求头（头、顺序、UA）→ 身份（客户端版本、设备、会话）
// → 请求体（参数、beta、计费块、工具）→ 系统提示 → 错误处理 → 登录与刷新（OAuth 地址、client_id、提前刷新）
// → 额度（查额度、重置卡、余额、套餐）→ 其他。
var Sections = []Section{
	{SectionConnection, "连接"}, {SectionModel, "模型"}, {SectionHeader, "请求头"}, {SectionIdentity, "身份"},
	{SectionBody, "请求体"}, {SectionPrompt, "系统提示"}, {SectionError, "错误处理"}, {SectionAuth, "登录与刷新"},
	{SectionQuota, "额度"}, {SectionOther, "其他"},
}

// 组的键（标签 section= 的值）。
const (
	SectionConnection = "connection"
	SectionModel      = "model"
	SectionHeader     = "header"
	SectionIdentity   = "identity"
	SectionBody       = "body"
	SectionPrompt     = "prompt"
	SectionError      = "error"
	SectionAuth       = "auth"
	SectionQuota      = "quota"
	SectionOther      = "other"
)

// knownSection 是 Sections 里有没有 key。
func knownSection(key string) bool {
	for _, s := range Sections {
		if s.Key == key {
			return true
		}
	}
	return false
}

// RowKeyed 是按行合并的切片类型实现的（例：errtab.Rows）：返回认行的字段（yaml 名）。Schema 把它写进 x-row-keys，
// 网页按它显示合并后的表（默认的行加上改过的行）。
type RowKeyed interface {
	RowKeys() []string
}

// RowDeletable 是按行合并、能删上一层的行的切片类型实现的（例：errtab.Rows）：返回删除标记的字段（yaml 名）。
type RowDeletable interface {
	RowDelete() string
}

type node = map[string]any

func schemaOf(t reflect.Type, tag string) (node, error) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	s := scalar(t)
	switch t.Kind() {
	case reflect.Slice, reflect.Array:
		items, err := schemaOf(t.Elem(), "")
		if err != nil {
			return nil, err
		}
		s = node{"type": "array", "items": items}
		if k, ok := reflect.Zero(t).Interface().(RowKeyed); ok {
			s["x-row-keys"] = k.RowKeys()
		}
		if d, ok := reflect.Zero(t).Interface().(RowDeletable); ok {
			s["x-row-delete"] = d.RowDelete()
		}
	case reflect.Map:
		if t.Key().Kind() != reflect.String {
			return nil, fmt.Errorf("映射 %s 的键要是字符串", t)
		}
		vals, err := schemaOf(t.Elem(), "")
		if err != nil {
			return nil, err
		}
		s = node{"type": "object", "additionalProperties": vals}
	case reflect.Struct:
		props := node{}
		order, err := fields(t, props, nil)
		if err != nil {
			return nil, err
		}
		s = node{"type": "object", "properties": props, "additionalProperties": false, "x-order": order}
	default:
		if s == nil {
			return nil, fmt.Errorf("选项里不能用 %s 类型", t)
		}
	}
	if err := applyTag(s, tag); err != nil {
		return nil, err
	}
	return s, nil
}

// scalar 是布尔、字符串、数的 Schema；别的类型返回 nil。无符号整数写上范围（例：uint16 是 0 到 65535）。
func scalar(t reflect.Type) node {
	switch t.Kind() {
	case reflect.Bool:
		return node{"type": "boolean"}
	case reflect.String:
		return node{"type": "string"}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return node{"type": "integer"}
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		s := node{"type": "integer", "minimum": 0}
		if t.Bits() < 64 {
			s["maximum"] = uint64(1)<<t.Bits() - 1
		}
		return s
	case reflect.Float32, reflect.Float64:
		return node{"type": "number"}
	}
	return nil
}

// fields 把结构的字段写进 props，字段名按先后接在 order 后面返回；yaml:",inline" 的嵌入结构摊平。
func fields(t reflect.Type, props node, order []string) ([]string, error) {
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		name, opts, _ := strings.Cut(f.Tag.Get("yaml"), ",")
		if name == "-" {
			continue
		}
		if strings.Contains(opts, "inline") {
			ft := f.Type
			for ft.Kind() == reflect.Pointer {
				ft = ft.Elem()
			}
			var err error
			if order, err = fields(ft, props, order); err != nil {
				return nil, err
			}
			continue
		}
		if name == "" {
			name = strings.ToLower(f.Name)
		}
		if _, dup := props[name]; dup {
			return nil, fmt.Errorf("选项字段 %s 写了两次", name)
		}
		s, err := schemaOf(f.Type, f.Tag.Get("jsonschema"))
		if err != nil {
			return nil, fmt.Errorf("字段 %s：%w", name, err)
		}
		props[name] = s
		order = append(order, name)
	}
	return order, nil
}

// tagKeys 是原样写进 Schema 的标签：标签名 → Schema 的键。
var tagKeys = map[string]string{"title": "title", "description": "description", "unit": "x-unit", "keytitle": "x-key-title", "valuetitle": "x-value-title"}

// flagTags 是不带值的标签：标签名 → 写成 true 的 Schema 键。original（空着用资源里的官方原文，Originals）也是长文字。
var flagTags = map[string][]string{"multiline": {"x-multiline"}, "original": {"x-multiline", "x-original"}, "secret": {"x-secret"},
	"ordered": {"x-ordered"}, "catalog": {"x-catalog"}}

// applyTag 读 jsonschema 标签（写法见 Schema）。
func applyTag(s node, tag string) error {
	if tag == "" {
		return nil
	}
	for _, kv := range strings.Split(tag, ",") {
		k, v, ok := strings.Cut(kv, "=")
		if flags, isFlag := flagTags[k]; isFlag && !ok {
			for _, f := range flags {
				s[f] = true
			}
			continue
		}
		if !ok {
			return fmt.Errorf("jsonschema 标签 %q 写法不对", kv)
		}
		if key, ok := tagKeys[k]; ok {
			s[key] = v
			continue
		}
		switch k {
		case "section", "order":
			if err := applySection(s, k, v); err != nil {
				return err
			}
		case "enum":
			if err := addEnum(s, v); err != nil {
				return err
			}
		case "minimum", "maximum":
			n, err := strconv.ParseFloat(v, 64)
			if err != nil {
				return fmt.Errorf("%s %q 不是数", k, v)
			}
			s[k] = n
		default:
			return fmt.Errorf("jsonschema 标签不认识 %s", k)
		}
	}
	return nil
}

// applySection 读 section=组、order=数（组内先后）。
func applySection(s node, k, v string) error {
	if k == "section" {
		if !knownSection(v) {
			return fmt.Errorf("section 不认识 %q（见 opt.Sections）", v)
		}
		s["x-section"] = v
		return nil
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return fmt.Errorf("order %q 不是整数", v)
	}
	s["x-section-order"] = n
	return nil
}

// addEnum 读一个 enum=值 或 enum=值:中文：值加进 enum；写了中文时中文按同样的先后加进 x-enum-titles（没写中文的值用值本身）。
func addEnum(s node, v string) error {
	v, title, titled := strings.Cut(v, ":")
	list, _ := s["enum"].([]any)
	titles, had := s["x-enum-titles"].([]any)
	if titled && !had { // 前面没写中文的值，中文就是值本身
		titles = []any{}
		for _, e := range list {
			titles = append(titles, fmt.Sprint(e))
		}
	}
	if titled || had {
		if !titled {
			title = v
		}
		s["x-enum-titles"] = append(titles, title)
	}
	var e any = v
	if s["type"] == "integer" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return fmt.Errorf("enum %q 不是整数", v)
		}
		e = n
	}
	s["enum"] = append(list, e)
	return nil
}

// plain 把选项值换成 JSON 的普通值（经 YAML，字段名同 yaml 标签）。
func plain(v any) (any, error) {
	b, err := yaml.Marshal(v)
	if err != nil {
		return nil, err
	}
	var out any
	if err := yaml.Unmarshal(b, &out); err != nil {
		return nil, err
	}
	return normalize(out), nil
}

// normalize 把 YAML 解出来的值换成 JSON 能写、jsonschema 能校验的值：映射的键都是字符串，整数换成 json.Number。
func normalize(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			x[k] = normalize(e)
		}
		return x
	case map[any]any:
		m := make(map[string]any, len(x))
		for k, e := range x {
			m[fmt.Sprint(k)] = normalize(e)
		}
		return m
	case []any:
		for i, e := range x {
			x[i] = normalize(e)
		}
		return x
	case int:
		return json.Number(strconv.Itoa(x))
	case int64:
		return json.Number(strconv.FormatInt(x, 10))
	case uint64:
		return json.Number(strconv.FormatUint(x, 10))
	case float64:
		return json.Number(strconv.FormatFloat(x, 'g', -1, 64))
	}
	return v
}

// putDefaults 把默认值写进每个属性的 default（只写有值的）。
func putDefaults(s node, dv any) {
	m, ok := dv.(map[string]any)
	props, ok2 := s["properties"].(node)
	if !ok || !ok2 {
		return
	}
	for k, v := range m {
		p, ok := props[k].(node)
		if !ok {
			continue
		}
		if p["type"] == "object" && p["properties"] != nil {
			putDefaults(p, v)
			continue
		}
		p["default"] = v
	}
}

// compiled 是按类型编好的 Schema，校验用。
var compiled sync.Map // reflect.Type → *jsonschema.Schema 或 error

// checkSchema 按 T 的 Schema 校验 v。
func checkSchema[T any](v *T) error {
	t := reflect.TypeFor[T]()
	c, ok := compiled.Load(t)
	if !ok {
		c = compileSchema[T]()
		compiled.Store(t, c)
	}
	sch, ok := c.(*jsonschema.Schema)
	if !ok {
		return c.(error)
	}
	pv, err := plain(v)
	if err != nil {
		return err
	}
	if err := sch.Validate(pv); err != nil {
		return schemaError(err)
	}
	return nil
}

func compileSchema[T any]() any {
	var zero T
	b, err := Schema(zero)
	if err != nil {
		return err
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(b))
	if err != nil {
		return err
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource("opt.json", doc); err != nil {
		return err
	}
	s, err := c.Compile("opt.json")
	if err != nil {
		return err
	}
	return s
}

// schemaError 把校验错误写成一行一条：字段路径 + 原因。
func schemaError(err error) error {
	ve, ok := err.(*jsonschema.ValidationError)
	if !ok {
		return err
	}
	var lines []string
	var walk func(e *jsonschema.ValidationError)
	walk = func(e *jsonschema.ValidationError) {
		if len(e.Causes) == 0 {
			path := "/" + strings.Join(e.InstanceLocation, "/")
			lines = append(lines, fmt.Sprintf("%s：%v", path, e.ErrorKind))
			return
		}
		for _, c := range e.Causes {
			walk(c)
		}
	}
	walk(ve)
	return fmt.Errorf("选项不合 Schema：%s", strings.Join(lines, "；"))
}

// JSON 把选项值写成 JSON（字段名同 yaml 标签，和 Schema 的 default 同一套写法）。例：第 1 层默认值交给管理接口。
func JSON[T any](v T) ([]byte, error) {
	pv, err := plain(v)
	if err != nil {
		return nil, err
	}
	return json.Marshal(pv)
}
