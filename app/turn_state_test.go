package app_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"rosetta/testsupport/fakecodex"
)

func clientMetadataOf(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var obj struct {
		ClientMetadata map[string]any `json:"client_metadata"`
	}
	if err := json.Unmarshal(body, &obj); err != nil {
		t.Fatalf("请求体不是 JSON：%v", err)
	}
	return obj.ClientMetadata
}

func newTurnBody() string {
	return strings.Replace(round1Body(),
		`"messages":[{"role":"user","content":"读一下 main.go"}]`,
		`"messages":[{"role":"user","content":"读一下 main.go"},{"role":"user","content":"再来一轮"}]`, 1)
}

// TestTurnStateWSApp：WS 跨请求保持首轮 token（同轮忽略新值）、新用户轮清空；WS client_metadata 携带、握手头不带。
func TestTurnStateWSApp(t *testing.T) {
	e := newEnv(t, []string{"cx01"}, conf{})
	r1 := fakecodex.Text("resp_1", "一")
	r1.TurnState = "ts-ws"
	r2 := fakecodex.Text("resp_2", "二")
	r2.TurnState = "ts-ws2"
	e.fc.Push(r1, r2, fakecodex.Text("resp_3", "三"))

	res := e.post(context.Background(), round1Body())
	if res.StatusCode != http.StatusOK {
		t.Fatalf("第 1 轮 %d", res.StatusCode)
	}
	_ = readAll(t, res.Body)
	rs := e.responses()
	if len(rs) != 1 || rs[0].Header.Get("x-codex-turn-state") != "" || clientMetadataOf(t, rs[0].Body)["x-codex-turn-state"] != nil {
		t.Fatalf("第 1 轮不该带 token：%v", clientMetadataOf(t, rs[0].Body))
	}

	res2 := e.post(context.Background(), round1Body())
	if res2.StatusCode != http.StatusOK {
		t.Fatalf("第 2 轮 %d", res2.StatusCode)
	}
	_ = readAll(t, res2.Body)
	rs = e.responses()
	if len(rs) != 2 || rs[1].Header.Get("x-codex-turn-state") != "" {
		t.Fatal("WS 握手头不该带 turn-state")
	}
	if got := clientMetadataOf(t, rs[1].Body)["x-codex-turn-state"]; got != "ts-ws" {
		t.Fatalf("第 2 轮同轮应带 ts-ws：%v", got)
	}

	res3 := e.post(context.Background(), newTurnBody())
	if res3.StatusCode != http.StatusOK {
		t.Fatalf("第 3 轮 %d", res3.StatusCode)
	}
	_ = readAll(t, res3.Body)
	rs = e.responses()
	if len(rs) != 3 {
		t.Fatalf("上游请求 %d", len(rs))
	}
	if got := clientMetadataOf(t, rs[2].Body)["x-codex-turn-state"]; got != nil {
		t.Fatalf("新用户轮不该带旧 token：%v", got)
	}
}

// TestTurnStatePrewarmApp：预热 response.metadata 的 token 立即进同次正式帧 client_metadata，并持久到同轮下一请求。
func TestTurnStatePrewarmApp(t *testing.T) {
	e := newEnv(t, []string{"cx01"}, conf{})
	e.fc.SetWarmTurnState("warm-app")
	e.fc.Push(fakecodex.Text("resp_1", "一"), fakecodex.Text("resp_2", "二"))
	res := e.post(context.Background(), round1Body())
	if res.StatusCode != http.StatusOK {
		t.Fatalf("第 1 轮 %d", res.StatusCode)
	}
	_ = readAll(t, res.Body)
	rs := e.responses()
	if len(rs) != 1 || clientMetadataOf(t, rs[0].Body)["x-codex-turn-state"] != "warm-app" {
		t.Fatalf("预热 token 没进正式帧：%v", clientMetadataOf(t, rs[0].Body))
	}
	res2 := e.post(context.Background(), round1Body())
	if res2.StatusCode != http.StatusOK {
		t.Fatalf("第 2 轮 %d", res2.StatusCode)
	}
	_ = readAll(t, res2.Body)
	rs = e.responses()
	if len(rs) != 2 || clientMetadataOf(t, rs[1].Body)["x-codex-turn-state"] != "warm-app" {
		t.Fatalf("同轮下一请求要带 warm-app：%v", clientMetadataOf(t, rs[1].Body))
	}
}

