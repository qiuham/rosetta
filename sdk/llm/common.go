package llm

import (
	"bytes"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"
	"unsafe"

	"rosetta/sdk/convert"
	"rosetta/sdk/errtab"
	"rosetta/sdk/jsonv"
	"rosetta/sdk/jsonw"
)

// Common 是大模型转换器都有的选项（设计稿 6.3 的 llm.Common）。
//
// 字段的先后就是网页上的先后（Schema 的 x-order）：常用的在前。
type Common struct {
	// Models 是模型白名单（网页叫“接的模型”，文件名式通配，例 ["gpt-*"]）：写了就只接名字（换名以后的）匹配的模型，
	// 不看号的模型清单；没写就按号的模型清单接（照 CPA）。路由用它，转换器不看。
	Models []string `yaml:"models" jsonschema:"title=模型白名单,description=留空按账号清单，支持 * 通配,section=model,order=10"`
	// ModelMap 是客户端模型名 → 上游模型名；先找精确项，没有再找最长的 * 前缀项。
	ModelMap map[string]string `yaml:"model_map" jsonschema:"title=模型映射,description=* 只能放在末尾,keytitle=请求模型,valuetitle=实际模型,section=model,order=20"`
	// ExcludeModels 是排除的模型（通配，照 CPA 的 excluded-models）：客户端发的名字或换名以后的名字匹配就不接。路由用它。
	ExcludeModels []string `yaml:"exclude_models" jsonschema:"title=排除模型,description=支持 * 通配,section=model,order=30"`
	// Errors 是错误表：状态码 + 错误码 → 信号预设的名字（6.3）。转换器的 Classify 先跑自己的 Go 逻辑，没结论再查表。
	// 用户写的行和默认表按行合并（errtab.Rows），不整张换掉。
	Errors       errtab.Rows  `yaml:"errors" jsonschema:"title=错误处理,section=error,order=10"`
	SystemPrompt SystemPrompt `yaml:"system_prompt" jsonschema:"title=系统提示,description=修改客户端的系统提示"`
	// ClientVersion 是官方客户端版本号，转换器用它拼 User-Agent 等。
	ClientVersion string `yaml:"client_version" jsonschema:"title=客户端版本,description=用于 User-Agent,section=identity,order=10"`
	// Params 是客户端没给时补的默认参数：参数名 → 值。能写哪些、范围多大由转换器在 Go 里列出（ValidateParams）。
	// 例：{max_tokens: 32000}。
	Params map[string]float64 `yaml:"params" jsonschema:"title=默认参数,description=客户端未设置时使用,keytitle=参数,valuetitle=值,section=body,order=10"`
	// DisableMessages 是错误信息里出现就算“号被停用”的原文片段（上游的错误体只有文字、没有错误码时用；区分大小写，
	// 整段包含就算）。认出来用预设 disable。例：Anthropic 的 "This organization has been disabled"。
	DisableMessages []string `yaml:"disable_messages" jsonschema:"title=停用关键词,description=错误含此句时停用账号,section=error,order=20"`

	table   *errtab.Table // Validate 编好的错误表
	presets map[string]errtab.Preset
}

// SystemPrompt 是改客户端系统提示的选项。按这个顺序做：Replace（写了就整个换掉）→ Remove → Prepend。
type SystemPrompt struct {
	Prepend []string `yaml:"prepend" jsonschema:"title=前置内容,description=添加到最前，每项一段,multiline,section=prompt,order=10"` // 在客户端系统提示前面加几段，每项一段
	Replace string   `yaml:"replace" jsonschema:"title=替换内容,description=填写后替换整段,multiline,section=prompt,order=12"`    // 整个换掉客户端系统提示，换成这一段
	Remove  []Match  `yaml:"remove" jsonschema:"title=删除内容,description=删除匹配的部分,section=prompt,order=14"`               // 删匹配的段（问题 4 定了乙：只认整段完全相同和已识别的块的开头）
}

