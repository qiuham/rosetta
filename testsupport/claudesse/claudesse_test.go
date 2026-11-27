package claudesse

import (
	"strings"
	"testing"
)

// good 是一条合法的流：思考、文字、工具调用。
var good = []string{
	`message_start|{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"m","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":3,"output_tokens":0}}}`,
	`ping|{"type":"ping"}`,
	`content_block_start|{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`,
	`content_block_delta|{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"想"}}`,
	`content_block_delta|{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig"}}`,
	`content_block_stop|{"type":"content_block_stop","index":0}`,
	`content_block_start|{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`,
	`content_block_delta|{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"好"}}`,
	`content_block_stop|{"type":"content_block_stop","index":1}`,
	`content_block_start|{"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"t1","name":"Read","input":{}}}`,
	`content_block_delta|{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"a\":"}}`,
	`content_block_delta|{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"1}"}}`,
	`content_block_stop|{"type":"content_block_stop","index":2}`,
	`message_delta|{"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"output_tokens":5}}`,
	`message_stop|{"type":"message_stop"}`,
}

func sse(lines []string) []byte {
	var b strings.Builder
	for _, l := range lines {
		name, data, _ := strings.Cut(l, "|")
		b.WriteString("event: " + name + "\ndata: " + data + "\n\n")
	}
	return []byte(b.String())
}

func check(lines []string) (*Message, error) {
	evs, err := Parse(sse(lines))
	if err != nil {
		return nil, err
	}
	return Validate(evs)
}

func TestGood(t *testing.T) {
	m, err := check(good)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Content) != 3 || *m.Content[0].Thinking != "想" || m.Content[0].Signature != "sig" ||
		m.Content[1].Text != "好" || string(m.Content[2].Input) != `{"a":1}` || m.StopReason != "tool_use" || m.Pings != 1 {
		t.Fatalf("%+v", m)
	}
}

// 每个坏例子把 good 的第 i 行换掉（with 为空表示删掉这行），都必须报错。
func TestBad(t *testing.T) {
	cases := []struct {
		name string
		i    int
		with string
	}{
		{"没有 message_start", 0, ""},
		{"事件名和 type 不同", 1, `ping|{"type":"pong"}`},
		{"块序号跳了", 6, `content_block_start|{"type":"content_block_start","index":2,"content_block":{"type":"text","text":""}}`},
		{"上一块没结束", 5, ""},
		{"增量种类和块不配", 7, `content_block_delta|{"type":"content_block_delta","index":1,"delta":{"type":"thinking_delta","thinking":"x"}}`},
		{"思考块没签名", 4, ""},
		{"工具参数不是 JSON", 11, `content_block_delta|{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"1"}}`},
		{"停止原因和工具块不配", 13, `message_delta|{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":5}}`},
		{"多出来的字段", 8, `content_block_stop|{"type":"content_block_stop","index":1,"x":1}`},
		{"没有 message_stop", 14, ""},
		{"不认识的块", 6, `content_block_start|{"type":"content_block_start","index":1,"content_block":{"type":"server_tool_use","id":"a","name":"b","input":{}}}`},
		{"用量不是整数", 13, `message_delta|{"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"output_tokens":1.5}}`},
	}
	for _, c := range cases {
		lines := append([]string(nil), good[:c.i]...)
		if c.with != "" {
			lines = append(lines, c.with)
		}
		lines = append(lines, good[c.i+1:]...)
		if _, err := check(lines); err == nil {
			t.Errorf("%s：应该报错", c.name)
		}
	}
	if _, err := check(append(append([]string(nil), good...), `ping|{"type":"ping"}`)); err == nil {
		t.Error("message_stop 之后还有事件：应该报错")
	}
	if _, err := Parse([]byte("event: ping\ndata: {}\nid: 1\n\n")); err == nil {
		t.Error("事件多一行：应该报错")
	}
}

func TestErrorEvent(t *testing.T) {
	lines := append(append([]string(nil), good[:7]...), `error|{"type":"error","error":{"type":"overloaded_error","message":"忙"}}`)
	m, err := check(lines)
	if err != nil || m.Err["type"] != "overloaded_error" {
		t.Fatalf("%v %+v", err, m)
	}
}
