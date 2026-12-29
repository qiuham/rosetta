package antigravity

import (
	"fmt"
	"testing"

	"rosetta/sdk/convert"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/testkit"
)

// token 计量（合成样本，usageMetadata 的形状照真实样本 agy/1.5.16 p-unset/tool/024）：每个事件都带累计的 usageMetadata，
// 取最后一个；promptTokenCount 含缓存，cachedContentTokenCount 是缓存读取，输出 = candidatesTokenCount + thoughtsTokenCount。
// 只在见过 finishReason（流完整）时交，中途断开不交。

func agChunk(text, finish, usage string) string {
	s := `{"response":{"candidates":[{"content":{"role":"model","parts":[{"text":"` + text + `"}]}`
	if finish != "" {
		s += `,"finishReason":"` + finish + `"`
	}
	s += `}]`
	if usage != "" {
		s += `,"usageMetadata":` + usage
	}
	return "data: " + s + `,"responseId":"r1"}}` + "\n\n"
}

func TestTokenMeters(t *testing.T) {
	early := `{"promptTokenCount":9984,"candidatesTokenCount":4,"totalTokenCount":10033,"cachedContentTokenCount":7727,"thoughtsTokenCount":45}`
	last := `{"promptTokenCount":9984,"candidatesTokenCount":9,"totalTokenCount":10038,"cachedContentTokenCount":7727,"thoughtsTokenCount":45}`
	noCache := `{"promptTokenCount":151,"candidatesTokenCount":6,"totalTokenCount":157}`
	cases := []struct {
		name, body, want string // want 空串：一个 token 计量都没有
	}{
		{"流式，带缓存和思考", agChunk("好", "", early) + agChunk("的", "STOP", last),
			fmt.Sprint((&ir.Usage{Input: 2257, CacheRead: 7727, Output: 54}).AppendMeters(nil))},
		{"流式，没有缓存", agChunk("好", "STOP", noCache), fmt.Sprint((&ir.Usage{Input: 151, Output: 6}).AppendMeters(nil))},
		{"中途断开", agChunk("好", "", early), ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			o := Defaults()
			rd := &reader{dec: decodeStream(&ir.Request{}), o: &o}
			ms, _ := testkit.ReadReply[ir.Event](rd, 200, convert.Header{{Name: "Content-Type", Value: "text/event-stream"}}, []byte(c.body))
			got := ""
			if len(ms) > 0 {
				got = fmt.Sprint(ms)
			}
			if got != c.want {
				t.Fatalf("token 计量：\n得到 %s\n要   %s", got, c.want)
			}
		})
	}
}