// TestTurnStateHTTPApp：HTTP 响应头 token 跨请求保存、同轮忽略新值、新用户轮清空。
func TestTurnStateHTTPApp(t *testing.T) {
	e := newEnv(t, []string{"cx01"}, conf{options: "      transport: http\n"})
	r1 := fakecodex.Text("resp_1", "一")
	r1.TurnState = "ts-http"
	r2 := fakecodex.Text("resp_2", "二")
	r2.TurnState = "ts-http2"
	e.fc.Push(r1, r2, fakecodex.Text("resp_3", "三"))

	res := e.post(context.Background(), round1Body())
	if res.StatusCode != http.StatusOK {
		t.Fatalf("第 1 轮 %d", res.StatusCode)
	}
	_ = readAll(t, res.Body)
	rs := e.responses()
	if len(rs) != 1 || rs[0].Header.Get("x-codex-turn-state") != "" {
		t.Fatalf("第 1 轮不该带 token：%q", rs[0].Header.Get("x-codex-turn-state"))
	}
	res2 := e.post(context.Background(), round1Body())
	if res2.StatusCode != http.StatusOK {
		t.Fatalf("第 2 轮 %d", res2.StatusCode)
	}
	_ = readAll(t, res2.Body)
	rs = e.responses()
	if len(rs) != 2 || rs[1].Header.Get("x-codex-turn-state") != "ts-http" {
		t.Fatalf("第 2 轮头应带 ts-http：%q", rs[1].Header.Get("x-codex-turn-state"))
	}
	res3 := e.post(context.Background(), newTurnBody())
	if res3.StatusCode != http.StatusOK {
		t.Fatalf("第 3 轮 %d", res3.StatusCode)
	}
	_ = readAll(t, res3.Body)
	rs = e.responses()
	if len(rs) != 3 || rs[2].Header.Get("x-codex-turn-state") != "" {
		t.Fatalf("新用户轮不该带旧 token：%q", rs[2].Header.Get("x-codex-turn-state"))
	}
}

// TestTurnStateHTTPFailurePersistApp：HTTP 非 2xx 响应头给 token，失败后下一请求（同轮）仍带；真实走核心 FailureState 钩子。
func TestTurnStateHTTPFailurePersistApp(t *testing.T) {
	e := newEnv(t, []string{"cx01"}, conf{options: "      transport: http\n"})
	fail := fakecodex.Reply{Status: http.StatusBadRequest, TurnState: "ts-fail",
		Body: `{"error":{"code":"invalid_prompt","message":"bad prompt"}}`}
	e.fc.Push(fail, fakecodex.Text("resp_2", "好了"))
	r1 := e.post(context.Background(), round1Body())
	_ = readAll(t, r1.Body)
	if r1.StatusCode != http.StatusBadRequest {
		t.Fatalf("第一次应回 400：%d", r1.StatusCode)
	}
	r2 := e.post(context.Background(), round1Body())
	c2, _ := assemble(t, sseEvents(t, r2.Body))
	if r2.StatusCode != http.StatusOK || len(c2) != 1 || c2[0]["text"] != "好了" {
		t.Fatalf("第二次：%d %v", r2.StatusCode, c2)
	}
	rs := e.responses()
	if len(rs) != 2 || rs[0].Header.Get("x-codex-turn-state") != "" || rs[1].Header.Get("x-codex-turn-state") != "ts-fail" {
		t.Fatalf("失败响应的 token 没持久到下一请求：第1 %q 第2 %q", rs[0].Header.Get("x-codex-turn-state"), rs[1].Header.Get("x-codex-turn-state"))
	}
}
