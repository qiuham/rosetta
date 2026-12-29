// Package errtab 是错误表的查法（设计稿 plan-core-sdk.md 6.3）：一张小的决定表，“状态码 + 错误码 → 信号预设的名字”。
// 它的能力写死，只有这些：
//  1. 匹配：status、code 都是精确匹配；不写表示不限，但两个不能都不写。
//  2. 优先级固定，和行的先后无关：状态码 + 错误码都写的先比；然后只写错误码的；最后只写状态码的。
//  3. 结果只能是一个信号预设的名字；预设由转换器在 Go 里登记，哪些能用也由 Go 定。一行还能写一个值 cooldown（秒）：
//     上游没给时刻时，摘除的预设用它当默认时长（例：403 冷却 30 分钟）。
//  4. 加载时拒绝：两个键都空、同一组键重复、预设名没登记。
//  5. 分层时按行合并（Rows）：后一层的行代替前一层“状态码 + 错误码”相同的那一行，新键加在后面，别的行留着。
//     删掉上一层的一行就写同一组键加 delete: true（v5-detail，用户 11-27：默认行能改能删）；改一行的键就是删掉旧键、加上新键。
//     删掉的行查不到，走转换器自己的默认（和 signal: return 不完全一样：return 会挡住只写状态码的那一行）。
//
// 错误码从哪取、重置时刻怎么读，由转换器定，查表时传进来。
package errtab

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"rosetta/sdk/convert"
)

// Row 是错误表的一行（YAML：{status: 429, code: usage_limit_reached, signal: usage_limit}）。
// Cooldown 是秒数（和别的时长选项一样写整数），0 表示用预设自己的默认值。
type Row struct {
	Status   int    `yaml:"status" jsonschema:"title=状态码,description=留空则不限制"`
	Code     string `yaml:"code" jsonschema:"title=错误码,description=留空则不限制"`
	Signal   string `yaml:"signal" jsonschema:"title=处理方式"`
	Cooldown int    `yaml:"cooldown" jsonschema:"title=冷却时长,description=留空则使用默认值,minimum=0,unit=秒"`
	// BackoffBase、BackoffMax 是退避的起始/上限（秒），只在 backoff 类预设用；0 用预设默认值。
	BackoffBase int `yaml:"backoff_base" jsonschema:"title=退避起始,description=留空则使用预设默认值,minimum=0,unit=秒"`
	BackoffMax  int `yaml:"backoff_max" jsonschema:"title=退避上限,description=留空则使用预设默认值,minimum=0,unit=秒"`
	// Delete 为真时这一行是删除标记：分层合并时删掉上一层同一组键的行，自己不进表（见包注释第 5 条）。
	Delete bool `yaml:"delete,omitempty" jsonschema:"title=删除"`
}

// Rows 是一张错误表的行。YAML 解到已有的行上时按行合并（包注释第 5 条），不整张换掉：
// 例：默认表有 401、429 两行，用户只写 {status: 529, signal: retry_other}，结果是三行。
// 合并结果是新的切片，不改原来的（原来的可能是几个转换器共用的默认表）。
type Rows []Row

// UnmarshalYAML 按行合并。行里写了不认识的字段、同一层里同一组键写了两次都报错（行号是配置文件里的）。
func (rs *Rows) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.SequenceNode {
		for _, item := range n.Content {
			if item.Kind != yaml.MappingNode {
				continue // 交给下面的 Decode 报类型错
			}
			for i := 0; i+1 < len(item.Content); i += 2 {
				if k := item.Content[i]; !rowFields[k.Value] {
					return fmt.Errorf("第 %d 行：错误表的行没有字段 %q", k.Line, k.Value)
				}
			}
		}
	}
	var add []Row
	if err := n.Decode(&add); err != nil {
		return err
	}
	seen := make(map[key]bool, len(add))
	for i, r := range add {
		k := key{r.Status, r.Code}
		if seen[k] {
			return fmt.Errorf("第 %d 行：status %d、code %q 这一组写了两次", n.Content[i].Line, r.Status, r.Code)
		}
		seen[k] = true
	}
	out := append(Rows(nil), *rs...)
	at := rowIndex(out)
	for _, r := range add {
		k := key{r.Status, r.Code}
		if r.Delete {
			if i, ok := at[k]; ok {
				out = append(out[:i:i], out[i+1:]...)
				at = rowIndex(out)
			}
			continue
		}
		if i, ok := at[k]; ok {
			out[i] = r
			continue
		}
		at[k] = len(out)
		out = append(out, r)
	}
	*rs = out
	return nil
}

// rowIndex 是每组键在 rs 里的位置。
func rowIndex(rs Rows) map[key]int {
	at := make(map[key]int, len(rs))
	for i, r := range rs {
		at[key{r.Status, r.Code}] = i
	}
	return at
}

