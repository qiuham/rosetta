package anthropic

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"rosetta/sdk/testkit/perfcap"
)

// 第 2 步（anthropic-sub 照官方 Claude Code 组装）有意改了 anthropic-sub 发给上游的请求：sub-* 变体的上游请求期望值用
// ROSETTA_RECORD2=1 重新生成。重新生成时查：客户端看到的回复（状态码、回复头、回复体）和旧期望值逐字节相同；别的变体
// （anthropic-key、两个 deepseek）整个逐字节相同，一处都不许变。合成输入的新期望值写回 testdata/golden/e2e.jsonl（提交）；
// 真实抓包的写进 testdata/private/golden2/anthropic/（不提交；第 1 步的留在 golden1b，别的分支还要用）。

// 回给客户端时去掉上游身份头（step2-cc-headers）有意改了 anthropic-sub、anthropic-key 客户端看到的回复头：用 ROSETTA_RECORD_REPLYHDR=1
// 重新生成。重新生成时查：这两个转换器的变体只许少掉 replyHeaders 以外的回复头（上游请求、状态码、回复体、留下的头逐字节相同）；
// 别的变体（两个 deepseek）整个逐字节相同。

// recording 报告这次是不是在重新生成第 2 步改过的请求期望值。
func recording() bool { return os.Getenv("ROSETTA_RECORD2") == "1" }

// recordingReplyHeaders 报告这次是不是在重新生成去掉上游身份头以后的期望值。
func recordingReplyHeaders() bool { return os.Getenv("ROSETTA_RECORD_REPLYHDR") == "1" }

// replyHeaderVariant：回复头只留白名单的变体（anthropic-sub、anthropic-key）。
func replyHeaderVariant(name string) bool {
	return changedVariant(name) || strings.Contains(name, "/key-") || strings.HasPrefix(name, "key-")
}

// keptReplyHeaders 是 anthropic-sub、anthropic-key 能转给客户端的上游回复头（和 conv/anthropic 的 replyHeaders 各写一份：这里是验收的规格）。
var keptReplyHeaders = []string{"Content-Type", "Cache-Control", "Retry-After", "Retry-After-Ms", "X-Should-Retry"}

// intendReplyHeaders 是 anthropic-sub、anthropic-key 变体有意变化后的期望：旧期望值的客户端回复头只留 keptReplyHeaders 里的。
func intendReplyHeaders(w result) result {
	var h []string
	for _, l := range w.Header {
		n, _, _ := strings.Cut(l, ":")
		for _, k := range keptReplyHeaders {
			if strings.EqualFold(k, n) {
				h = append(h, l)
				break
			}
		}
	}
	w.Header = h
	return w
}

// changedVariant：第 2 步改了请求的变体（anthropic-sub）。
func changedVariant(name string) bool {
	return strings.Contains(name, "/sub-") || strings.HasPrefix(name, "sub-")
}

// privateGolden2 是第 2 步的私有期望值（worktree 里的 testdata/private/golden2/anthropic）。
func privateGolden2() string { return filepath.Join(perfcap.PrivateDir("golden2"), "anthropic") }

// TestCompareSynth：合成输入，新代码对存下的期望值逐字节比。
func TestCompareSynth(t *testing.T) {
	const path = "testdata/golden/e2e.jsonl"
	want := readGolden(t, path)
	if want == nil {
		t.Fatal("没有期望值文件 testdata/golden/e2e.jsonl（切换前的记录器生成，见 git 历史里的 record_test.go）")
	}
	got := runNew(t, synthCases(t))
	if recording() {
		rerecord(t, path, want, got)
		return
	}
	if recordingReplyHeaders() {
		rerecordReplyHeaders(t, path, want, got)
		return
	}
	if os.Getenv("ROSETTA_RECORD3") == "1" {
		rerecordStep3(t, path, want, got)
		return
	}
	report(t, compare(t, want, got))
}

