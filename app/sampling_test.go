package app_test

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"testing"
	"time"

	"rosetta/testsupport/fakecodex"
)

var samplingV4Re = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func samplingIDOf(t *testing.T, body []byte) string {
	t.Helper()
	cm := clientMetadataOf(t, body)
	if _, ok := cm["sampling_request_id"]; ok {
		t.Fatalf("client_metadata 顶层不该有 sampling_request_id：%v", cm)
	}
	raw, _ := cm["x-codex-turn-metadata"].(string)
	var tm map[string]any
	if err := json.Unmarshal([]byte(raw), &tm); err != nil {
		t.Fatalf("x-codex-turn-metadata 不是 JSON：%v", err)
	}
	id, _ := tm["sampling_request_id"].(string)
	if !samplingV4Re.MatchString(id) {
		t.Fatalf("sampling_request_id 不是 UUIDv4：%q（%s）", id, raw)
	}
	return id
}

// TestSamplingRequestIDApp：同一次请求 WS 无输出断连→HTTP 回退沿用同一个 sampling_request_id；
// 冷却内下一次请求是新的 sampling，换新值。
func TestSamplingRequestIDApp(t *testing.T) {
	clk := newTestClock()
	e := newEnv(t, []string{"cx01"}, conf{now: clk.Now})
	e.fc.Push(fakecodex.Reply{Status: http.StatusOK, Events: []fakecodex.Event{}, CloseCode: 1009},
		fakecodex.Text("resp_1", "好"), fakecodex.Text("resp_2", "再来"))

	res := e.post(context.Background(), round1Body())
	if res.StatusCode != http.StatusOK {
		t.Fatalf("第 1 次请求 %d", res.StatusCode)
	}
	_ = readAll(t, res.Body)
	rs := e.responses()
	if len(rs) != 2 || rs[0].Conn == 0 || rs[1].Conn != 0 {
		t.Fatalf("应先 WS 再 HTTP 回退：%d 条", len(rs))
	}
	first := samplingIDOf(t, rs[0].Body)
	if got := samplingIDOf(t, rs[1].Body); got != first {
		t.Fatalf("WS→HTTP 回退应沿用同一个 sampling_request_id：%s vs %s", got, first)
	}

	clk.Add(time.Minute)
	res2 := e.post(context.Background(), round1Body())
	if res2.StatusCode != http.StatusOK {
		t.Fatalf("第 2 次请求 %d", res2.StatusCode)
	}
	_ = readAll(t, res2.Body)
	rs = e.responses()
	if len(rs) != 3 || rs[2].Conn != 0 {
		t.Fatalf("冷却内应直接 HTTP：%d 条", len(rs))
	}
	if got := samplingIDOf(t, rs[2].Body); got == first {
		t.Fatalf("下一次请求应是新的 sampling_request_id：%s", got)
	}
}
