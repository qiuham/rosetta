package codex

import (
	"strconv"

	"rosetta/sdk/llm/ir"
)

// codexEfforts 是推断 Codex 收的档位（max 没有，换成 xhigh）。没核实。
var codexEfforts = map[ir.Effort]bool{
	"minimal": true, "low": true, "medium": true, "high": true, "xhigh": true,
}

// codexEffort 是 Codex 订阅 profile 的思考档位换算（原通用 responses.Encoder.Effort 搬来）。
// 第二个返回值为假表示不写 reasoning。
//
//	没写          → medium（照 CPA 的默认值）
//	off           → none（推断 Codex 收，没核实）
//	budget n > 0  → n < 2048 low，n < 16384 medium，其余 high；进丢弃清单（rewrite）
//	budget -1     → 不写；进丢弃清单
//	budget <= 0   → none
//	adaptive + 档位 → 原样；max 换成 xhigh，不认识的换成 medium，都进丢弃清单
//	adaptive 没档位 → high（Claude 的 adaptive 默认档位是 high）
//	未知模式        → medium，进丢弃清单
func (e *encoder) codexEffort() (string, bool) {
	t := e.Req.Thinking
	switch t.Mode {
	case "":
		return "medium", true
	case ir.ThinkOff:
		return "none", true
	case ir.ThinkBudget:
		return e.codexBudgetEffort(t.Budget)
	case ir.ThinkAdaptive:
		return e.codexAdaptiveEffort(t.Effort), true
	}
	e.Drop("thinking.mode", "rewrite", "thinking.mode", "不认识的思考模式 "+string(t.Mode)+"，按 medium 发")
	return "medium", true
}

func (e *encoder) codexBudgetEffort(n int) (string, bool) {
	switch {
	case n == -1:
		e.Drop("thinking.budget", "delete", "thinking.budget", "responses 格式没有“上游自己定”，不写 reasoning.effort")
		return "", false
	case n <= 0:
		return "none", true
	}
	eff := "high"
	switch {
	case n < 2048:
		eff = "low"
	case n < 16384:
		eff = "medium"
	}
	e.Drop("thinking.budget", "rewrite", "thinking.budget", "responses 格式只有档位，预算 "+strconv.Itoa(n)+" 换成 "+eff)
	return eff, true
}

func (e *encoder) codexAdaptiveEffort(eff ir.Effort) string {
	switch {
	case eff == "":
		return "high"
	case codexEfforts[eff]:
		return string(eff)
	case eff == "max":
		e.Drop("thinking.effort", "rewrite", "thinking.effort", "responses 格式没有 max，换成 xhigh")
		return "xhigh"
	}
	e.Drop("thinking.effort", "rewrite", "thinking.effort", "不认识的档位 "+string(eff)+"，换成 medium")
	return "medium"
}

// dropUnsent 记下中间格式里有、但 Codex 请求体不写的采样参数（原 responses.Encoder.DropUnsent 搬来）。
// sub2api 发 Codex 订阅号前删掉 max_output_tokens、temperature、top_p、stop_sequences
// （openai_codex_transform.go 的 openAICodexOAuthUnsupportedFields），推断后端不收。
func (e *encoder) dropUnsent() {
	const why = "Codex 订阅后端不收这个参数（照 sub2api）"
	if e.Req.MaxTokens > 0 {
		e.DropRoutine("max_tokens", "delete", "max_tokens", why)
	}
	if e.Req.Sampling.Temperature != nil {
		e.DropRoutine("sampling.temperature", "delete", "temperature", why)
	}
	if e.Req.Sampling.TopP != nil {
		e.DropRoutine("sampling.top_p", "delete", "top_p", why)
	}
	if len(e.Req.Sampling.Stop) > 0 {
		e.DropRoutine("sampling.stop", "delete", "stop", why)
	}
}
