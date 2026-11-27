package compare1a

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"testing"

	"rosetta/sdk/jsonv"
)

// 第 2 步重新生成请求期望值（ROSETTA_RECORD2=1）：用新链路算出每个样例的请求体，写成新的期望文件；
// 同时和旧期望值比，统计多少个请求变了、变在哪些字段（顶层字段：多出、缺少、值变了；input 里各项的字段：多出、缺少）。

// diffStats 是一个期望文件的差异统计。
type diffStats struct {
	total, changed, sameErr, errChanged int
	fields                              map[string]int // 例："顶层 缺少 instructions" → 个数
}

func (s *diffStats) add(k string) { s.fields[k]++ }

func (s *diffStats) String() string {
	keys := make([]string, 0, len(s.fields))
	for k := range s.fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	fmt.Fprintf(&b, "%d 个样例：请求体变了 %d，两边都报错（错误文字相同）%d，错误变了 %d\n", s.total, s.changed, s.sameErr, s.errChanged)
	for _, k := range keys {
		fmt.Fprintf(&b, "  %s：%d\n", k, s.fields[k])
	}
	return b.String()
}

func recordRequests(g *golden[goldReq], cases []reqCase, marks []string) {
	if g.fresh == nil {
		g.fresh, g.stats = map[string]goldReq{}, &diffStats{fields: map[string]int{}}
	}
	for _, c := range cases {
		old, ok := g.want[c.name]
		if c.private && !g.hasPriv || !ok {
			continue
		}
		g.seen[c.name] = true
		got, err := newBuild(c, marks...)
		nw := goldReq{}
		if err != nil {
			nw.Err = err.Error()
			if i := strings.LastIndex(nw.Err, "："); i >= 0 && old.Err != "" && strings.HasSuffix(nw.Err, old.Err) {
				nw.Err = old.Err
			}
		} else {
			nw.Body = got.Body
		}
		g.fresh[c.name] = nw
		g.stats.total++
		switch {
		case old.Err != "" && nw.Err == old.Err:
			g.stats.sameErr++
		case old.Err != "" || nw.Err != "":
			g.stats.errChanged++
		default:
			if string(old.Body) != string(nw.Body) {
				g.stats.changed++
				bodyDiff(g.stats, old.Body, nw.Body)
			}
		}
	}
}

// bodyDiff 统计两个请求体顶层字段、input 各项字段的差异。
func bodyDiff(s *diffStats, a, b []byte) {
	x, err1 := jsonv.Parse(a)
	y, err2 := jsonv.Parse(b)
	if err1 != nil || err2 != nil {
		s.add("请求体不是 JSON")
		return
	}
	topDiff(s, x, y)
	fx, fy := itemFields(x), itemFields(y)
	for typ, ks := range fy {
		for k := range ks {
			if !fx[typ][k] {
				s.add(fmt.Sprintf("input 的 %s 项 多出 %s", typ, k))
			}
		}
	}
	for typ, ks := range fx {
		for k := range ks {
			if !fy[typ][k] {
				s.add(fmt.Sprintf("input 的 %s 项 缺少（以前有）%s", typ, k))
			}
		}
	}
}

// topDiff 统计顶层字段：缺少、值变了、多出、顺序或集合变了。
func topDiff(s *diffStats, x, y *jsonv.Node) {
	for i := range x.Len() {
		k := x.Key(i)
		switch v := y.Get(k); {
		case v == nil:
			s.add("顶层 缺少（以前有）" + k)
		case !v.Equal(x.Index(i)):
			s.add("顶层 值变了 " + k)
		}
	}
	for i := range y.Len() {
		if x.Get(y.Key(i)) == nil {
			s.add("顶层 多出 " + y.Key(i))
		}
	}
	if strings.Join(keys(x), ",") != strings.Join(keys(y), ",") {
		s.add("顶层 键的顺序或集合变了")
	}
}

// itemFields 是 input 里每种项（type 加 role）出现过的字段。
func itemFields(n *jsonv.Node) map[string]map[string]bool {
	out := map[string]map[string]bool{}
	in := n.Get("input")
	if in == nil || in.Kind() != jsonv.KindArray {
		return out
	}
	for i := range in.Len() {
		it := in.Index(i)
		if it.Kind() != jsonv.KindObject {
			continue
		}
		typ := "message"
		if t := it.Get("type"); t != nil && t.Kind() == jsonv.KindString {
			typ = t.Str()
		}
		if r := it.Get("role"); r != nil && r.Kind() == jsonv.KindString {
			typ += "(" + r.Str() + ")"
		}
		if out[typ] == nil {
			out[typ] = map[string]bool{}
		}
		for _, k := range keys(it) {
			out[typ][k] = true
		}
	}
	return out
}

func keys(n *jsonv.Node) []string {
	out := make([]string, n.Len())
	for i := range out {
		out[i] = n.Key(i)
	}
	return out
}

// finishRecord 写新的期望文件，打统计。
func finishRecord(t *testing.T, g *golden[goldReq], name string) {
	if !recording() {
		return
	}
	pub, priv := map[string]goldReq{}, map[string]goldReq{}
	for k, v := range g.fresh {
		if g.priv[k] {
			priv[k] = v
		} else {
			pub[k] = v
		}
	}
	writeGolden(t, name, false, pub)
	if len(priv) > 0 {
		writeGolden(t, name, true, priv)
	}
	b, _ := json.Marshal(map[string]int{"public": len(pub), "private": len(priv)})
	t.Logf("%s 重新生成：%s\n%s", name, b, g.stats)
}
