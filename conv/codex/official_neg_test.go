package codex_test

import (
	"strings"
	"testing"

	"rosetta/conv/codex"
	"rosetta/sdk/convert"
	"rosetta/sdk/jsonv"
	"rosetta/sdk/opt"
	"rosetta/sdk/testkit"
)

// ---- 反例：故意改错一处，第四关必须报差异（检查本身没瞎） ----

func mutateJSON(t *testing.T, b []byte, f func(n *jsonv.Node) *jsonv.Node) []byte {
	t.Helper()
	n, err := jsonv.Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	return f(n).Encode(nil)
}

// mutateFrame 改第 i 条 WebSocket 消息（保留键顺序）。
func mutateFrame(t *testing.T, w *testkit.Wire, i int, f func(n *jsonv.Node) *jsonv.Node) *testkit.Wire {
	t.Helper()
	c := *w
	c.Frames = append([][]byte(nil), w.Frames...)
	c.Frames[i] = mutateJSON(t, w.Frames[i], f)
	return &c
}

// mutateBody 改 HTTP 请求体。
func mutateBody(t *testing.T, w *testkit.Wire, f func(n *jsonv.Node) *jsonv.Node) *testkit.Wire {
	t.Helper()
	c := *w
	c.Body = mutateJSON(t, w.Body, f)
	return &c
}

func mutateHeader(w *testkit.Wire, f func(h convert.Header) convert.Header) *testkit.Wire {
	c := *w
	c.Header = f(append(convert.Header(nil), w.Header...))
	return &c
}

// baseDiffs 是没改时的差异（只许“允许清单这一行没用上”）。
func baseDiffs(t *testing.T, off, ours *testkit.Wire, r testkit.Rules) int {
	t.Helper()
	d := testkit.Compare(off, ours, r)
	for _, x := range d {
		if x.Kind != "允许清单这一行没用上" {
			t.Fatalf("没改的时候要 0 差异：%v", d)
		}
	}
	return len(d)
}

// TestOfficialCatches：WebSocket（tool 一段：握手的头、预热帧、正式请求帧）和 HTTP（exec-custom/tool）各改错一处，都要报差异。
func TestOfficialCatches(t *testing.T) {
	s := wsSample(t, "exec-unset", "tool")
	r := rules(t, true)
	ours := send(t, s, "claude", nil)
	base := baseDiffs(t, s.off, ours, r)
	for name, w := range wsMutations(t, ours) {
		if d := testkit.Compare(s.off, w, r); len(d) <= base {
			t.Errorf("WebSocket %s：第四关没报差异", name)
		}
	}
	h := httpSamples(t, "exec-custom", "tool")[0]
	r = rules(t, false)
	ours = send(t, h, "claude", nil)
	base = baseDiffs(t, h.off, ours, r)
	for name, w := range httpMutations(t, ours) {
		if d := testkit.Compare(h.off, w, r); len(d) <= base {
			t.Errorf("HTTP %s：第四关没报差异", name)
		}
	}
}

func setHeader(name, value string) func(convert.Header) convert.Header {
	return func(h convert.Header) convert.Header {
		for i := range h {
			if strings.EqualFold(h[i].Name, name) {
				h[i].Value = value
			}
		}
		return h
	}
}

