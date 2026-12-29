package anthropic_test

import (
	"strings"
	"testing"

	"rosetta/conv/anthropic"
	"rosetta/sdk/convert"
	"rosetta/sdk/jsonv"
	"rosetta/sdk/opt"
	"rosetta/sdk/testkit"
)

// ---- 反例：故意改错一处，第四关必须报差异（检查本身没瞎） ----

func mutBody(t *testing.T, w *testkit.Wire, f func(n *jsonv.Node) *jsonv.Node) *testkit.Wire {
	t.Helper()
	n, err := jsonv.Parse(w.Body)
	if err != nil {
		t.Fatal(err)
	}
	c := *w
	c.Body = f(n).Encode(nil)
	return &c
}

func mutHeader(w *testkit.Wire, f func(h convert.Header) convert.Header) *testkit.Wire {
	c := *w
	c.Header = f(append(convert.Header(nil), w.Header...))
	return &c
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

// billingWith 把（已拆成 JSON 的）billing 块的一项改成 v；v 为空时删掉这一项。
func billingWith(k, v string) func(n *jsonv.Node) *jsonv.Node {
	return func(n *jsonv.Node) *jsonv.Node {
		sys := n.Get("system")
		b := sys.Index(0)
		j, _ := jsonv.Parse([]byte(str(b.Get("text"))))
		if v == "" {
			j = j.DelKey(k)
		} else {
			j = j.SetKey(k, jsonv.NewString(v))
		}
		return n.SetKey("system", sys.SetIndex(0, b.SetKey("text", jsonv.NewString(string(j.Encode(nil))))))
	}
}

// TestOfficialCatches：p-unset/tool 第 2 个请求（thread continue，逐字节对照）、交互式本机样本的第 1 轮主请求（结构对照）各改错一处，
// 都要报差异；交互式的额度探测把模型改回主模型也要报。
// 改的有：一个头的值、头名大小写、头顺序、少一个第一方的头、一个 beta、billing 块的一项（值、少一项、多一项）、thread 的类型、
// 少 diagnostics、system 的 scope、少 eager_input_streaming、少 advisor 工具、continue 多发了历史、请求行。
func TestOfficialCatches(t *testing.T) {
	toffs, tours, _, tnames := sendTUI(t, oauthTUI)
	for _, c := range []struct {
		tui bool
		i   int
	}{{false, 1}, {true, 2}, {true, 0}} {
		r := rules(t)
		offs, ours, names := toffs, tours, tnames
		if c.tui {
			r = tuiRules(t)
		} else {
			offs, ours, names = sendChain(t, chain{parts: []string{"p-unset", "tool"}}, nil)
		}
		off, w := offs[c.i], ours[c.i]
		for _, d := range testkit.Compare(off, w, r) {
			if d.Kind != "允许清单这一行没用上" {
				t.Fatalf("%s 没改的时候要 0 差异：%v", names[c.i], d)
			}
		}
		base := len(testkit.Compare(off, w, r))
		if c.i == 0 { // 额度探测：模型
			if d := testkit.Compare(off, mutBody(t, w, func(n *jsonv.Node) *jsonv.Node {
				return n.SetKey("model", jsonv.NewString("claude-opus-5-5"))
			}), r); len(d) <= base {
				t.Errorf("%s 模型：第四关没报差异", names[c.i])
			}
			continue
		}
		muts := map[string]*testkit.Wire{
			"x-app 的值":   mutHeader(w, setHeader("x-app", "cli2")),
			"头名大小写":      mutHeader(w, func(h convert.Header) convert.Header { h[3].Name = strings.ToLower(h[3].Name); return h }),
			"两个头换位置":     mutHeader(w, func(h convert.Header) convert.Header { h[3], h[4] = h[4], h[3]; return h }),
			"少 dispatch": mutHeader(w, func(h convert.Header) convert.Header { return opt.Without(h, "anthropic-dispatch-id") }),
			"请求种类":       mutHeader(w, setHeader("x-claude-code-request-class", "auxiliary")),
			"少一个 beta":   mutHeader(w, func(h convert.Header) convert.Header { return beta(h, "message-threads-2026-08-12", "") }),
			"beta 换成别的": mutHeader(w, func(h convert.Header) convert.Header {
				return beta(h, "cache-diagnosis-2026-04-07", "cache-diagnosis-2026-04-08")
			}),
			"turn_origin": mutBody(t, w, billingWith("cc_turn_origin", "agent")),
			"少 prompt_id": mutBody(t, w, billingWith("cc_prompt_id", "")),
			"多一项 billing": mutBody(t, w, billingWith("cc_gateway", "1")),
			"thread 类型": mutBody(t, w, func(n *jsonv.Node) *jsonv.Node {
				return n.SetKey("thread", n.Get("thread").SetKey("type", jsonv.NewString("resume")))
			}),
			"少 diagnostics": mutBody(t, w, func(n *jsonv.Node) *jsonv.Node { return n.DelKey("diagnostics") }),
			"多一条消息": mutBody(t, w, func(n *jsonv.Node) *jsonv.Node {
				m := n.Get("messages")
				return n.SetKey("messages", m.InsertAt(0, m.Index(0)))
			}),
			"请求行": func() *testkit.Wire { x := *w; x.Line = strings.Replace(x.Line, "?beta=true", "", 1); return &x }(),
		}
		if !c.tui {
			muts["turn_index"] = mutBody(t, w, billingWith("cc_turn_index", "9"))
		}
		if c.tui { // 新开的主请求（结构对照：system、tools 已写成每块的结构）：system 拆段、工具
			muts["scope"] = mutBody(t, w, func(n *jsonv.Node) *jsonv.Node {
				s := n.Get("system")
				return n.SetKey("system", s.SetIndex(2, jsonv.NewString(`text+cache{"type":"ephemeral","ttl":"1h"}`)))
			})
			muts["少 eager"] = mutBody(t, w, func(n *jsonv.Node) *jsonv.Node {
				tl := n.Get("tools")
				return n.SetKey("tools", tl.SetIndex(0, jsonv.NewString(strings.TrimSuffix(str(tl.Index(0)), ",eager_input_streaming"))))
			})
			muts["少 advisor"] = mutBody(t, w, func(n *jsonv.Node) *jsonv.Node {
				tl := n.Get("tools")
				return n.SetKey("tools", tl.RemoveAt(tl.Len()-1))
			})
		}
		for name, m := range muts {
			if d := testkit.Compare(off, m, r); len(d) <= base {
				t.Errorf("%s %s：第四关没报差异", names[c.i], name)
			}
		}
	}
}

// beta 把 anthropic-beta 里的 from 换成 to（to 为空时删掉）。
func beta(h convert.Header, from, to string) convert.Header {
	for i := range h {
		if strings.EqualFold(h[i].Name, "anthropic-beta") {
			var out []string
			for _, b := range strings.Split(h[i].Value, ",") {
				switch {
				case b != from:
					out = append(out, b)
				case to != "":
					out = append(out, to)
				}
			}
			h[i].Value = strings.Join(out, ",")
		}
	}
	return h
}

// TestOfficialValuesOnly：选项只改值不改结构（设计稿 7.4 第 8 条）：换一组 claude_code 的值，同一段对话发出的请求和默认值的
// 字段集合、字段顺序都相同，只有值不同。
func TestOfficialValuesOnly(t *testing.T) {
	o, err := opt.Load(anthropic.SubDefaults(), []byte("claude_code: {dispatch_id: v2x, accept_encoding: gzip, thread_ttl: 600}\n"))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []chain{{parts: []string{"p-unset", "tool"}}, {parts: []string{"p-unset", "two-turn"}, reqs: []string{"run-1/011-v1_messages", "run-2/015-v1_messages"}}} {
		_, a, names := sendChain(t, c, nil)
		_, b, _ := sendChain(t, c, o)
		r := testkit.Rules{ShapeOnly: true, JSONStrings: []string{"body.system[0].text", "body.metadata.user_id"}}
		for i := range a {
			report(t, names[i], testkit.Compare(a[i], b[i], r))
		}
	}
}
