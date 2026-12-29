package anthropic

import (
	"strings"
	"testing"
	"time"

	"rosetta/sdk/convert"
	"rosetta/sdk/jsonv"
	"rosetta/sdk/llm"
)

// 子代理（应用层认的类别 subagent；客户端在 billing 写 cc_is_subagent=true）：请求种类 subagent，总是 create，不读不记会话状态（推断，没有样本）。
func TestSubagent(t *testing.T) {
	o := SubDefaults()
	body := `{"model":"m","messages":[{"role":"user","content":"hi"}],"system":[{"type":"text","text":"x-anthropic-billing-header: cc_version=2.1.358.abc; cc_entrypoint=cli; cc_is_subagent=true;"}],"thinking":{"type":"adaptive"},"stream":true}`
	st := &convert.Session{Data: []byte(`{"m":"msg_x","r":"req_x","n":1,"o":"m"}`), At: time.Unix(0, 0)}
	b := &ccBuild{o: &o, a: &convert.Attempt{RequestID: "r", Session: st, Now: time.Unix(10, 0), Class: llm.ClassSubagent},
		client: convert.Header{{Name: "User-Agent", Value: "claude-cli/2.1.358 (external, cli)"}}}
	out, tp, err := b.assemble([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	n := jsonv.MustParse(string(out))
	if b.class != classSubagent || tp.record || tp.cont || str(n.Get("thread").Get("type")) != "create" ||
		n.Get("diagnostics").Get("previous_message_id").Kind() != jsonv.KindNull {
		t.Fatalf("子代理：种类 %v，记 %v，接 %v，%s", b.class, tp.record, tp.cont, out)
	}
	bill := str(n.Get("system").Index(0).Get("text"))
	if !strings.Contains(bill, "cc_is_subagent=true; cc_prompt_id=") || !strings.Contains(bill, "cc_turn_origin=human;") {
		t.Fatalf("billing：%s", bill)
	}
	if h := b.headers(false); h.Get("x-claude-code-request-class") != "subagent" {
		t.Fatalf("请求种类头 %q", h.Get("x-claude-code-request-class"))
	}
}

// thread: continue 被拒（400、404、409）时同一节点再试一次（核心忘掉会话状态，再试时 create）；create 被拒照错误表。
func TestThreadSignal(t *testing.T) {
	ret := convert.Signal{Then: convert.Return}
	for _, c := range []struct {
		cont   bool
		status int
		then   convert.Then
	}{{true, 400, convert.RetrySame}, {true, 404, convert.RetrySame}, {true, 409, convert.RetrySame}, {true, 429, convert.Return},
		{false, 400, convert.Return}} {
		if s := threadSignal(&threadPlan{cont: c.cont}, c.status, ret); s.Then != c.then {
			t.Errorf("continue=%v %d：%v", c.cont, c.status, s.Then)
		}
	}
}

// thread 寿命：上一个回复记下超过 thread_ttl 时 create（但带上一条的编号）；没超过时 continue。历史对不上时什么都不带。
func TestThreadTTL(t *testing.T) {
	msgs := `[{"role":"user","content":"a"},{"role":"assistant","content":[{"type":"text","text":"b"}]},{"role":"user","content":"c"}]`
	body := jsonv.MustParse(`{"model":"m","messages":` + msgs + `,"system":[{"type":"text","text":"s"}]}`)
	first := jsonv.MustParse(`{"model":"m","messages":[{"role":"user","content":[{"type":"text","text":"a","cache_control":{"type":"ephemeral"}}]}],"system":[{"type":"text","text":"s"}]}`)
	p0 := plan(nil, first, classMain, "m", epCLI, time.Unix(0, 0), 300*time.Second)
	tr := newReplyTracker()
	tr.msg, tr.req, tr.done = "msg_1", "req_1", true
	put(tr.h, "Tb")
	st := tr.state(&p0)
	// 默认 290 秒（官方 300 秒，留 10 秒余量：11-24 真实验证 299 秒时上游已回 404）
	ttl := time.Duration(SubDefaults().ClaudeCode.ThreadTTL) * time.Second
	for _, c := range []struct {
		gap  time.Duration
		cont bool
	}{{10 * time.Second, true}, {289 * time.Second, true}, {291 * time.Second, false}, {299 * time.Second, false}} {
		p := plan(&convert.Session{Data: st, At: time.Unix(0, 0)}, body, classMain, "m", epCLI, time.Unix(0, 0).Add(c.gap), ttl)
		if p.cont != c.cont || p.prevMsg != "msg_1" || p.prevReq != "req_1" || (c.cont && p.from != 2) {
			t.Errorf("隔 %v：%+v", c.gap, p)
		}
	}
	other := jsonv.MustParse(strings.Replace(body.String(), `"content":"a"`, `"content":"x"`, 1))
	if p := plan(&convert.Session{Data: st, At: time.Unix(0, 0)}, other, classMain, "m", epCLI, time.Unix(1, 0), 300*time.Second); p.cont || p.prevMsg != "" {
		t.Errorf("历史改了还接：%+v", p)
	}
}

// 入口不同不能续（cli 和 sdk-cli 的 continue 形状不同）；safeguards 原文记在状态里，下一轮新用户消息补回；
// 补的 safeguards/fallbacks 没有 output_config 时插在 stream 前，不能跑到 stream 后面。
func TestThreadEntrypointAndSafeguards(t *testing.T) {
	first := jsonv.MustParse(`{"model":"m","messages":[{"role":"user","content":[{"type":"text","text":"a"}]}],"system":[{"type":"text","text":"s"}],"safeguards":[{"type":"dangerous_tool_use"}]}`)
	p0 := plan(nil, first, classMain, "m", epCLI, time.Unix(0, 0), 300*time.Second)
	if p0.next.Entry != epCLI || p0.next.Safe == "" {
		t.Fatalf("第一轮状态没记入口/safeguards：%+v", p0.next)
	}
	tr := newReplyTracker()
	tr.msg, tr.req, tr.done = "msg_1", "req_1", true
	put(tr.h, "Tb")
	st := tr.state(&p0)
	next := jsonv.MustParse(`{"model":"m","messages":[{"role":"user","content":[{"type":"text","text":"a"}]},{"role":"assistant","content":[{"type":"text","text":"b"}]},{"role":"user","content":[{"type":"text","text":"c"}]}],"system":[{"type":"text","text":"s"}]}`)
	sess := &convert.Session{Data: st, At: time.Unix(0, 0)}
	p := plan(sess, next, classMain, "m", epCLI, time.Unix(1, 0), 300*time.Second)
	if !p.cont || p.prevMsg != "msg_1" || p.safeguards == nil || p.next.Safe == "" {
		t.Fatalf("同入口新用户消息：cont=%v prev=%q safe=%v nextSafe=%q", p.cont, p.prevMsg, p.safeguards, p.next.Safe)
	}
	if q := plan(sess, next, classMain, "m", epSDK, time.Unix(1, 0), 300*time.Second); q.cont || q.prevMsg != "" || q.safeguards != nil {
		t.Fatalf("换入口不该 continue/带 safeguards：%+v", q)
	}
	n := jsonv.MustParse(`{"model":"m","stream":true}`)
	out := insertBeforeOutputConfig(n, "safeguards", jsonv.MustParse(`[{"type":"dangerous_tool_use"}]`))
	if got := string(out.Encode(nil)); got != `{"model":"m","safeguards":[{"type":"dangerous_tool_use"}],"stream":true}` {
		t.Fatalf("没有 output_config 时 safeguards 键位不对：%s", got)
	}
	withOC := jsonv.MustParse(`{"model":"m","output_config":{},"stream":true}`)
	if got := string(insertBeforeOutputConfig(withOC, "fallbacks", jsonv.NewString("default")).Encode(nil)); got != `{"model":"m","fallbacks":"default","output_config":{},"stream":true}` {
		t.Fatalf("有 output_config 时键位不对：%s", got)
	}
}