// rerecordStep3 写 step3（账号安全）以后的期望值：只许 anthropic-sub、anthropic-key 的 401 样例变（默认错误表补了
// 401 → 刷新令牌、同号再试一次：上游多收一个请求；key 的和第一个逐字节相同，sub 的请求编号等每次尝试不同），客户端看到的（状态码、头、体）不许变；别的样例不许变。
func rerecordStep3(t *testing.T, path string, want map[string]result, got []result) {
	t.Helper()
	changed := 0
	for _, g := range got {
		w := want[g.Name]
		d := diff(w, g)
		if d == "" {
			continue
		}
		v := strings.SplitN(g.Name, "/", 2)[0]
		ok := strings.Contains(g.Name, "/401") && (strings.HasPrefix(v, "sub-") || strings.HasPrefix(v, "key-")) &&
			len(g.Upstream) == 2 && len(w.Upstream) == 1 && reflect.DeepEqual(g.Upstream[0], w.Upstream[0]) &&
			(strings.HasPrefix(v, "sub-") || reflect.DeepEqual(g.Upstream[1], w.Upstream[0])) // sub 每次尝试的请求编号等不同
		client := w
		client.Upstream = g.Upstream
		if !ok || diff(client, g) != "" {
			t.Errorf("%s：不是有意的变化：%s", g.Name, d)
			continue
		}
		changed++
		t.Logf("有意变化：%s：上游收到的请求 1 → 2（刷新令牌后同号再试），客户端看到的不变", g.Name)
	}
	if t.Failed() {
		return
	}
	writeGolden(t, path, got)
	t.Logf("%s：样例 %d 个，有意变化 %d 个", path, len(got), changed)
}

// TestCompareCaptures：真实抓包。期望值不在本机时跳过。第 2 步的期望值（golden2）在时用它，不在时用第 1 步的（golden1b）。
func TestCompareCaptures(t *testing.T) {
	path := filepath.Join(privateGolden2(), "captures.jsonl")
	if _, err := os.Stat(path); err != nil || recording() {
		path = privateGolden + "/captures.jsonl"
	}
	want := readGolden(t, path)
	pc := privateCases(t)
	if want == nil || pc == nil {
		t.Skip("本机没有真实抓包或它们的期望值")
	}
	got := runNew(t, pc)
	if recording() {
		rerecord(t, filepath.Join(privateGolden2(), "captures.jsonl"), want, got)
		return
	}
	if recordingReplyHeaders() {
		rerecordReplyHeaders(t, path, want, got)
		return
	}
	report(t, compare(t, want, got))
}

// rerecord 写第 2 步的新期望值：anthropic-sub 的上游请求换成新的；客户端看到的回复、别的变体必须和旧的逐字节相同。
// 差异统计（哪些头、请求体顶层键多了少了）写进日志（go test -v 看得到）。
func rerecord(t *testing.T, path string, want map[string]result, got []result) {
	t.Helper()
	st := map[string]int{}
	changed := 0
	for i, g := range got {
		w, ok := want[g.Name]
		if !ok {
			t.Errorf("%s：没有旧期望值", g.Name)
			continue
		}
		client := w
		client.Upstream = g.Upstream
		if !changedVariant(g.Name) {
			if d := diff(w, g); d != "" {
				t.Errorf("%s：不是 anthropic-sub 的变体，不许变：%s", g.Name, d)
			}
			continue
		}
		if d := diff(client, g); d != "" {
			t.Errorf("%s：客户端看到的不许变：%s", g.Name, d)
			continue
		}
		if diff(w, g) != "" {
			changed++
			stats(st, w, g)
		}
		got[i] = g
	}
	if t.Failed() {
		return
	}
	writeGolden(t, path, got)
	t.Logf("%s：样例 %d 个，anthropic-sub 的请求变了 %d 个", path, len(got), changed)
	logStats(t, st)
}

