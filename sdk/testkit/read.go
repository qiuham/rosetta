package testkit

import (
	"bytes"

	"rosetta/sdk/convert"
)

// ReadReply 照核心的做法读一段上游回复（不起服务）：ReadHead → 按 Head.Framer 切（nil 时整个报文体一个事件）→
// 每个事件 Feed（Step 复用，同核心）→ Finish。返回合好的 PerRequest 计量（Add 的累加，别的按名字替换，同核心）
// 和回复完整没有。给转换器测“从回复里读出的数”用，例：token 用量。
func ReadReply[E any](rd convert.UpstreamReader[E], status int, h convert.Header, body []byte) ([]convert.Meter, bool) {
	head := rd.ReadHead(status, h)
	framer := head.Framer
	if framer == nil {
		framer = convert.WholeBody
	}
	var acc []convert.Meter
	var step convert.Step[E]
	take := func() {
		for _, m := range step.Meter {
			if m.Scope == convert.PerRequest {
				acc = merge(acc, m)
			}
		}
		step = convert.Step[E]{Events: step.Events[:0], Raw: step.Raw[:0], Meter: step.Meter[:0]}
	}
	fr := framer(bytes.NewReader(body))
	for {
		ev, err := fr.Next()
		if err != nil { // io.EOF：读完了；别的错：当作断了，接着调 Finish
			break
		}
		rd.Feed(ev, &step)
		done := step.Done
		take()
		if done {
			break
		}
	}
	complete := rd.Finish(&step)
	take()
	return acc, complete
}

func merge(acc []convert.Meter, m convert.Meter) []convert.Meter {
	for i := range acc {
		if acc[i].Name == m.Name {
			if m.Add {
				acc[i].Value += m.Value
			} else {
				acc[i].Value = m.Value
			}
			return acc
		}
	}
	return append(acc, m)
}