// IsZero 报告没写 system_prompt。
func (s *SystemPrompt) IsZero() bool {
	return s.Replace == "" && len(s.Remove) == 0 && len(s.Prepend) == 0
}

// Match 是系统提示里一块的匹配：Exact 整块完全相同，Prefix 以它开头，两个只写一个。
// Unit 是按什么切块（问题 4 乙的“已识别的块”）：
//   - 空（默认）：整段，即客户端系统提示里的一段（Claude 的 system 数组的一项）。
//   - line：一行（去掉行首的空白再比）；删时连行尾换行一起删。
//   - sentence：一句：从段首、行首或“. ”后面开始，到这一行里第一个句号为止；删时连前面的一个空格一起删。
//
// 例：{unit: sentence, prefix: "Dual-use security tools (C2 frameworks"}；{unit: line, prefix: "- Text inside <pasted_content> tags"}。
type Match struct {
	Unit   string `yaml:"unit" jsonschema:"title=匹配单位,enum=:整段,enum=line:按行,enum=sentence:按句"`
	Exact  string `yaml:"exact" jsonschema:"title=完全匹配"`
	Prefix string `yaml:"prefix" jsonschema:"title=开头匹配"`
}

// 切块的单位。
const (
	UnitSegment  = ""
	UnitLine     = "line"
	UnitSentence = "sentence"
)

// Is 报告一块文字 text 匹不匹配。
func (m Match) Is(text string) bool {
	return (m.Exact != "" && text == m.Exact) || (m.Prefix != "" && strings.HasPrefix(text, m.Prefix))
}

// Param 是转换器许用的一个默认参数（params 选项）：名字和范围。
type Param struct {
	Name     string
	Min, Max float64
	Integer  bool
}

// CommonOptions 返回自己。嵌了 Common 的选项结构靠它让业务包读通用选项（例：记录里写换名以后的模型名），不用反射。
func (c *Common) CommonOptions() *Common { return c }

// Validate 查选项，编好错误表。presets 是这个转换器许用的信号预设（名字 → 预设，见 Presets）；
// 错误表里写了别的名字就报错。
func (c *Common) Validate(presets map[string]errtab.Preset) error {
	var errs []error
	for i, m := range c.SystemPrompt.Remove {
		switch {
		case (m.Exact == "") == (m.Prefix == ""):
			errs = append(errs, fmt.Errorf("system_prompt.remove[%d]：exact、prefix 要写一个，只写一个", i))
		case m.Unit != UnitSegment && m.Unit != UnitLine && m.Unit != UnitSentence:
			errs = append(errs, fmt.Errorf("system_prompt.remove[%d]：unit 只能是 line、sentence 或不写", i))
		}
	}
	for k, v := range c.ModelMap {
		if k == "" || v == "" || strings.Count(k, "*") > 1 || (strings.Contains(k, "*") && !strings.HasSuffix(k, "*")) {
			errs = append(errs, fmt.Errorf("model_map：%q → %q 写法不对（* 只能写在最后，只写一个）", k, v))
		}
	}
	errs = append(errs, checkGlobs("models", c.Models)...)
	errs = append(errs, checkGlobs("exclude_models", c.ExcludeModels)...)
	t, err := errtab.Load(c.Errors, presets)
	if err != nil {
		errs = append(errs, err)
	}
	c.table, c.presets = t, presets
	return errors.Join(errs...)
}

// MatchGlob 报告名字 s 匹配通配 p（path.Match 的写法）：选项 models、exclude_models 的通配。
func MatchGlob(p, s string) bool {
	ok, err := path.Match(p, s)
	return err == nil && ok
}

// checkGlobs 查选项 name 的每个通配（path.Match 的写法），不许空串。
func checkGlobs(name string, pats []string) []error {
	var errs []error
	for _, p := range pats {
		if _, err := path.Match(p, ""); err != nil || p == "" {
			errs = append(errs, fmt.Errorf("%s：通配 %q 写法不对", name, p))
		}
	}
	return errs
}

