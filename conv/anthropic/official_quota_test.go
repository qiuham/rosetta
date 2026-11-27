package anthropic_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"rosetta/core"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/testkit"
)

// TestOfficialQuotaProbe：应用层自己造的额度探测（中间格式，类别 quota_probe，app/probe.go 手动探测的样子）经转换器、核心
// （core.Server.Send）发出，和官方的额度探测 tui-unset/two-turn/009 按结构比，允许清单外 0 差异；模型换成 quota_model。
// 带的客户端头三种：没有（管理接口发的就是这种：照交互式 Claude Code 装）、OAuth 登录的交互式（tui-local 第 1 轮主请求的头）、
// key 登录的交互式（tui-local-key 的）。
func TestOfficialQuotaProbe(t *testing.T) {
	off := loadReq(t, "009-v1_messages", "tui-unset", "two-turn")
	oauth, _ := loadLocal(t, "tui-local", "turn1/L003-local_v1_messages")
	key, _ := loadLocal(t, "tui-local-key", "turn1/L002-local_v1_messages")
	mid := &ir.Request{MaxTokens: 1, // 同 app 的 quotaProbe：不写模型（转换器用 quota_model）
		Messages: []ir.Message{{Role: ir.RoleUser, Blocks: []ir.Block{{Kind: ir.KindText, Text: ir.S("quota")}}}}}
	r := tuiRules(t)
	for _, c := range []struct {
		name string
		h    http.Header
	}{{"oauth", oauth}, {"key", key}, {"none", nil}} {
		now := time.Date(2026, 11, 24, 8, 36, 42, 0, time.UTC)
		run := runner(&now, nil)
		run.Cred = core.Header{{Name: "Authorization", Value: off.wire.Header.Get("Authorization")}}
		run.Reply = off.reply
		w, res, err := run.Side(t, core.Side[ir.Request, ir.Event]{Mid: mid, Class: llm.ClassQuotaProbe, StickyKey: "s1",
			Caller: core.Caller{Name: "testkit"}, Header: core.HeaderOf(c.h)})
		run.Close()
		if err != nil || res.Status != http.StatusOK {
			t.Fatalf("%s：Send %d %v", c.name, res.Status, err)
		}
		for _, d := range testkit.Compare(tuiSkeleton(t, off.wire), tuiSkeleton(t, w), r) {
			if d.Kind != "允许清单这一行没用上" {
				t.Errorf("%s：%s", c.name, d)
			}
		}
		if !strings.Contains(string(w.Body), `"model":"claude-haiku-4-5-20251001"`) {
			t.Errorf("%s：模型要是 quota_model：%s", c.name, w.Body)
		}
	}
}
