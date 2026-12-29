package llm

import (
	"strings"
	"testing"
	"time"

	"rosetta/sdk/convert"
	"rosetta/sdk/errtab"
)

// 6.3 的例子：先找精确项，没有再找最长的 * 前缀项。
func TestMapModel(t *testing.T) {
	c := Common{ModelMap: map[string]string{"claude-*": "a", "claude-opus-*": "b", "claude-opus-5": "c"}}
	for in, want := range map[string]string{"claude-opus-5": "c", "claude-opus-4": "b", "claude-haiku": "a", "gpt-5": "gpt-5"} {
		if got := c.MapModel(in); got != want {
			t.Errorf("%s → %s，要 %s", in, got, want)
		}
	}
}

var all = Presets(PresetUsageLimit, PresetUsageWindow, PresetRetryAfter, PresetRetryOther, PresetCredentialInvalid,
	PresetStripThinking, PresetReturn)

// 6.3 错误表加载时拒绝：两个键都空、同一组键重复、预设名没登记、预设本转换器不许用。
func TestErrorsRejected(t *testing.T) {
	cases := map[string][]errtab.Row{
		"至少写一个":    {{Signal: "return"}},
		"写了两次":     {{Status: 429, Code: "x", Signal: "return"}, {Status: 429, Code: "x", Signal: "usage_limit"}},
		"没登记":      {{Status: 400, Signal: "explode"}},
		"这个转换器不许用": {{Status: 401, Signal: PresetCredentialInvalid}},
	}
	for want, rows := range cases {
		c := Common{Errors: rows}
		presets := all
		if want == "这个转换器不许用" {
			presets = Presets(PresetReturn)
		}
		if err := c.Validate(presets); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s：得 %v", want, err)
		}
	}
}

// 6.3 的错误表例子：优先级固定，和行的先后无关；结果是预设算出的信号。
func TestErrorsLookup(t *testing.T) {
	c := Common{Errors: []errtab.Row{
		{Code: "context_length_exceeded", Signal: PresetReturn},
		{Status: 401, Signal: PresetCredentialInvalid},
		{Status: 400, Code: "invalid_encrypted_content", Signal: PresetStripThinking},
		{Status: 429, Code: "rate_limit_exceeded", Signal: PresetRetryAfter},
		{Status: 429, Code: "usage_limit_reached", Signal: PresetUsageLimit},
	}}
	if err := c.Validate(all); err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1763600000, 0)
	for _, x := range []struct {
		status int
		codes  []string
		want   string
	}{
		{429, []string{"usage_limit_reached"}, PresetUsageLimit},
		{429, []string{"", "rate_limit_exceeded"}, PresetRetryAfter}, // 第一个候选空，用第二个
		{401, []string{"context_length_exceeded"}, PresetReturn},     // 只写错误码的比只写状态码的先
		{401, []string{"whatever"}, PresetCredentialInvalid},
		{400, []string{"invalid_encrypted_content"}, PresetStripThinking},
		{500, []string{"boom"}, ""},
	} {
		if got := c.Lookup(x.status, x.codes...).Signal; got != x.want {
			t.Errorf("%d %v → %q，要 %q", x.status, x.codes, got, x.want)
		}
	}
	s, ok := c.Signal(errtab.Row{Signal: PresetUsageLimit}, errtab.Facts{Now: now})
	if !ok || s.Then != convert.RetryOther || !s.EjectUntil.Equal(now.Add(time.Hour)) || s.Reason != PresetUsageLimit {
		t.Errorf("usage_limit 读不到重置时刻摘除 1 小时：%+v", s)
	}
	s, _ = c.Signal(errtab.Row{Signal: PresetUsageWindow}, errtab.Facts{Now: now, ResetAt: now.Add(10 * time.Second)})
	if !s.EjectUntil.Equal(now.Add(time.Minute)) {
		t.Errorf("usage_window 至少 1 分钟：%+v", s)
	}
	s, _ = c.Signal(errtab.Row{Signal: PresetStripThinking}, errtab.Facts{Now: now})
	if s.Then != convert.RetrySame || s.Times != 1 || len(s.Marks) != 1 || s.Marks[0] != MarkStripThinking {
		t.Errorf("strip_thinking：%+v", s)
	}
}

// 6.2 的 params 例子。
func TestParams(t *testing.T) {
	allowed := []Param{ParamMaxTokens, ParamTemperature}
	for y, want := range map[string]string{"max_tokens0": "max_tokens 最小是 1", "foo": "参数 foo 不在可选清单里", "half": "要是整数"} {
		c := Common{}
		switch y {
		case "max_tokens0":
			c.Params = map[string]float64{"max_tokens": 0}
		case "foo":
			c.Params = map[string]float64{"foo": 1}
		case "half":
			c.Params = map[string]float64{"max_tokens": 1.5}
		}
		if err := c.ValidateParams(allowed); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s：得 %v", y, err)
		}
	}
	c := Common{Params: map[string]float64{"max_tokens": 32000, "temperature": 0.5}}
	if err := c.ValidateParams(allowed); err != nil {
		t.Error(err)
	}
}

func TestSystemPromptValidate(t *testing.T) {
	for _, m := range []Match{{}, {Exact: "a", Prefix: "b"}, {Unit: "word", Prefix: "x"}} {
		c := Common{SystemPrompt: SystemPrompt{Remove: []Match{m}}}
		if err := c.Validate(nil); err == nil {
			t.Errorf("%+v 应该拒绝", m)
		}
	}
	if err := (&Common{ModelMap: map[string]string{"a*b": "c"}}).Validate(nil); err == nil {
		t.Error("model_map 的 * 只能在最后")
	}
}

// 每个信号预设都有中文名（网页出错处理表的“怎么处理”），一键加的行用的预设都在。
func TestPresetTitles(t *testing.T) {
	named := map[string]bool{}
	for _, p := range presetTitles {
		named[p.name] = true
	}
	for n := range allPresets {
		if !named[n] {
			t.Errorf("预设 %s 没有中文名", n)
		}
	}
	for _, q := range quickRows {
		if allPresets[q.row.Signal] == nil {
			t.Errorf("一键加的行 %s 用了没有的预设 %s", q.title, q.row.Signal)
		}
	}
	c := Common{}
	if err := c.Validate(Presets(PresetRetryOther, PresetReturn)); err != nil {
		t.Fatal(err)
	}
	s := map[string]any{"properties": map[string]any{"errors": map[string]any{"items": map[string]any{"properties": map[string]any{"signal": map[string]any{}}}}}}
	c.SchemaErrors(s)
	errs := s["properties"].(map[string]any)["errors"].(map[string]any)
	sig := errs["items"].(map[string]any)["properties"].(map[string]any)["signal"].(map[string]any)
	if e := sig["enum"].([]any); len(e) != 2 || e[0] != PresetRetryOther || sig["x-enum-titles"].([]any)[0] != "切换账号" {
		t.Errorf("enum：%v", sig)
	}
	if q := errs["x-presets"].([]any); len(q) != 2 { // 限流用 cooldown，这里不许用：只剩过载、不可用
		t.Errorf("x-presets：%v", q)
	}
}