// rerecordReplyHeaders 写去掉上游身份头以后的期望值：anthropic-sub、anthropic-key 变体必须等于 intendReplyHeaders(旧)，别的变体不许变。
// 差异统计（每个去掉的头名去了几个样例）写进日志（go test -v 看得到）。
func rerecordReplyHeaders(t *testing.T, path string, want map[string]result, got []result) {
	t.Helper()
	st := map[string]int{}
	changed := 0
	for _, g := range got {
		w, ok := want[g.Name]
		if !ok {
			t.Errorf("%s：没有旧期望值", g.Name)
			continue
		}
		if !replyHeaderVariant(g.Name) {
			if d := diff(w, g); d != "" {
				t.Errorf("%s：不是 anthropic-sub、anthropic-key 的变体，不许变：%s", g.Name, d)
			}
			continue
		}
		if d := diff(intendReplyHeaders(w), g); d != "" {
			t.Errorf("%s：只许去掉上游身份头：%s", g.Name, d)
			continue
		}
		if diff(w, g) != "" {
			changed++
			diffKeys(st, "回复头", headerMap(w.Header), headerMap(g.Header))
		}
	}
	if t.Failed() {
		return
	}
	writeGolden(t, path, got)
	t.Logf("%s：样例 %d 个，客户端回复头变了 %d 个", path, len(got), changed)
	logStats(t, st)
}

// logStats 按名字顺序写差异统计。
func logStats(t *testing.T, st map[string]int) {
	keys := make([]string, 0, len(st))
	for k := range st {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		t.Logf("  %s：%d", k, st[k])
	}
}

// writeGolden 把新期望值按样例顺序写成 JSON 行。
func writeGolden(t *testing.T, path string, got []result) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	bw := bufio.NewWriter(f)
	for _, g := range got {
		b, _ := json.Marshal(g)
		_, _ = bw.Write(append(b, '\n'))
	}
	if err := bw.Flush(); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
}

// stats 记一个样例的上游请求变了哪些：头名多了、少了、值变了；请求体顶层键多了、少了、值变了（不记内容）。
func stats(st map[string]int, w, g result) {
	for i := range min(len(w.Upstream), len(g.Upstream)) {
		a, b := w.Upstream[i], g.Upstream[i]
		if a.Path != b.Path {
			st["路径变了"]++
		}
		diffKeys(st, "头", headerMap(a.Header), headerMap(b.Header))
		var ba, bb map[string]json.RawMessage
		if json.Unmarshal([]byte(a.Body), &ba) != nil || json.Unmarshal([]byte(b.Body), &bb) != nil {
			if a.Body != b.Body {
				st["请求体变了（散列或不是 JSON）"]++
			}
			continue
		}
		ra, rb := map[string]string{}, map[string]string{}
		for k, v := range ba {
			ra[k] = string(v)
		}
		for k, v := range bb {
			rb[k] = string(v)
		}
		diffKeys(st, "体", ra, rb)
	}
}

// diffKeys 记 b 比 a 多了、少了、值变了的键。
func diffKeys(st map[string]int, what string, a, b map[string]string) {
	for k, v := range b {
		switch av, ok := a[k]; {
		case !ok:
			st[what+" 多 "+k]++
		case av != v:
			st[what+" 值变 "+k]++
		}
	}
	for k := range a {
		if _, ok := b[k]; !ok {
			st[what+" 少 "+k]++
		}
	}
}

func headerMap(lines []string) map[string]string {
	m := map[string]string{}
	for _, l := range lines {
		k, v, _ := strings.Cut(l, ":")
		m[k] += v
	}
	return m
}

// report 按组写对照数字（go test -v 时看得到）。
func report(t *testing.T, groups map[string]*tally) {
	names := make([]string, 0, len(groups))
	for g := range groups {
		names = append(names, g)
	}
	sort.Strings(names)
	total, same := 0, 0
	for _, g := range names {
		t.Logf("%-36s %4d 个，相同 %4d", g, groups[g].n, groups[g].same)
		total += groups[g].n
		same += groups[g].same
	}
	t.Logf("合计 %d 个，相同 %d", total, same)
}