// Lookup 按错误表查：codes 按顺序一个一个查（例：Codex 先查 error.code，再查 error.type），第一个查到的算；
// 都查不到再查只写状态码的行。没编好表或都查不到时返回零值（Signal 是空串）。查到写了错误码的行时，Row.Code 是那个错误码。
func (c *Common) Lookup(status int, codes ...string) errtab.Row {
	if r := c.LookupCode(status, codes...); r.Signal != "" {
		return r
	}
	if c.table == nil {
		return errtab.Row{}
	}
	return c.table.Lookup(status, "")
}

// LookupCode 同 Lookup，只查写了错误码的行，不退到只写状态码的行。
func (c *Common) LookupCode(status int, codes ...string) errtab.Row {
	if c.table == nil {
		return errtab.Row{}
	}
	for _, code := range codes {
		if r := c.table.LookupCode(status, code); r.Signal != "" {
			r.Code = code
			return r
		}
	}
	return errtab.Row{}
}

// Signal 用查到的行 r（或转换器的 Go 逻辑自己定的 errtab.Row{Signal: 预设名}）算出信号：行的 cooldown、错误码
// 交给预设（f 里没写时）。预设名为空或没登记时 ok 为 false。Reason 是预设名（disable 的是“disable: 错误码”）。
func (c *Common) Signal(r errtab.Row, f errtab.Facts) (convert.Signal, bool) {
	p, ok := c.presets[r.Signal]
	if r.Signal == "" || !ok {
		return convert.Signal{}, false
	}
	if f.Cooldown == 0 {
		f.Cooldown = time.Duration(r.Cooldown) * time.Second
	}
	if f.BackoffBase == 0 {
		f.BackoffBase = time.Duration(r.BackoffBase) * time.Second
	}
	if f.BackoffMax == 0 {
		f.BackoffMax = time.Duration(r.BackoffMax) * time.Second
	}
	if f.Code == "" {
		f.Code = r.Code
	}
	s := p(f)
	if s.Reason == "" {
		s.Reason = r.Signal
	}
	return s, true
}

// Disabled 报告错误信息 msg 里有没有 disable_messages 的片段；有就返回那个片段（写进原因）。
func (c *Common) Disabled(msg string) (string, bool) {
	for _, m := range c.DisableMessages {
		if m != "" && strings.Contains(msg, m) {
			return m, true
		}
	}
	return "", false
}

// MapModel 按 model_map 换模型名：先找精确项，没有再找最长的 * 前缀项；都没有就不换。
// 例子：{claude-*: a, claude-opus-*: b, claude-opus-5: c}：claude-opus-5 → c；claude-opus-4 → b；claude-haiku → a。
func (c *Common) MapModel(model string) string {
	if v, ok := c.ModelMap[model]; ok {
		return v
	}
	best, out := -1, model
	for k, v := range c.ModelMap {
		p, ok := strings.CutSuffix(k, "*")
		if ok && strings.HasPrefix(model, p) && len(p) > best {
			best, out = len(p), v
		}
	}
	return out
}

// SetBodyModel 把请求原文里的 model 换成 to（请求直通时用），别的字节不动。
// 请求体不是 JSON 对象、model 不是字符串、名字本来就一样时原样返回 body。
// 例子：to 是 deepseek-v4：{"model":"deepseek-chat","stream":true} → {"model":"deepseek-v4","stream":true}。
func SetBodyModel(body []byte, to string) []byte {
	n, m := bodyModel(body)
	if m == nil || to == m.Str() {
		return body
	}
	// 只换 model 的值那几个字节：值的原文是 body 的一段（解析不复制），按地址差算出位置；对不上时整棵树重写。
	raw := m.Raw()
	off := -1
	if len(raw) > 0 {
		off = int(uintptr(unsafe.Pointer(unsafe.SliceData(raw))) - uintptr(unsafe.Pointer(unsafe.SliceData(body))))
	}
	if off >= 0 && off+len(raw) <= len(body) && bytes.Equal(body[off:off+len(raw)], raw) {
		out := make([]byte, 0, len(body)+len(to)+2)
		out = append(out, body[:off]...)
		out = jsonw.AppendQuoted(out, to)
		return append(out, body[off+len(raw):]...)
	}
	return n.SetKey("model", jsonv.NewString(to)).Encode(make([]byte, 0, len(body)+len(to)))
}

