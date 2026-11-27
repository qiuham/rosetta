package antigravity_test

import (
	"os"
	"strings"
	"testing"

	"rosetta/conv/antigravity"
	"rosetta/sdk/llm"
)

// TestPlanAntigravity：loadCodeAssist 的回复（查点数时顺路读）按默认套餐名表认成显示名：paidTier 有 id 用它，否则 currentTier；
// paidTier 写成字符串也认；表里没有的用回复里的 name；选项能改名；认不出时不交。样本回复（有私有样本时）认成 Ultra。
func TestPlanAntigravity(t *testing.T) {
	cases := map[string]string{
		`{"currentTier":{"id":"free-tier","name":"Antigravity"},"paidTier":{"id":"g1-ultra-tier","name":"Google AI Ultra"}}`: "Ultra",
		`{"currentTier":{"id":"free-tier"},"paidTier":{"id":"g1-pro-tier","name":"Google AI Pro"}}`:                          "Pro",
		`{"paidTier":{"id":"g1-ultra-lite-tier"}}`:                                                                           "Ultra Lite",
		`{"currentTier":{"id":"free-tier","name":"Antigravity"}}`:                                                            "Free",
		`{"currentTier":{"id":"free-tier"},"paidTier":{"name":"x"}}`:                                                         "Free",
		`{"currentTier":{"id":"free-tier"},"paidTier":"g1-pro-tier"}`:                                                        "Pro",
		`{"paidTier":{"id":"g1-max-tier","name":"Google AI Max"}}`:                                                           "Google AI Max",
		`{"paidTier":{"id":"g1-max-tier"}}`:                                                                                  "g1-max-tier",
	}
	for body, want := range cases {
		if got := antigravity.PlanName(defaults().Plans, []byte(body)); got != want {
			t.Errorf("%s：%q，要 %q", body, got, want)
		}
	}
	if got := antigravity.PlanName(defaults().Plans, []byte(`{"cloudaicompanionProject":"p"}`)); got != "" {
		t.Errorf("认不出时为空：%q", got)
	}
	o := antigravity.Defaults()
	o.Plans["g1-ultra-tier"] = "Ultra 20x"
	if got := antigravity.PlanName(o.Plans, []byte(`{"paidTier":{"id":"g1-ultra-tier"}}`)); got != "Ultra 20x" {
		t.Errorf("选项改名：%q", got)
	}
	if d := antigravity.Defaults(); d.Plans["g1-ultra-tier"] != "Ultra" {
		t.Error("改一份选项不能改到默认值")
	}
	// 经转换器、核心发一次查点数：回复里的套餐交成计量（要样本的请求头，没有私有样本时跳过这一段）
	names := loadSamples(t)
	off := offWire(t, names[0])
	_, res, err := sendLoad(t, off, &o, jsonReply(`{"paidTier":{"id":"g1-ultra-tier"}}`))
	if got, ok := llm.PlanOf(res.Meter); err != nil || !ok || got != "Ultra 20x" {
		t.Errorf("查点数的计量：%q %v %v", got, ok, err)
	}
	for _, name := range names {
		resp, err := os.ReadFile(agyDir(name + ".resp.body"))
		if err != nil || !strings.Contains(string(resp), "g1-ultra-tier") {
			continue
		}
		if got := antigravity.PlanName(defaults().Plans, resp); got != "Ultra" {
			t.Errorf("%s：样本回复认成 %q", name, got)
		}
	}
}
