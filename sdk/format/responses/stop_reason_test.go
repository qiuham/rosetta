package responses_test

import (
	"bytes"
	"encoding/json"
	"io"
	"strconv"
	"strings"
	"testing"

	"rosetta/sdk/convert"
	"rosetta/sdk/format/claude"
	"rosetta/sdk/format/responses"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/sse"
)

// 从 sub2api apicompat/streaming_stop_reason_test.go 搬来的场景：
// Anthropic 流里 stop_reason 是 max_tokens 时，转成 Responses 流要收在 response.incomplete，原因 max_output_tokens；
// end_turn 收在 response.completed；refusal 收在 response.incomplete，原因 content_filter。

type captureOut struct {
	bytes.Buffer
}

func (*captureOut) Head(int, convert.Header) {}
func (o *captureOut) Write(p []byte) error   { _, err := o.Buffer.Write(p); return err }

func claudeStreamToResponses(t *testing.T, stream string) string {
	t.Helper()
	dec := claude.Codec{}.DecodeStream(&ir.Request{Model: "claude-opus-4-6"})
	rd := sse.NewReader(strings.NewReader(stream))
	out := &captureOut{}
	w := (responses.Client{}).Writer(convert.Inspect{ClientStream: true})
	for {
		ev, err := rd.Next()
		if err != nil {
			if err == io.EOF {
				break
			}
			t.Fatal(err)
		}
		evs, err := dec.Feed(ev)
		if err != nil {
			t.Fatal(err)
		}
		var irEvs []ir.Event
		for _, e := range evs {
			if e.Kind != ir.EvRaw {
				irEvs = append(irEvs, e)
			}
		}
		if err := w.Write(out, irEvs); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok := dec.Finish(); !ok {
		t.Fatal("Claude 流不完整")
	}
	if err := w.Finish(out); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func claudeStopStream(reason string) string {
	return "event: message_start\n" +
		`data: {"type":"message_start","message":{"id":"msg_test","model":"claude-opus-4-6","role":"assistant"}}` + "\n\n" +
		"event: content_block_start\n" +
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}` + "\n\n" +
		"event: content_block_delta\n" +
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"partial"}}` + "\n\n" +
		"event: content_block_stop\n" +
		`data: {"type":"content_block_stop","index":0}` + "\n\n" +
		"event: message_delta\n" +
		`data: {"type":"message_delta","delta":{"stop_reason":` + strconv.Quote(reason) + `},"usage":{"output_tokens":4096}}` + "\n\n" +
		"event: message_stop\n" +
		`data: {"type":"message_stop"}` + "\n\n"
}

type terminalEvent struct {
	typ     string
	status  string
	reason  string
	hasIncd bool
	output  []json.RawMessage
}

func readTerminal(t *testing.T, raw string) terminalEvent {
	t.Helper()
	rd := sse.NewReader(strings.NewReader(raw))
	var terminal terminalEvent
	found := false
	for {
		ev, err := rd.Next()
		if err != nil {
			if err == io.EOF {
				break
			}
			t.Fatal(err)
		}
		if ev.Name == "response.completed" || ev.Name == "response.incomplete" || ev.Name == "response.failed" {
			if found {
				t.Fatalf("出现两个结束事件：%s 和 %s", terminal.typ, ev.Name)
			}
			found = true
			var payload struct {
				Type     string `json:"type"`
				Response struct {
					Status            string `json:"status"`
					IncompleteDetails *struct {
						Reason string `json:"reason"`
					} `json:"incomplete_details"`
					Output []json.RawMessage `json:"output"`
				} `json:"response"`
			}
			if err := json.Unmarshal(ev.Data.Bytes(), &payload); err != nil {
				t.Fatalf("结束事件不是 JSON：%v", err)
			}
			if payload.Type != ev.Name {
				t.Fatalf("事件名 %q 和 JSON type %q 不同", ev.Name, payload.Type)
			}
			terminal.typ = ev.Name
			terminal.status = payload.Response.Status
			terminal.output = payload.Response.Output
			if payload.Response.IncompleteDetails != nil {
				terminal.hasIncd = true
				terminal.reason = payload.Response.IncompleteDetails.Reason
			}
		}
	}
	if !found {
		t.Fatalf("没有结束事件：%s", raw)
	}
	return terminal
}

func TestClaudeStopReasonToResponses(t *testing.T) {
	for _, c := range []struct {
		reason, event, status, incd string
	}{
		{"max_tokens", "response.incomplete", "incomplete", "max_output_tokens"},
		{"end_turn", "response.completed", "completed", ""},
		{"refusal", "response.incomplete", "incomplete", "content_filter"},
	} {
		t.Run(c.reason, func(t *testing.T) {
			term := readTerminal(t, claudeStreamToResponses(t, claudeStopStream(c.reason)))
			if term.typ != c.event || term.status != c.status || term.reason != c.incd {
				t.Fatalf("结束事件：%+v，要 %s %s %s", term, c.event, c.status, c.incd)
			}
			if c.incd != "" && !term.hasIncd {
				t.Fatal("缺少 incomplete_details")
			}
			if c.incd == "" && term.hasIncd {
				t.Fatal("不该有 incomplete_details")
			}
			if len(term.output) == 0 {
				t.Fatal("结束事件的 response.output 没有带已写出的内容")
			}
		})
	}
}
