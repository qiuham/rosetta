package opt

import (
	"encoding/json"
	"strings"
	"testing"

	"rosetta/sdk/convert"
)

// sample 是测试用的选项：像一个转换器的 Options（设计稿 6.2 的 Antigravity 例子）。
type sample struct {
	Base            `yaml:",inline"`
	ThinkingLevel   string            `yaml:"thinking_level" jsonschema:"description=思考档位,enum=LOW,enum=MEDIUM,enum=HIGH"`
	MaxOutputTokens int               `yaml:"max_output_tokens" jsonschema:"minimum=1"`
	IncludeThoughts bool              `yaml:"include_thoughts"`
	Labels          map[string]string `yaml:"labels"`
	Stops           []string          `yaml:"stops"`
}

func (s *sample) Validate() error { return s.Base.Validate() }

func defaults() sample {
	return sample{ThinkingLevel: "HIGH", MaxOutputTokens: 262144, IncludeThoughts: true,
		Labels: map[string]string{"a": "1", "b": "2"}, Stops: []string{"x", "y", "z"}}
}

// 6.2：拼错的字段拒绝加载，说清哪一行哪个字段。
func TestLoadRejectsUnknownField(t *testing.T) {
	_, err := Load(defaults(), []byte("think_level: LOW\n"))
	if err == nil || !strings.Contains(err.Error(), "字段 think_level 没有声明") {
		t.Fatalf("要报没声明的字段，得 %v", err)
	}
}

func TestLoadRejectsDuplicateKey(t *testing.T) {
	_, err := Load(defaults(), []byte("thinking_level: LOW\nthinking_level: HIGH\n"))
	if err == nil || !strings.Contains(err.Error(), "写了两次") {
		t.Fatalf("要报重复的键，得 %v", err)
	}
}

// Schema 校验：枚举外的值、低于下限的值拒绝加载。
func TestLoadRejectsBySchema(t *testing.T) {
	for _, y := range []string{"thinking_level: HUGE\n", "max_output_tokens: 0\n"} {
		if _, err := Load(defaults(), []byte(y)); err == nil || !strings.Contains(err.Error(), "Schema") {
			t.Errorf("%q 应该按 Schema 拒绝，得 %v", y, err)
		}
	}
}

// 6.4：三层合并：标量整个换，映射按键盖，列表整个换；写了零值（false、0 以外的空列表）也算写了。
func TestLoadLayers(t *testing.T) {
	up := []byte("thinking_level: MEDIUM\nlabels: {b: up, c: up}\nstops: [p]\n")
	acct := []byte("thinking_level: LOW\ninclude_thoughts: false\nlabels: {c: acct}\nstops: []\n")
	o, err := Load(defaults(), up, acct)
	if err != nil {
		t.Fatal(err)
	}
	if o.ThinkingLevel != "LOW" || o.IncludeThoughts || o.MaxOutputTokens != 262144 {
		t.Errorf("标量：%+v", o)
	}
	if len(o.Labels) != 3 || o.Labels["a"] != "1" || o.Labels["b"] != "up" || o.Labels["c"] != "acct" {
		t.Errorf("映射按键盖：%v", o.Labels)
	}
	if len(o.Stops) != 0 {
		t.Errorf("列表整个换（账号层写了空列表）：%v", o.Stops)
	}
	// 只改一个账号，不影响默认值（每次加载从新的默认值开始）。
	o2, _ := Load(defaults(), up)
	if o2.ThinkingLevel != "MEDIUM" || !o2.IncludeThoughts || len(o2.Stops) != 1 {
		t.Errorf("别的账号：%+v", o2)
	}
}

// 6.3 headers 的界限：传输管的头、空名字、delete 同时写 value，都拒绝。
func TestHeadersRejected(t *testing.T) {
	for _, y := range []string{
		"headers: [{name: Host, value: x}]\n",
		"headers: [{name: Content-Length, value: '1'}]\n",
		"headers: [{name: ' ', value: x}]\n",
		"headers: [{name: X-A, value: x, delete: true}]\n",
		"pass_headers: ['[']\n",
	} {
		if _, err := Load(defaults(), []byte(y)); err == nil {
			t.Errorf("%q 应该拒绝", y)
		}
	}
}

