package codex_test

import (
	"testing"

	"rosetta/conv/codex"
	"rosetta/sdk/convert"
	"rosetta/sdk/llm/ir"
)

func TestWSMaxMessageLimit(t *testing.T) {
	_, rd, err := codex.Converter{}.Build(convert.MidInput[ir.Request](nil, unitReq()), unitAttempt(official))
	if err != nil {
		t.Fatal(err)
	}
	head := rd.ReadHead(101, convert.Header{{Name: "x-codex-websocket-max-message-bytes", Value: "123"}})
	if head.MaxMessage != 123 {
		t.Fatalf("MaxMessage=%d，要 123", head.MaxMessage)
	}
	type hook interface{ WSTooLarge(*convert.Step[ir.Event]) }
	h, ok := rd.(hook)
	if !ok {
		t.Fatal("wsReader 没实现 WSTooLarge")
	}
	var st convert.Step[ir.Event]
	h.WSTooLarge(&st)
	if st.Failure == nil || st.Signal.Then != convert.RetrySame || st.Signal.Times != 1 ||
		len(st.Signal.Marks) != 1 || st.Signal.Marks[0] != codex.MarkWSFallback {
		t.Fatalf("超限回退信号：%+v %+v", st.Failure, st.Signal)
	}
}
