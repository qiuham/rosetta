package llm_test

import (
	"slices"
	"testing"

	"rosetta/sdk/convert"
	"rosetta/sdk/llm"
)

// 卡、用卡结果写成计量再认回来一样；别的计量不干扰；没写 cards 时算没说卡；0 张也算说了。
func TestCreditsMeters(t *testing.T) {
	cards := []llm.Card{{ID: "g.2", Left: 2, ExpiresAt: 1796256000}, {ID: "cr_a", Left: 1}}
	ms := []convert.Meter{{Name: "input_tokens", Value: 9}}
	ms = llm.AppendCards(ms, cards)
	ms = llm.AppendUseResult(ms, llm.UseCooldown)
	got, said := llm.Cards(ms)
	if !said || !slices.Equal(got, cards) {
		t.Fatalf("卡：%v %+v", said, got)
	}
	if r := llm.UseResult(ms); r != llm.UseCooldown {
		t.Fatalf("结果：%q", r)
	}
	if _, said := llm.Cards([]convert.Meter{{Name: "input_tokens"}}); said {
		t.Fatal("没写 cards 时算没说卡")
	}
	if c, said := llm.Cards(llm.AppendCards(nil, nil)); !said || len(c) != 0 {
		t.Fatal("0 张也算说了")
	}
	if r := llm.UseResult(llm.AppendUseResult(nil, "weird")); r != llm.UseUnavailable {
		t.Fatalf("认不出的结果：%q", r)
	}
	if len(llm.UseResults) != 6 {
		t.Fatal("6 种结果")
	}
}