// bodyModel 是请求体和它的 model 节点；请求体不是 JSON 对象、model 不是字符串时 model 节点是 nil。
func bodyModel(body []byte) (n, model *jsonv.Node) {
	n, err := jsonv.Parse(body)
	if err != nil || n.Kind() != jsonv.KindObject {
		return nil, nil
	}
	if m := n.Get("model"); m != nil && m.Kind() == jsonv.KindString {
		return n, m
	}
	return n, nil
}

// ValidateParams 查 params 选项：参数名要在 allowed 里，值在范围内，整数参数要是整数。
// 例：{max_tokens: 0} 报“params.max_tokens 最小是 1”；{foo: 1} 报“参数 foo 不在可选清单里”。
func (c *Common) ValidateParams(allowed []Param) error {
	var errs []error
	for k, v := range c.Params {
		var p *Param
		for i := range allowed {
			if allowed[i].Name == k {
				p = &allowed[i]
			}
		}
		switch {
		case p == nil:
			errs = append(errs, fmt.Errorf("params：参数 %s 不在可选清单里", k))
		case v < p.Min:
			errs = append(errs, fmt.Errorf("params.%s 最小是 %v", k, p.Min))
		case v > p.Max:
			errs = append(errs, fmt.Errorf("params.%s 最大是 %v", k, p.Max))
		case p.Integer && v != float64(int64(v)):
			errs = append(errs, fmt.Errorf("params.%s 要是整数", k))
		}
	}
	return errors.Join(errs...)
}

// 大模型转换器常用的默认参数。
var (
	ParamMaxTokens   = Param{Name: "max_tokens", Min: 1, Max: 1 << 30, Integer: true}
	ParamTemperature = Param{Name: "temperature", Min: 0, Max: 2}
	ParamTopP        = Param{Name: "top_p", Min: 0, Max: 1}

	// StandardParams 是三种格式的通用上游都收的默认参数（ir.ApplyParams 补的那几个）。
	StandardParams = []Param{ParamMaxTokens, ParamTemperature, ParamTopP}
)

// 信号预设的名字（设计稿 5.4 的表）。错误表里只能写这些名字，哪些能用由转换器定。
const (
	PresetUsageLimit        = "usage_limit"        // 换节点 + 摘除到重置时刻；读不到重置时刻摘除 1 小时
	PresetUsageWindow       = "usage_window"       // 同上，但至少摘除 1 分钟
	PresetRetryAfter        = "retry_after"        // 同节点再试 1 次，按 Retry-After 等（读不到时等 1 秒）
	PresetRetryOther        = "retry_other"        // 换节点，不摘除（例：过载）
	PresetCredentialInvalid = "credential_invalid" // 凭据失效：刷新后同节点再试 1 次；刷新过还失效，换节点 + 摘除（默认 30 分钟）
	PresetStripThinking     = "strip_thinking"     // 删掉思考块，同节点再试 1 次
	PresetReturn            = "return"             // 回错，不重试
	PresetCooldown          = "cooldown"           // 换节点 + 摘除到上游给的时刻（重置时刻、等多久）；没给时用行的 cooldown，再没有 1 分钟
	PresetCooldownBackoff   = "cooldown_backoff"   // 换节点 + 按连续失败次数指数退避；默认 1 秒起、最多 30 分钟
	PresetModelMissing      = "model_missing"      // 换节点 + 只冷却这个号的这个模型（默认 12 小时）
	PresetDisable           = "disable"            // 号被上游停用（封号）：换节点 + 摘除 convert.MaxEject；业务包看原因把号停用，等人工启用
)

// MarkRefreshed 是重试标记：这次尝试的凭据是 credential_invalid 刷新过的（再失效就不再刷新，换节点）。
const MarkRefreshed = "credential_refreshed"

