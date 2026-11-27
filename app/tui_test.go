package app_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"rosetta/testsupport/fakecodex"
)

// 端到端：交互式 Claude Code（billing 块 cc_entrypoint=cli）经网关到假 Codex（WebSocket，回完不关连接，照真上游）：
// 同一会话第二轮在同一条上游连接上只发增量（previous_response_id 写第一轮回复的编号）；claude -p（sdk-cli）每轮新开连接、发完整历史。
// 客户端收到的回复两种模式逐字节相同。请求带思考参数（主请求；没有思考参数的应用层认作辅助请求，不接着发，见 llm.Classify）。

func tuiBody(entry string, msgs ...string) string {
	sys := `[{"type":"text","text":"x-anthropic-billing-header: cc_version=2.1.331.e3f; cc_entrypoint=` + entry + `;"},` +
		`{"type":"text","text":"你是写代码的助手。"}]`
	return `{"model":"claude-sonnet-4-5","max_tokens":2000,"stream":true,"thinking":{"type":"adaptive"},"system":` + sys +
		`,"messages":[` + strings.Join(msgs, ",") + `]}`
}

func userMsg(t *testing.T, text string) string {
	return `{"role":"user","content":` + mustJSON(t, text) + `}`
}

// tuiRounds 跑两轮，返回上游收到的两个正式请求和客户端收到的两个回复。
func tuiRounds(t *testing.T, entry string) ([]fakecodex.Recorded, [2]string) {
	e := newEnv(t, []string{"cx01"}, conf{})
	var replies [2]string
	e.fc.Push(fakecodex.Text("resp_1", "好。"))
	res := e.post(context.Background(), tuiBody(entry, userMsg(t, "记住 391")))
	if res.StatusCode != http.StatusOK {
		t.Fatalf("第 1 轮：%d", res.StatusCode)
	}
	raw := string(readAll(t, res.Body))
	replies[0] = raw
	content, _ := assemble(t, sseEvents(t, strings.NewReader(raw)))
	e.fc.Push(fakecodex.Text("resp_2", "391"))
	res2 := e.post(context.Background(), tuiBody(entry, userMsg(t, "记住 391"),
		`{"role":"assistant","content":`+mustJSON(t, content)+`}`, userMsg(t, "数字是几？")))
	if res2.StatusCode != http.StatusOK {
		t.Fatalf("第 2 轮：%d", res2.StatusCode)
	}
	replies[1] = string(readAll(t, res2.Body))
	var reqs []fakecodex.Recorded
	for _, r := range e.fc.Requests() {
		if strings.HasSuffix(r.Path, "/responses") {
			reqs = append(reqs, r)
		}
	}
	if len(reqs) != 2 {
		t.Fatalf("上游收到 %d 个正式请求", len(reqs))
	}
	return reqs, replies
}

func TestTUIEndToEnd(t *testing.T) {
	reqs, tuiReplies := tuiRounds(t, "cli")
	if reqs[0].Conn != reqs[1].Conn {
		t.Errorf("交互式第二轮换了连接：%d → %d", reqs[0].Conn, reqs[1].Conn)
	}
	if o := reqs[0].Header.Get("Originator"); o != "codex-tui" {
		t.Errorf("originator %q", o)
	}
	var f2 struct {
		Prev  string            `json:"previous_response_id"`
		Input []json.RawMessage `json:"input"`
	}
	if err := json.Unmarshal(reqs[1].Body, &f2); err != nil {
		t.Fatal(err)
	}
	if f2.Prev != "resp_1" || len(f2.Input) != 1 {
		t.Errorf("第二轮要只发增量：previous_response_id %q，%d 项", f2.Prev, len(f2.Input))
	}

	execReqs, execReplies := tuiRounds(t, "sdk-cli")
	if execReqs[0].Conn == execReqs[1].Conn || execReqs[0].Header.Get("Originator") != "codex_exec" {
		t.Errorf("claude -p 要每轮新开连接、originator codex_exec：连接 %d、%d", execReqs[0].Conn, execReqs[1].Conn)
	}
	if err := json.Unmarshal(execReqs[1].Body, &f2); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(f2.Prev, "resp_prewarm_") || len(f2.Input) != 4 {
		t.Errorf("claude -p 第二轮要预热后发完整历史：previous_response_id %q，%d 项", f2.Prev, len(f2.Input))
	}
	for i := range tuiReplies {
		if tuiReplies[i] != execReplies[i] {
			t.Errorf("第 %d 轮客户端收到的回复两种模式不同", i+1)
		}
	}
}
