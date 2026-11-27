package antigravity

import (
	"sort"
	"strconv"

	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
)

// notCarried 是别家格式里“按设计不带”的字段，生成 antigravity 请求时不写、也不进丢弃清单（设计稿 9.8）。
//   - cache_control：推断上游按前缀自己管缓存，这个字段没有意义。
//   - metadata：里面的 user_id 已经变成会话键。
//   - signature、data：Claude 思考块的签名，丢块时已经按 thinking.signature 记了一条。
//   - 后面几个是 Responses 客户端（pi、Codex 命令行）每次都带的记账字段（同 codec/claude 的 exempt）：
//     存不存、要哪些附带内容、缓存键、推理摘要和回答详略的写法、输出文字的标注和概率、工具 schema 的严格模式。
var notCarried = map[string]bool{
	"cache_control": true,
	"metadata":      true,
	"signature":     true,
	"data":          true,

	"store": true, "include": true, "prompt_cache_key": true, "reasoning.summary": true, "text.verbosity": true,
	"annotations": true, "logprobs": true, "strict": true,
}

// loc 是中间格式 JSON 里的一个位置，只在真要记丢弃时才拼成字符串。
// 例子：{top: messages, i: 3, j: 0, k: -1} → messages[3].blocks[0]。
type loc struct {
	top     string // system、tools、messages；空串表示顶层
	i, j, k int    // 下标；-1 表示没有这一层
}

func at(top string, i int) loc { return loc{top: top, i: i, j: -1, k: -1} }

func (l loc) block(j int) loc   { l.j = j; return l }
func (l loc) content(k int) loc { l.k = k; return l }

// String 写成路径。j 是 messages 的 blocks 下标，k 是 tool_result.content 下标。
func (l loc) String() string {
	if l.top == "" {
		return ""
	}
	s := l.top + "[" + strconv.Itoa(l.i) + "]"
	if l.j >= 0 {
		s += ".blocks[" + strconv.Itoa(l.j) + "]"
	}
	if l.k >= 0 {
		s += ".tool_result.content[" + strconv.Itoa(l.k) + "]"
	}
	return s
}

// sub 返回 l 下面的一个字段路径。例子：messages[2].role。
func (l loc) sub(k string) string {
	if p := l.String(); p != "" {
		return p + "." + k
	}
	return k
}

// dropExt 把别家格式的附加信息记进丢弃清单。Ext[antigravity] 是本包自己的签名，不在这里处理。
// 常见的只有 cache_control（不进清单），这时不排序、不分配。
func (e *encoder) dropExt(path loc, x ir.Ext) {
	if !e.anyDrop(x) {
		return
	}
	for _, f := range sortedFormats(x) {
		if f == e.format() {
			continue
		}
		d := x[f]
		for _, k := range sortedKeys(d.Known) {
			if !notCarried[k] {
				e.drop(path.sub("ext."+string(f)+".known."+k), "delete", string(f)+"."+k, "antigravity 格式没有这个字段")
			}
		}
		for _, k := range sortedKeys(d.Unknown) {
			e.drop(path.sub("ext."+string(f)+".unknown."+k), "delete", string(f)+"."+k, "rosetta 不认识这个字段")
		}
	}
}

// anyDrop 报告 x 里有没有要进丢弃清单的字段。
func (e *encoder) anyDrop(x ir.Ext) bool {
	for f, d := range x {
		if f == e.format() {
			continue
		}
		if len(d.Unknown) > 0 {
			return true
		}
		for k := range d.Known {
			if !notCarried[k] {
				return true
			}
		}
	}
	return false
}

func sortedFormats(x ir.Ext) []llm.Format {
	fs := make([]llm.Format, 0, len(x))
	for f := range x {
		fs = append(fs, f)
	}
	sort.Slice(fs, func(i, j int) bool { return fs[i] < fs[j] })
	return fs
}

func sortedKeys[V any](m map[string]V) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}
