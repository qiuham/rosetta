package responses

import "rosetta/sdk/llm/ir"

// effort 按通用 Responses 协议换算思考参数。第二个返回值为假表示不写 reasoning。
//
//	没写思考（Mode、Effort 都空） → 不写
//	Mode 空、有 Effort（Claude output_config.effort）→ 按 adaptive 档位处理
//	off                          → 不写，记丢弃（兼容接口不一定收 none，同 Chat 转换）
//	budget -1                    → 不写，记丢弃
//	budget <= 0                  → 不写，记丢弃
//	budget n > 0                 → n < 2048 low，n < 16384 medium，其余 high；记改写
//	adaptive 空档位               → high（Claude adaptive 默认），记改写
//	adaptive 标准档位              → 原样写（minimal、low、medium、high、xhigh）
//	adaptive max、其它未知档位      → high，记改写（不把来源字符串当通用协议值发上游）
//	未知思考模式                   → 不写，记丢弃
func (e *Encoder) effortOf() (string, bool) {
	t := e.Req.Thinking
	switch t.Mode {
	case "":
		if t.Effort == "" {
			return "", false
		}
		return e.adaptiveEffort(t.Effort), true
	case ir.ThinkOff:
		e.Drop("thinking.mode", "delete", "thinking.mode", "responses 兼容接口不一定收 effort: none，不写 reasoning")
		return "", false
	case ir.ThinkBudget:
		return e.budgetEffort(t.Budget)
	case ir.ThinkAdaptive:
		return e.adaptiveEffort(t.Effort), true
	}
	e.Drop("thinking.mode", "delete", "thinking.mode", "不认识的思考模式 "+string(t.Mode)+"，不写 reasoning")
	return "", false
}

func (e *Encoder) budgetEffort(n int) (string, bool) {
	switch {
	case n == -1:
		e.Drop("thinking.budget", "delete", "thinking.budget", "responses 格式没有“上游自己定”，不写 reasoning.effort")
		return "", false
	case n <= 0:
		e.Drop("thinking.budget", "delete", "thinking.budget", "预算 "+itoa(n)+" 不是正数，不写 reasoning.effort")
		return "", false
	}
	eff := "high"
	switch {
	case n < 2048:
		eff = "low"
	case n < 16384:
		eff = "medium"
	}
	e.Drop("thinking.budget", "rewrite", "thinking.budget", "responses 格式只有档位，预算 "+itoa(n)+" 换成 "+eff)
	return eff, true
}

func (e *Encoder) adaptiveEffort(eff ir.Effort) string {
	switch eff {
	case "":
		e.Drop("thinking.effort", "rewrite", "thinking.effort", "adaptive 没写档位，按 Claude 默认 high 写")
		return "high"
	case "minimal", "low", "medium", "high", "xhigh":
		return string(eff)
	case "max":
		e.Drop("thinking.effort", "rewrite", "thinking.effort", "通用 responses 不保证收 max，换成 high")
		return "high"
	}
	e.Drop("thinking.effort", "rewrite", "thinking.effort", "不认识的档位 "+string(eff)+"，换成 high")
	return "high"
}
