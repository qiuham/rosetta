package agcompare

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// 对照：新核心跑同样的输入，和旧网关写下的期望文件逐字节比。不同时只报样例名、第几项、第一个不同的字节位置和差异类型，
// 不打印内容（真实抓包不能进日志）。私有期望值不在时跳过。
//
// 第 2 步（照官方 agy 组装）有意改了发给上游的请求：上游请求的期望值用 ROSETTA_RECORD2=1 重新生成（rerecord）。
// 重新生成时查：客户端看到的回复和旧期望值逐字节相同（一处都不许变），只换上游请求。

// recording 报告这次是不是在重新生成第 2 步改过的上游请求期望值。
func recording() bool { return os.Getenv("ROSETTA_RECORD2") == "1" }

func TestScenarios(t *testing.T) {
	compare(t, "scenarios", false, run(t, newSide, scenarios(), false))
}

func TestEdgeRequests(t *testing.T) {
	compare(t, "edge-requests", false, run(t, newSide, bodyCases("edge-", edgeBodies(t)), true))
}

func TestSynthReplies(t *testing.T) {
	compare(t, "synth-replies", false, run(t, newSide, replyCases("synth-", synthStreams()), true))
}

func TestPrivateRequests(t *testing.T) {
	if readGolden(t, true, "requests") == nil {
		t.Skip("没有私有期望值")
	}
	compare(t, "requests", true, run(t, newSide, bodyCases("cap-", privateBodies(t)), true))
}

func TestPrivateReplies(t *testing.T) {
	if readGolden(t, true, "replies") == nil {
		t.Skip("没有私有期望值")
	}
	compare(t, "replies", true, run(t, newSide, replyCases("real-", privateStreams(t)), true))
}

// compare 比一批，按组（入口 × 流式）记个数，打进日志。
func compare(t *testing.T, name string, private bool, got []record) {
	t.Helper()
	want := readGolden(t, private, name)
	got = squash(private, got)
	if recording() {
		rerecord(t, name, private, want, got)
		return
	}
	byName := map[string]record{}
	for _, r := range want {
		byName[r.Name] = r
	}
	if len(got) != len(want) {
		t.Errorf("%s：样例数不同：期望 %d，新的 %d", name, len(want), len(got))
	}
	type count struct{ cases, same, items, sameItems int }
	groups := map[string]*count{}
	for _, g := range got {
		c := groups[g.Group]
		if c == nil {
			c = &count{}
			groups[g.Group] = c
		}
		c.cases++
		w, ok := byName[g.Name]
		if !ok {
			t.Errorf("%s：期望文件里没有样例 %s", name, g.Name)
			continue
		}
		same := true
		check := func(kind string, ws, gs []string) {
			if len(ws) != len(gs) {
				t.Errorf("%s / %s：%s 个数不同：期望 %d，新的 %d", name, g.Name, kind, len(ws), len(gs))
				same = false
			}
			for i := range min(len(ws), len(gs)) {
				c.items++
				if ws[i] == gs[i] {
					c.sameItems++
					continue
				}
				same = false
				t.Errorf("%s / %s：第 %d 个%s不同：%s", name, g.Name, i+1, kind, where(ws[i], gs[i]))
				if !private {
					t.Logf("期望：\n%s\n新的：\n%s", ws[i], gs[i])
				}
			}
		}
		check("上游请求", w.Upstream, g.Upstream)
		check("客户端回复", w.Client, g.Client)
		if same {
			c.same++
		}
	}
	keys := make([]string, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		c := groups[k]
		fmt.Fprintf(&b, "%s：样例 %d 相同 %d（上游请求加客户端回复 %d 项，相同 %d）；", k, c.cases, c.same, c.items, c.sameItems)
	}
	t.Logf("对照 %s：%s", name, b.String())
}

// where 说第一个不同的字节在哪（第几行），和差异类型。
func where(want, got string) string {
	n := min(len(want), len(got))
	i := 0
	for i < n && want[i] == got[i] {
		i++
	}
	line := strings.Count(want[:i], "\n") + 1
	part := "报文体"
	switch line {
	case 1:
		part = "第一行（方法路径或状态码、内容类型）"
	default:
		if hdrEnd := strings.Index(want, "\n\n"); hdrEnd >= 0 && i <= hdrEnd && strings.HasPrefix(want, "POST ") {
			part = "请求头"
		}
	}
	kind := "内容不同"
	switch {
	case i == n && len(want) > len(got):
		kind = "新的短了"
	case i == n:
		kind = "新的长了"
	}
	return fmt.Sprintf("第 %d 字节（第 %d 行，%s），%s；长度 期望 %d 新的 %d", i, line, part, kind, len(want), len(got))
}