// ReasonDisable 是 disable 信号的原因前缀：原因是“disable: 错误码或错误信息片段”；是否封号看 Signal.Kind。
const ReasonDisable = "disable"

// MarkStripThinking 是重试标记：下一次尝试删掉全部思考块再发。
const MarkStripThinking = "strip_thinking"

// presetTitles 是信号预设在网页上的中文名（错误处理表的“处理方式”），按下拉里的先后。
var presetTitles = []struct{ name, title string }{
	{PresetRetryOther, "切换账号"},
	{PresetCooldown, "冷却"},
	{PresetCooldownBackoff, "冷却（指数退避）"},
	{PresetModelMissing, "只冷却该模型"},
	{PresetUsageLimit, "额度用完"},
	{PresetUsageWindow, "窗口用完"},
	{PresetRetryAfter, "稍后重试"},
	{PresetCredentialInvalid, "刷新令牌重试"},
	{PresetStripThinking, "移除思考重试"},
	{PresetDisable, "停用"},
	{PresetReturn, "返回错误"},
}

// quickRows 是出错处理表一键加的行（网页上的按钮），照 anthropic 的 official.yaml 注释里的例子和默认表的写法：
// 429 冷却 1 分钟换号；529 过载、503 不可用换号不冷却（sub2api ratelimit_service.go 592-596：5xx 不冷却）。
var quickRows = []struct {
	title string
	row   errtab.Row
}{
	{"限流", errtab.Row{Status: 429, Signal: PresetCooldown, Cooldown: 60}},
	{"过载", errtab.Row{Status: 529, Signal: PresetRetryOther}},
	{"不可用", errtab.Row{Status: 503, Signal: PresetRetryOther}},
}

// SchemaErrors 把这个转换器许用的信号预设写进 Schema（opt.Schema 生成、解成映射的整份）里错误表的“怎么处理”：
// enum 和 x-enum-titles；一键加的行写进错误表的 x-presets（[{title, row}]，只留预设许用的）。
// c 要是 Validate 过的（许用的预设在 Validate 时交进来）。Schema 里没有错误表时不改。
func (c *Common) SchemaErrors(s map[string]any) {
	props, _ := s["properties"].(map[string]any)
	errs, _ := props["errors"].(map[string]any)
	items, _ := errs["items"].(map[string]any)
	row, _ := items["properties"].(map[string]any)
	sig, _ := row["signal"].(map[string]any)
	if sig == nil {
		return
	}
	var enum, titles []any
	for _, p := range presetTitles {
		if _, ok := c.presets[p.name]; ok {
			enum, titles = append(enum, p.name), append(titles, p.title)
		}
	}
	sig["enum"], sig["x-enum-titles"] = enum, titles
	var quick []any
	for _, q := range quickRows {
		if _, ok := c.presets[q.row.Signal]; !ok {
			continue
		}
		r := map[string]any{"status": q.row.Status, "signal": q.row.Signal}
		if q.row.Cooldown > 0 {
			r["cooldown"] = q.row.Cooldown
		}
		quick = append(quick, map[string]any{"title": q.title, "row": r})
	}
	errs["x-presets"] = quick
}

// Presets 返回名字对应的预设。转换器按自己能做的挑：例如不能刷新的转换器不给 credential_invalid。
func Presets(names ...string) map[string]errtab.Preset {
	out := make(map[string]errtab.Preset, len(names))
	for _, n := range names {
		if p, ok := allPresets[n]; ok {
			out[n] = p
		}
	}
	return out
}

