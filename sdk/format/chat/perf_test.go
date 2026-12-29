package chat

import (
	"testing"

	"rosetta/sdk/convert"
	"rosetta/sdk/format/claude"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/testkit/perfcap"
)

// 分配次数闸门：chat 入口和 claude 入口（/v1/messages）同一份内容比。
// 每种合成形状（perfcap.Shapes：小请求、30 个工具、256 KB、1 MB）先用 claude 入口解码，再写成 chat 请求（encodeRequest），
// 两个入口各量一次 Inspect + Decode 的分配次数；回复量一段 200 个文字增量加一个工具调用的流。
// chat 的分配次数不许超过 claude 的 1.5 倍加 20 次（同一量级），也不许超过 chatLimits（11-26 量到的 × 1.2）；耗时只记日志。
func TestEntryAllocs(t *testing.T) {
	// 11-26 量到：small 20、tools 87、history256k 1715、1mb 7629；回复 1256。
	chatLimits := map[string]float64{"small": 24, "tools": 105, "history256k": 2058, "1mb": 9155, "reply": 1507}
	if perfcap.Race {
		t.Skip("-race 下分配次数不准")
	}
	for _, s := range perfcap.Shapes() {
		mid, err := claude.Client{}.Decode(&convert.Req{Body: s.Body})
		if err != nil {
			t.Fatal(err)
		}
		chatBody, _, err := Codec{}.encodeRequest(mid.Clone(), EncodeOptions{MaxToolName: 64, ReasoningPassback: ReasoningAlways})
		if err != nil {
			t.Fatal(err)
		}
		measure := func(e convert.Client[ir.Request, ir.Event], body []byte) func() {
			return func() {
				r := &convert.Req{Body: body}
				if _, err := e.Inspect(r); err != nil {
					t.Fatal(err)
				}
				if _, err := e.Decode(r); err != nil {
					t.Fatal(err)
				}
			}
		}
		cl, ch := measure(claude.Client{}, s.Body), measure(Client{}, chatBody)
		nc, nh := testing.AllocsPerRun(5, cl), testing.AllocsPerRun(5, ch)
		t.Logf("%s：解码 claude %.0f 次 %s 毫秒，chat %.0f 次 %s 毫秒（请求体 %d、%d 字节）", s.Name,
			nc, perfcap.Ms(perfcap.Best(5, cl)), nh, perfcap.Ms(perfcap.Best(5, ch)), len(s.Body), len(chatBody))
		if nh > chatLimits[s.Name] {
			t.Errorf("%s：chat 入口解码 %.0f 次分配，超过上限 %.0f", s.Name, nh, chatLimits[s.Name])
		}
		if nh > nc*1.5+20 {
			t.Errorf("%s：chat 入口解码 %.0f 次分配，claude 入口 %.0f 次，超过 1.5 倍加 20", s.Name, nh, nc)
		}
	}
	evs := replyEvents()
	write := func(e convert.Client[ir.Request, ir.Event]) func() {
		return func() {
			w := e.Writer(convert.Inspect{ClientStream: true, Reply: replyUsage})
			o := &discard{}
			_ = w.Write(o, evs)
			_ = w.Finish(o)
		}
	}
	cl, ch := write(claude.Client{}), write(Client{})
	nc, nh := testing.AllocsPerRun(5, cl), testing.AllocsPerRun(5, ch)
	t.Logf("回复：claude %.0f 次 %s 毫秒，chat %.0f 次 %s 毫秒", nc, perfcap.Ms(perfcap.Best(5, cl)), nh, perfcap.Ms(perfcap.Best(5, ch)))
	if nh > chatLimits["reply"] {
		t.Errorf("chat 入口写回复 %.0f 次分配，超过上限 %.0f", nh, chatLimits["reply"])
	}
	if nh > nc*1.5+20 {
		t.Errorf("chat 入口写回复 %.0f 次分配，claude 入口 %.0f 次，超过 1.5 倍加 20", nh, nc)
	}
}

// replyEvents 是一段回复：200 个文字增量、一个工具调用（3 个参数片段）、结束。
func replyEvents() []ir.Event {
	evs := []ir.Event{{Kind: ir.EvMessageStart, Message: &ir.MessageInfo{ID: "msg_1", Model: "m", Created: 1}},
		{Kind: ir.EvBlockStart, Block: &ir.Block{Kind: ir.KindText}}}
	for range 200 {
		evs = append(evs, ir.Event{Kind: ir.EvBlockDelta, Delta: ir.Delta{Text: "一段文字 "}})
	}
	evs = append(evs, ir.Event{Kind: ir.EvBlockStop},
		ir.Event{Kind: ir.EvBlockStart, Index: 1, Block: &ir.Block{Kind: ir.KindToolUse, ToolUse: &ir.ToolUse{ID: "t1", Name: "read"}}},
		ir.Event{Kind: ir.EvBlockDelta, Index: 1, Delta: ir.Delta{ArgsJSON: `{"path":`}},
		ir.Event{Kind: ir.EvBlockDelta, Index: 1, Delta: ir.Delta{ArgsJSON: `"/tmp/a"`}},
		ir.Event{Kind: ir.EvBlockDelta, Index: 1, Delta: ir.Delta{ArgsJSON: `}`}},
		ir.Event{Kind: ir.EvBlockStop, Index: 1},
		ir.Event{Kind: ir.EvMessageDelta, Stop: ir.StopToolUse, Usage: &ir.Usage{Input: 10, CacheRead: 90, Output: 20}},
		ir.Event{Kind: ir.EvMessageStop})
	return evs
}

// discard 丢掉写出的字节。
type discard struct{}

func (discard) Head(int, convert.Header) {}
func (discard) Write([]byte) error       { return nil }