// RowKeys 见 opt.RowKeyed：按状态码 + 错误码认行（包注释第 5 条）。
func (Rows) RowKeys() []string { return []string{"status", "code"} }

// RowDelete 见 opt.RowDeletable：删除标记写在 delete 字段。
func (Rows) RowDelete() string { return "delete" }

// rowFields 是 Row 的 YAML 字段名，从结构标签读，不另写一份。
var rowFields = func() map[string]bool {
	m := map[string]bool{}
	t := reflect.TypeFor[Row]()
	for i := range t.NumField() {
		name, _, _ := strings.Cut(t.Field(i).Tag.Get("yaml"), ",")
		m[name] = true
	}
	return m
}()

// Facts 是转换器从错误回复里取出的、预设要用的事实。
type Facts struct {
	ResetAt     time.Time     // 额度重置时刻；读不到是零值
	Wait        time.Duration // 上游叫等多久（例：Retry-After）；0 是马上，负数是读不到（预设用自己的默认值）
	Now         time.Time
	Cooldown    time.Duration // 查到的那一行的 cooldown（上游没给时刻时的默认摘除时长）；0 是用预设自己的
	BackoffBase time.Duration // 查到的那一行的 backoff_base；0 用预设默认值
	BackoffMax  time.Duration // 查到的那一行的 backoff_max；0 用预设默认值
	Code        string        // 查到的错误码（例：TOS_VIOLATION），预设写进原因
	Marks       []string      // 这次尝试带着的重试标记（convert.Attempt.Marks），例：已经刷新过凭据
}

// Preset 是一个信号预设：按事实给出信号。
type Preset func(f Facts) convert.Signal

// Table 是加载好的错误表。
type Table struct {
	both   map[key]Row // 状态码 + 错误码
	code   map[string]Row
	status map[int]Row
}

type key struct {
	status int
	code   string
}

// Load 查表并编好。presets 是这个转换器许用的预设（名字 → 预设）。
func Load(rows []Row, presets map[string]Preset) (*Table, error) {
	t := &Table{both: map[key]Row{}, code: map[string]Row{}, status: map[int]Row{}}
	var errs []error
	for i, r := range rows {
		if r.Delete { // 删除标记只在分层合并时用；没删到东西的不进表
			continue
		}
		if _, ok := presets[r.Signal]; !ok {
			errs = append(errs, fmt.Errorf("errors[%d]：信号预设 %q 没登记或这个转换器不许用", i, r.Signal))
			continue
		}
		var dup bool
		if r.Cooldown < 0 || r.BackoffBase < 0 || r.BackoffMax < 0 {
			errs = append(errs, fmt.Errorf("errors[%d]：cooldown、backoff_base、backoff_max 不能是负数", i))
			continue
		}
		switch {
		case r.Status == 0 && r.Code == "":
			errs = append(errs, fmt.Errorf("errors[%d]：status、code 至少写一个", i))
			continue
		case r.Status != 0 && r.Code != "":
			_, dup = t.both[key{r.Status, r.Code}]
			t.both[key{r.Status, r.Code}] = r
		case r.Code != "":
			_, dup = t.code[r.Code]
			t.code[r.Code] = r
		default:
			_, dup = t.status[r.Status]
			t.status[r.Status] = r
		}
		if dup {
			errs = append(errs, fmt.Errorf("errors[%d]：status %d、code %q 这一组写了两次", i, r.Status, r.Code))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return t, nil
}

// Lookup 按固定优先级查，返回查到的行；查不到返回零值（Signal 是空串）。
func (t *Table) Lookup(status int, code string) Row {
	if s, ok := t.both[key{status, code}]; ok && code != "" {
		return s
	}
	if s, ok := t.code[code]; ok && code != "" {
		return s
	}
	return t.status[status]
}

// LookupCode 只查写了错误码的行（状态码 + 错误码，再只写错误码的）；code 为空或查不到返回零值。
// 转换器有几个候选错误码时，先逐个用它查，都查不到再用 Lookup(status, "") 查只写状态码的行。
func (t *Table) LookupCode(status int, code string) Row {
	if code == "" {
		return Row{}
	}
	if s, ok := t.both[key{status, code}]; ok {
		return s
	}
	return t.code[code]
}

// Signal 查表并用预设算出信号（行的 cooldown、错误码交给预设）。查不到时 ok 为 false（转换器用自己的默认，通常是 Return）。
func (t *Table) Signal(status int, code string, presets map[string]Preset, f Facts) (convert.Signal, bool) {
	r := t.Lookup(status, code)
	p, ok := presets[r.Signal]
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
		f.Code = code
	}
	s := p(f)
	if s.Reason == "" {
		s.Reason = r.Signal
	}
	return s, true
}