// bodyMutations 是两种传输共用的请求体反例：f 把改法用到正式请求（WebSocket 第 2 条消息，或 HTTP 请求体）上。
func bodyMutations(f func(func(*jsonv.Node) *jsonv.Node) *testkit.Wire) map[string]*testkit.Wire {
	return map[string]*testkit.Wire{
		"去掉一个字段 store": f(func(n *jsonv.Node) *jsonv.Node { return n.DelKey("store") }),
		"多一个字段 instructions": f(func(n *jsonv.Node) *jsonv.Node {
			return n.SetKey("instructions", jsonv.NewString(""))
		}),
		"固定值写错 reasoning.context": f(func(n *jsonv.Node) *jsonv.Node {
			return n.SetKey("reasoning", n.Get("reasoning").SetKey("context", jsonv.NewString("current_turn")))
		}),
		"字段类型不对 parallel_tool_calls": f(func(n *jsonv.Node) *jsonv.Node {
			return n.SetKey("parallel_tool_calls", jsonv.NewString("false"))
		}),
		"换一下工具顺序": f(func(n *jsonv.Node) *jsonv.Node {
			in := n.Get("input")
			at := in.Index(0)
			ns := at.Get("tools").Index(0)
			tl := ns.Get("tools")
			swapped := tl.SetIndexes(map[int]*jsonv.Node{0: tl.Index(1), 1: tl.Index(0)})
			at = at.SetKey("tools", at.Get("tools").SetIndexes(map[int]*jsonv.Node{0: ns.SetKey("tools", swapped)}))
			return n.SetKey("input", in.SetIndexes(map[int]*jsonv.Node{0: at}))
		}),
		"编号同报文内不一致": f(func(n *jsonv.Node) *jsonv.Node {
			return n.SetKey("prompt_cache_key", jsonv.NewString("00000000-0000-7000-8000-000000000000"))
		}),
		"编号形状不对": f(func(n *jsonv.Node) *jsonv.Node {
			return n.SetKey("prompt_cache_key", jsonv.NewString("sess-1"))
		}),
		"元数据少一样": f(func(n *jsonv.Node) *jsonv.Node {
			cm := n.Get("client_metadata")
			return n.SetKey("client_metadata", cm.DelKey("originator"))
		}),
		"元数据多了旧 mcp_attribution": f(func(n *jsonv.Node) *jsonv.Node {
			cm := n.Get("client_metadata")
			return n.SetKey("client_metadata", cm.SetKey("mcp_attribution", jsonv.NewString(`{"status":"none"}`)))
		}),
	}
}

func wsMutations(t *testing.T, ours *testkit.Wire) map[string]*testkit.Wire {
	cases := bodyMutations(func(f func(*jsonv.Node) *jsonv.Node) *testkit.Wire { return mutateFrame(t, ours, 1, f) })
	cases["预热帧 generate 写成 true"] = mutateFrame(t, ours, 0, func(n *jsonv.Node) *jsonv.Node {
		return n.SetKey("generate", jsonv.NewBool(true))
	})
	cases["预热帧多了 previous_response_id"] = mutateFrame(t, ours, 0, func(n *jsonv.Node) *jsonv.Node {
		return n.SetKey("previous_response_id", jsonv.NewString("resp_1"))
	})
	cases["正式请求少了 access_programs"] = mutateFrame(t, ours, 1, func(n *jsonv.Node) *jsonv.Node { return n.DelKey("access_programs") })
	cases["正式请求的 type 写错"] = mutateFrame(t, ours, 1, func(n *jsonv.Node) *jsonv.Node {
		return n.SetKey("type", jsonv.NewString("response.append"))
	})
	cases["只发了一条消息"] = func() *testkit.Wire { c := *ours; c.Frames = c.Frames[:1]; return &c }()
	cases["两条消息顺序反了"] = func() *testkit.Wire {
		c := *ours
		c.Frames = [][]byte{ours.Frames[1], ours.Frames[0]}
		return &c
	}()
	cases["头值写错 openai-beta"] = mutateHeader(ours, setHeader("openai-beta", "responses_websockets=2025-01-01"))
	cases["头名大小写不对"] = mutateHeader(ours, func(h convert.Header) convert.Header { h[len(h)-1].Name = "Sec-WebSocket-Extensions"; return h })
	cases["头的顺序换了"] = mutateHeader(ours, func(h convert.Header) convert.Header { h[6], h[7] = h[7], h[6]; return h })
	cases["多一个头"] = mutateHeader(ours, func(h convert.Header) convert.Header {
		return append(h, convert.Field{Name: "accept-encoding", Value: "gzip"})
	})
	cases["重复一个头"] = mutateHeader(ours, func(h convert.Header) convert.Header {
		return append(h[:8:8], append(convert.Header{h[7]}, h[8:]...)...)
	})
	line := *ours
	line.Line = "GET /backend-api/codex/responses?x=1 HTTP/1.1"
	cases["请求行不对"] = &line
	return cases
}