var allPresets = map[string]errtab.Preset{
	PresetUsageLimit:  func(f errtab.Facts) convert.Signal { return ejectSignal(f, 0, convert.KindQuota) },
	PresetUsageWindow: func(f errtab.Facts) convert.Signal { return ejectSignal(f, time.Minute, convert.KindQuota) },
	PresetRetryAfter: func(f errtab.Facts) convert.Signal {
		w := f.Wait
		if w < 0 {
			w = time.Second
		}
		return convert.Signal{Then: convert.RetrySame, Times: 1, Wait: w, Kind: convert.KindRateLimit}
	},
	PresetRetryOther: func(errtab.Facts) convert.Signal {
		return convert.Signal{Then: convert.RetryOther, Kind: convert.KindCapacity}
	},
	PresetCredentialInvalid: func(f errtab.Facts) convert.Signal {
		if slices.Contains(f.Marks, MarkRefreshed) { // 刷新过的凭据还是失效：换节点，冷却（照 CPA conductor_cooldown.go 1904-1910，30 分钟）
			d := f.Cooldown
			if d <= 0 {
				d = 30 * time.Minute
			}
			return convert.Signal{Then: convert.RetryOther, EjectUntil: f.Now.Add(min(d, convert.MaxEject)), Kind: convert.KindAuth}
		}
		return convert.Signal{Then: convert.RetrySame, Times: 1, CredentialInvalid: true, Marks: []string{MarkRefreshed}, Kind: convert.KindAuth}
	},
	PresetCooldown: func(f errtab.Facts) convert.Signal {
		d := f.Cooldown
		if d <= 0 {
			d = time.Minute // 照 CPA transient-error-cooldown 的默认 60 秒（conductor_cooldown.go 123-136）
		}
		s := ejectFor(f, d, 0)
		s.Kind = convert.KindRateLimit
		return s
	},
	PresetCooldownBackoff: func(f errtab.Facts) convert.Signal {
		base, max := f.BackoffBase, f.BackoffMax
		if base <= 0 {
			base = time.Second
		}
		if max <= 0 {
			max = 30 * time.Minute
		}
		max = min(max, convert.MaxEject)
		if base > max {
			base = max
		}
		return convert.Signal{Then: convert.RetryOther, EjectUntil: f.Now.Add(base), Kind: convert.KindRateLimit,
			BackoffBase: base, BackoffMax: max}
	},
	PresetModelMissing: func(f errtab.Facts) convert.Signal {
		d := f.Cooldown
		if d <= 0 {
			d = 12 * time.Hour
		}
		d = min(d, convert.MaxEject)
		return convert.Signal{Then: convert.RetryOther, EjectUntil: f.Now.Add(d), OnlyKey: true, Kind: convert.KindModelMissing}
	},
	PresetDisable: func(f errtab.Facts) convert.Signal {
		r := ReasonDisable
		if f.Code != "" {
			r += ": " + f.Code
		}
		return convert.Signal{Then: convert.RetryOther, EjectUntil: f.Now.Add(convert.MaxEject), Reason: r, Kind: convert.KindDisabled}
	},
	PresetStripThinking: func(errtab.Facts) convert.Signal {
		return convert.Signal{Then: convert.RetrySame, Times: 1, Marks: []string{MarkStripThinking}}
	},
	PresetReturn: func(errtab.Facts) convert.Signal {
		return convert.Signal{Then: convert.Return, Kind: convert.KindInvalidRequest}
	},
}

// ejectSignal：换节点，摘除到上游给的时刻（ejectFor）；都没有时用行的 cooldown，再没有 1 小时。不短于 lo。
func ejectSignal(f errtab.Facts, lo time.Duration, kind convert.Kind) convert.Signal {
	d := f.Cooldown
	if d <= 0 {
		d = time.Hour
	}
	s := ejectFor(f, d, lo)
	s.Kind = kind
	return s
}

// ejectFor：换节点，摘除时长按上游给的定——先看重置时刻（ResetAt），再看叫等多久（Wait，例：Retry-After、RetryInfo）；
// 都没有用 def。不短于 lo，最多 convert.MaxEject（设计稿 5.4）。
func ejectFor(f errtab.Facts, def, lo time.Duration) convert.Signal {
	d := def
	switch {
	case !f.ResetAt.IsZero() && f.ResetAt.After(f.Now):
		d = f.ResetAt.Sub(f.Now)
	case f.Wait > 0:
		d = f.Wait
	}
	d = min(max(d, lo), convert.MaxEject)
	return convert.Signal{Then: convert.RetryOther, EjectUntil: f.Now.Add(d)}
}