// rerecord 写第 2 步的新期望值：上游请求换成新的；客户端看到的回复必须和旧的逐字节相同。差异统计写进日志（go test -v）。
func rerecord(t *testing.T, name string, private bool, want, got []record) {
	t.Helper()
	byName := map[string]record{}
	for _, r := range want {
		byName[r.Name] = r
	}
	st := map[string]int{}
	changed, ups := 0, 0
	for _, g := range got {
		w, ok := byName[g.Name]
		if !ok {
			t.Errorf("%s：没有旧期望值", g.Name)
			continue
		}
		if strings.Join(w.Client, "\x00") != strings.Join(g.Client, "\x00") || len(w.Client) != len(g.Client) {
			t.Errorf("%s / %s：客户端看到的不许变", name, g.Name)
			continue
		}
		if strings.Join(w.Upstream, "\x00") != strings.Join(g.Upstream, "\x00") {
			changed++
		}
		if len(w.Upstream) != len(g.Upstream) {
			st["上游请求个数变了"]++
		}
		for i := range min(len(w.Upstream), len(g.Upstream)) {
			ups++
			upStats(st, w.Upstream[i], g.Upstream[i])
		}
	}
	if t.Failed() {
		return
	}
	path := recordPath(private, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	b, err := json.MarshalIndent(got, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	keys := make([]string, 0, len(st))
	for k := range st {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	t.Logf("%s：样例 %d 个，上游请求变了的样例 %d 个（上游请求 %d 个）", path, len(got), changed, ups)
	for _, k := range keys {
		t.Logf("  %s：%d", k, st[k])
	}
}

// upStats 记一个上游请求变了哪些：请求行、头名多了少了、值变了；请求体顶层和 request 里的键多了少了（不记内容）。
// 长项（合成期望值里存成长度和散列的）只记“散列变了”。
func upStats(st map[string]int, a, b string) {
	if a == b {
		return
	}
	split := func(s string) (line string, h map[string]string, body string) {
		head, body, _ := strings.Cut(s, "\n\n")
		lines := strings.Split(head, "\n")
		h = map[string]string{}
		for _, l := range lines[1:] {
			k, v, _ := strings.Cut(l, ": ")
			h[k] = v
		}
		return lines[0], h, body
	}
	la, ha, ba := split(a)
	lb, hb, bb := split(b)
	if strings.HasPrefix(a, "长 ") || strings.HasPrefix(b, "长 ") {
		st["长项（只存散列）变了"]++
		return
	}
	if la != lb {
		st["请求行变了"]++
	}
	headerStats(st, ha, hb)
	var ja, jb map[string]json.RawMessage
	if json.Unmarshal([]byte(ba), &ja) != nil || json.Unmarshal([]byte(bb), &jb) != nil {
		if ba != bb {
			st["请求体变了（不是 JSON）"]++
		}
		return
	}
	keyStats(st, "体", ja, jb)
	var ra, rb map[string]json.RawMessage
	if json.Unmarshal(ja["request"], &ra) == nil && json.Unmarshal(jb["request"], &rb) == nil {
		keyStats(st, "体 request.", ra, rb)
	}
}

func headerStats(st map[string]int, ha, hb map[string]string) {
	for k, v := range ha {
		switch w, ok := hb[k]; {
		case !ok:
			st["头 少了 "+k]++
		case w != v:
			st["头 值变了 "+k]++
		}
	}
	for k := range hb {
		if _, ok := ha[k]; !ok {
			st["头 多了 "+k]++
		}
	}
}

func keyStats(st map[string]int, prefix string, a, b map[string]json.RawMessage) {
	for k, v := range a {
		switch w, ok := b[k]; {
		case !ok:
			st[prefix+" 少了 "+k]++
		case string(w) != string(v):
			st[prefix+" 值变了 "+k]++
		}
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			st[prefix+" 多了 "+k]++
		}
	}
}