// 请求头按层叠：默认身份 → 客户端转来的（pass_headers）→ headers 选项；凭据槽不动。
func TestHeaderLayers(t *testing.T) {
	b := Base{PassHeaders: []string{"x-trace-*"},
		Headers: []Header{{Name: "User-Agent", Value: "mine"}, {Name: "X-Drop", Delete: true}, {Name: "X-New", Value: "n"}}}
	profile := convert.Header{{Name: "User-Agent", Value: "def"}, {Name: "X-Drop", Value: "d"}, {Name: "X-Trace-Id", Value: "def"}}
	client := convert.Header{{Name: "X-Trace-Id", Value: "c1"}, {Name: "X-Trace-Id", Value: "c2"}, {Name: "X-Other", Value: "o"}}
	h := b.Apply(b.Pass(b.Profile(profile), client))
	h = append(h, convert.Field{Name: "Authorization", Slot: convert.SlotRequired})
	got := map[string][]string{}
	for _, f := range h {
		got[f.Name] = append(got[f.Name], f.Value)
	}
	want := map[string][]string{"User-Agent": {"mine"}, "X-Trace-Id": {"c1", "c2"}, "X-New": {"n"}, "Authorization": {""}}
	gb, _ := json.Marshal(got)
	wb, _ := json.Marshal(want)
	if string(gb) != string(wb) {
		t.Errorf("得 %s\n要 %s", gb, wb)
	}
	if !(&Base{ReplaceHeaders: true}).Profile(profile).Has("User-Agent") == false {
		t.Error("replace_headers 时不要默认身份")
	}
	// Set：多个同名的换成一个。
	h2 := Set(convert.Header{{Name: "A", Value: "1"}, {Name: "B"}, {Name: "a", Value: "2"}}, "A", "x")
	if len(h2) != 2 || h2[0].Value != "x" || h2[1].Name != "B" {
		t.Errorf("Set：%v", h2)
	}
}

// Schema：字段名取 yaml 标签，嵌入的摊平，没声明的字段不许，枚举、下限、默认值都写进去。
func TestSchema(t *testing.T) {
	b, err := Schema(defaults())
	if err != nil {
		t.Fatal(err)
	}
	var s map[string]any
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	props := s["properties"].(map[string]any)
	tl := props["thinking_level"].(map[string]any)
	if tl["description"] != "思考档位" || len(tl["enum"].([]any)) != 3 || tl["default"] != "HIGH" {
		t.Errorf("thinking_level：%v", tl)
	}
	if props["max_output_tokens"].(map[string]any)["minimum"] != 1.0 {
		t.Errorf("max_output_tokens：%v", props["max_output_tokens"])
	}
	for _, k := range []string{"headers", "replace_headers", "pass_headers", "labels", "stops", "include_thoughts"} {
		if props[k] == nil {
			t.Errorf("少了 %s", k)
		}
	}
	if s["additionalProperties"] != false {
		t.Error("没声明的字段要不许写")
	}
}

// JSON：字段名同 yaml 标签，嵌入的 Base 摊平；和 Schema 的 default 同一套写法。
func TestJSON(t *testing.T) {
	b, err := JSON(defaults())
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	if m["thinking_level"] != "HIGH" || m["max_output_tokens"] != float64(262144) || m["include_thoughts"] != true {
		t.Fatalf("JSON：%s", b)
	}
	if _, ok := m["headers"]; !ok {
		t.Fatalf("Base 的字段要摊平：%s", b)
	}
}

// tlsDefaults 是带 TLS 档案的第 1 层（形状照 Codex 的 official.yaml，编号写十六进制）。
const tlsDefaults = `tls:
  supported_versions: [0x0304, 0x0303]
  cipher_suites: [0x1302, 0x1301, 0x1303, 0x00ff]
  extensions: [43, 10, 0, 51, 13, 16]
  shuffle_extensions: true
  curves: [0x11ec, 0x001d]
  key_share_groups: [0x11ec]
  signature_algorithms: [0x0403, 0x0804]
  alpn_protocols: [h2, http/1.1]
`