func httpMutations(t *testing.T, ours *testkit.Wire) map[string]*testkit.Wire {
	cases := bodyMutations(func(f func(*jsonv.Node) *jsonv.Node) *testkit.Wire { return mutateBody(t, ours, f) })
	cases["多了 WebSocket 才有的 generate"] = mutateBody(t, ours, func(n *jsonv.Node) *jsonv.Node {
		return n.SetKey("generate", jsonv.NewBool(false))
	})
	cases["头值写错 accept-encoding"] = mutateHeader(ours, setHeader("accept-encoding", "gzip"))
	cases["多一个头 version"] = mutateHeader(ours, func(h convert.Header) convert.Header {
		return append(h, convert.Field{Name: "version", Value: "0.180.0"})
	})
	cases["少一个头 originator"] = mutateHeader(ours, func(h convert.Header) convert.Header {
		var out convert.Header
		for _, f := range h {
			if f.Name != "originator" {
				out = append(out, f)
			}
		}
		return out
	})
	line := *ours
	line.Line = "POST /backend-api/codex/responses HTTP/1.1"
	cases["协议不对"] = &line
	return cases
}

// TestOptionsOnlyChangeValues：选项只改值不改结构（设计稿 7.4 第 8 条）。同一份输入，第 1 层默认值和一组改过值的选项
// 各生成一次：请求头的名字和顺序、请求体（每条消息）的字段集合、顺序、类型都相同，只有值不同。
func TestOptionsOnlyChangeValues(t *testing.T) {
	changed := codex.Defaults()
	changed.ClientVersion = "9.9.9"
	changed.Originator = "codex_cli_rs"
	changed.Platform = "Mac OS 26.1.0; arm64"
	changed.Terminal = "iTerm.app/3.6"
	changed.BetaFeatures = "a,b"
	// 不改 model_map：换了模型，上一轮的推理签名（属于原来的模型）按规矩丢掉，对话内容就变了，不是“只改值”。
	changed.SystemPrompt.Prepend = []string{"团队规则：先写测试。"}
	changed.Headers = []opt.Header{{Name: "originator", Value: "codex_vscode"}}
	if err := changed.Validate(); err != nil {
		t.Fatal(err)
	}
	var ss []sample
	for _, scen := range [][]string{{"plain"}, {"tool"}, {"two-turn", "run-2"}} {
		ss = append(ss, wsSample(t, append([]string{"exec-unset"}, scen...)...))
	}
	ss = append(ss, httpSamples(t, "exec-custom", "tool")...)
	for _, s := range ss {
		base := rules(t, s.ws)
		r := testkit.Rules{ShapeOnly: true, JSONStrings: base.JSONStrings, Unordered: base.Unordered, UnorderedHeaders: base.UnorderedHeaders}
		for _, entry := range []string{"claude", "responses"} {
			a, b := send(t, s, entry, nil), send(t, s, entry, &changed)
			name := s.name + "/" + entry
			report(t, name+"（改了选项）", testkit.Compare(a, b, r))
			if a.Header.Get("originator") == b.Header.Get("originator") {
				t.Errorf("%s：选项没生效", name)
			}
		}
	}
}

// TestUserAgent：User-Agent 照官方的拼法：originator/版本 (系统; 架构) 终端 (originator; 版本)
// （login/src/auth/default_client.rs 的 get_codex_user_agent，加上 codex exec 设的后缀；0.180.0 源码 + 0.172.0 历史样本 exec-unset、exec-custom）。
func TestUserAgent(t *testing.T) {
	o := codex.Defaults()
	want := o.Originator + "/" + o.ClientVersion + " (" + o.Platform + ") " + o.Terminal + " (" + o.Originator + "; " + o.ClientVersion + ")"
	for _, s := range []sample{wsSample(t, "exec-unset", "plain"), httpSamples(t, "exec-custom", "plain")[0]} {
		ours := send(t, s, "claude", nil)
		if got := ours.Header.Get("user-agent"); got != want {
			t.Fatalf("%s：user-agent = %q，要 %q", s.name, got, want)
		}
		// 样本里的拼法：采集机器的系统不同，前后段要和我们的相同。
		sample := s.off.Header.Get("user-agent")
		pre, post := o.Originator+"/"+o.ClientVersion+" (", ") "+o.Terminal+" ("+o.Originator+"; "+o.ClientVersion+")"
		if !strings.HasPrefix(sample, pre) || !strings.HasSuffix(sample, post) || len(sample) <= len(pre)+len(post)-2 {
			t.Fatalf("%s：样本的拼法和我们的不同：%q", s.name, sample)
		}
	}
}
