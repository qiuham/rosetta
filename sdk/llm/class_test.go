package llm

import "testing"

func TestClassify(t *testing.T) {
	for want, v := range map[string]View{
		ClassQuotaProbe: {MaxTokens: 1, Messages: 1, OnlyText: "quota"},
		ClassTitle:      {HasSystem: true, TitleSchema: true, Messages: 1},
		ClassSummary:    {HasSystem: true, Messages: 3},
		ClassFollowup:   {HasSystem: true, HasThinking: true, LastUserText: "[SUGGESTION MODE: x]"},
		ClassSubagent:   {HasSystem: true, HasThinking: true, Subagent: true},
		ClassMain:       {HasSystem: true, HasThinking: true, Messages: 1, LastUserText: "hi"},
	} {
		if got := Classify(v); got != want {
			t.Errorf("%+v → %s，要 %s", v, got, want)
		}
	}
	// 有系统提示的 max_tokens 1 不是额度探测
	if got := Classify(View{HasSystem: true, HasThinking: true, MaxTokens: 1, Messages: 1, OnlyText: "quota"}); got != ClassMain {
		t.Errorf("有系统提示：%s", got)
	}
}