// TLS 档案是通用选项：十六进制编号；按字段合层（只写 cipher_suites 的层只换套件，列表整个换）；不改第 1 层的值；
// tls: null 关掉。
func TestTLSLayers(t *testing.T) {
	first, err := Load(defaults(), []byte(tlsDefaults))
	if err != nil {
		t.Fatal(err)
	}
	p := first.TLS
	if p == nil || p.CipherSuites[0] != 0x1302 || !p.ShuffleExtensions || p.ALPNProtocols[1] != "http/1.1" {
		t.Fatalf("第 1 层：%+v", p)
	}
	o, err := Load(*first, []byte("tls: {cipher_suites: [0x1301, 0x1302]}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := o.TLS; len(got.CipherSuites) != 2 || got.CipherSuites[0] != 0x1301 || got.Curves[0] != 0x11ec || !got.ShuffleExtensions {
		t.Fatalf("上游层只换套件：%+v", got)
	}
	if len(p.CipherSuites) != 4 || o.TLS == p {
		t.Fatalf("合层不能改第 1 层的档案：%+v", p)
	}
	if o, err = Load(*first, []byte("tls: null\n")); err != nil || o.TLS != nil {
		t.Fatalf("tls: null 要关掉档案：%v %+v", err, o)
	}
}

// 写错的档案合完以后拒绝：不认识或不安全的套件、核心不支持的扩展、不认识的组、ALPN 和扩展 16 对不上、编号超出 uint16。
func TestTLSRejected(t *testing.T) {
	first, err := Load(defaults(), []byte(tlsDefaults))
	if err != nil {
		t.Fatal(err)
	}
	for y, want := range map[string]string{
		"tls: {cipher_suites: [0x0005]}\n":                 "0x0005",
		"tls: {extensions: [43, 10, 0, 51, 13, 16, 28]}\n": "扩展 28",
		"tls: {curves: [0x0099]}\n":                        "0x0099",
		"tls: {alpn_protocols: []}\n":                      "扩展 16",
		"tls: {websocket_alpn_protocols: [h2]}\n":          "websocket_alpn_protocols",
		"tls: {cipher_suites: [70000]}\n":                  "70000",
	} {
		if _, err := Load(*first, []byte(y)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q 要拒绝（%s），得 %v", y, want, err)
		}
	}
}

// Schema 里有 tls，第 1 层的档案写进各字段的 default；编号的范围是 uint16。
func TestTLSSchema(t *testing.T) {
	first, err := Load(defaults(), []byte(tlsDefaults))
	if err != nil {
		t.Fatal(err)
	}
	b, err := Schema(*first)
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Properties map[string]struct {
			Properties map[string]struct {
				Default any `json:"default"`
				Items   struct {
					Maximum float64 `json:"maximum"`
				} `json:"items"`
			} `json:"properties"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	cs := s.Properties["tls"].Properties["cipher_suites"]
	if cs.Items.Maximum != 65535 || cs.Default == nil {
		t.Fatalf("Schema 的 tls.cipher_suites：%+v", cs)
	}
}

// tagged 是测网页用的标签：中文名、分组和组内先后、枚举的中文、单位、映射两列的名字、长文字、有先后的列表、模型目录、按行合并的切片。
type tagged struct {
	Mode  string            `yaml:"mode" jsonschema:"title=方式,section=body,order=20,enum=:不写,enum=fast:快"`
	Wait  int               `yaml:"wait" jsonschema:"title=等多久,unit=秒"`
	List  []string          `yaml:"list" jsonschema:"ordered"`
	Cat   map[string]string `yaml:"cat" jsonschema:"catalog"`
	Map   map[string]string `yaml:"map" jsonschema:"keytitle=请求,valuetitle=实际"`
	Note  string            `yaml:"note" jsonschema:"multiline"`
	Orig  string            `yaml:"orig" jsonschema:"original"`
	Key   string            `yaml:"key" jsonschema:"secret"`
	Rows  keyedRows         `yaml:"rows"`
	Inner struct {
		B string `yaml:"b"`
		A string `yaml:"a"`
	} `yaml:"inner"`
}

type keyedRows []struct {
	K string `yaml:"k"`
}

func (keyedRows) RowKeys() []string { return []string{"k"} }

func TestSchemaTags(t *testing.T) {
	b, err := Schema(tagged{})
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Order []string                  `json:"x-order"`
		Props map[string]map[string]any `json:"properties"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	p := s.Props
	if strings.Join(s.Order, ",") != "mode,wait,list,cat,map,note,orig,key,rows,inner" {
		t.Errorf("x-order：%v", s.Order)
	}
	if io := p["inner"]["x-order"].([]any); len(io) != 2 || io[0] != "b" {
		t.Errorf("里层的 x-order：%v", io)
	}
	if p["mode"]["title"] != "方式" || p["mode"]["x-section"] != "body" || p["mode"]["x-section-order"] != float64(20) || p["wait"]["x-section"] != nil {
		t.Errorf("title、x-section、x-section-order：%v %v", p["mode"], p["wait"])
	}
	schemaSections(t, b, p)
	schemaExtras(t, p)
}

func schemaSections(t *testing.T, b []byte, p map[string]map[string]any) {
	if p["list"]["x-ordered"] != true || p["cat"]["x-catalog"] != true {
		t.Errorf("x-ordered、x-catalog：%v %v", p["list"], p["cat"])
	}
	var root struct {
		Sections []Section `json:"x-sections"`
	}
	if err := json.Unmarshal(b, &root); err != nil || len(root.Sections) != len(Sections) || root.Sections[0].Title != "连接" || root.Sections[9].Key != SectionOther {
		t.Errorf("x-sections：%+v %v", root.Sections, err)
	}
}

func schemaExtras(t *testing.T, p map[string]map[string]any) {
	if e, ti := p["mode"]["enum"].([]any), p["mode"]["x-enum-titles"].([]any); len(e) != 2 || e[1] != "fast" || ti[0] != "不写" || ti[1] != "快" {
		t.Errorf("枚举：%v %v", e, ti)
	}
	if p["wait"]["x-unit"] != "秒" || p["map"]["x-key-title"] != "请求" || p["map"]["x-value-title"] != "实际" || p["note"]["x-multiline"] != true {
		t.Errorf("x-unit、x-key-title、x-multiline：%v %v %v", p["wait"], p["map"], p["note"])
	}
	if p["orig"]["x-original"] != true || p["orig"]["x-multiline"] != true || p["key"]["x-secret"] != true {
		t.Errorf("x-original、x-secret：%v %v", p["orig"], p["key"])
	}
	schemaRows(t, p)
}

func schemaRows(t *testing.T, p map[string]map[string]any) {
	if k, _ := p["rows"]["x-row-keys"].([]any); len(k) != 1 || k[0] != "k" {
		t.Errorf("x-row-keys：%v", p["rows"])
	}
}

// section 只能写 Sections 里的组；order 要是整数。
func TestSchemaBadSection(t *testing.T) {
	type bad struct {
		X string `yaml:"x" jsonschema:"section=top"`
	}
	if _, err := Schema(bad{}); err == nil || !strings.Contains(err.Error(), "section") {
		t.Errorf("section 写错要报错，得 %v", err)
	}
	type badOrder struct {
		X string `yaml:"x" jsonschema:"section=body,order=first"`
	}
	if _, err := Schema(badOrder{}); err == nil || !strings.Contains(err.Error(), "order") {
		t.Errorf("order 不是整数要报错，得 %v", err)
	}
}

// mapOpts 测映射里写 null 删掉上一层的键（v5-detail）。
type mapOpts struct {
	Base `yaml:",inline"`
	Map  map[string]string `yaml:"map"`
	In   struct {
		M map[string]int `yaml:"m"`
	} `yaml:"in"`
}

// 映射里值写 null：删掉上一层的这个键（里层结构的映射也行）；下一层再写回来就又有了。默认值本身不被改。
func TestLoadMapNull(t *testing.T) {
	def := mapOpts{Map: map[string]string{"a": "1", "b": "2"}}
	def.In.M = map[string]int{"x": 1, "y": 2}
	o, err := Load(def, []byte("map: {a: null, c: \"3\"}\nin: {m: {y: null}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(o.Map) != 2 || o.Map["b"] != "2" || o.Map["c"] != "3" || len(o.In.M) != 1 || o.In.M["x"] != 1 {
		t.Fatalf("删键：%+v %+v", o.Map, o.In.M)
	}
	if _, ok := o.Map["a"]; ok {
		t.Fatal("a 应该删掉")
	}
	if len(def.Map) != 2 || def.Map["a"] != "1" {
		t.Fatalf("默认值被改了：%v", def.Map)
	}
	o, err = Load(def, []byte("map: {a: null}"), []byte("map: {a: \"9\"}"))
	if err != nil || o.Map["a"] != "9" {
		t.Fatalf("下一层写回来：%v %v", o.Map, err)
	}
}
