package ir

import "rosetta/sdk/convert"

// token 用量的计量名（暂定）。上游转换器从回复的用量读出 Usage（各家换算成同一口径，见 Usage），
// 再按这 4 个名字交给核心（convert.Meter，PerRequest、替换）；核心只转交，业务包按名字写进请求记录。
// 例：Claude 回 input_tokens 2、cache_read_input_tokens 30729、cache_creation_input_tokens 12320、output_tokens 82
// → {tokens.input 2}、{tokens.cache_read 30729}、{tokens.cache_write 12320}、{tokens.output 82}。
// 回复里没有用量（中途断开、没见过结束事件）时一个都不交，业务包记空。
const (
	MeterInput      = "tokens.input"       // 未缓存的输入
	MeterCacheRead  = "tokens.cache_read"  // 缓存读取
	MeterCacheWrite = "tokens.cache_write" // 缓存写入
	MeterOutput     = "tokens.output"      // 输出（含推理）
)

// UsageMeters 在 ms 后面接上这批事件里最后一个用量的 4 个计量；没有用量时原样返回。
// 转换器在读者交出事件时调（例：Claude 的 message_delta、Codex 的 response.completed 换成的 message_delta），
// 用量是顺路解析出来的，不再读一遍回复。ms 一般是 convert.Step.Meter（核心复用），有空间时不分配。
func UsageMeters(ms []convert.Meter, evs []Event) []convert.Meter {
	var u *Usage
	for i := range evs {
		if evs[i].Usage != nil {
			u = evs[i].Usage
		}
	}
	if u == nil {
		return ms
	}
	return u.AppendMeters(ms)
}

// AppendMeters 在 ms 后面接上 u 的 4 个计量（PerRequest、替换：同一个请求换节点再试时，后一次的盖前一次的）。
func (u *Usage) AppendMeters(ms []convert.Meter) []convert.Meter {
	return append(ms,
		convert.Meter{Name: MeterInput, Value: int64(u.Input), Scope: convert.PerRequest},
		convert.Meter{Name: MeterCacheRead, Value: int64(u.CacheRead), Scope: convert.PerRequest},
		convert.Meter{Name: MeterCacheWrite, Value: int64(u.CacheWrite), Scope: convert.PerRequest},
		convert.Meter{Name: MeterOutput, Value: int64(u.Output), Scope: convert.PerRequest})
}
