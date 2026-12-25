package anthropic

import (
	"bytes"
	"sort"
	"strconv"
)

// billing 块里的 cch：Claude Code 在请求体写好以后，把 system[0] 里的 "cch=00000" 换成请求体的散列（Bun 的 fetch 里做，不在 JS 里）。
// 算法照 CPA（~/src-ref/CLIProxyAPI/internal/runtime/executor/claude_signing.go，说是对 2.1.220 实测的），本次核对过：
//   - 种子 0x4D659218E32A3268 在 2.1.358 的二进制里（movabs 立即数，文件偏移 29515539，指令 0x357af11）；
//   - 二进制里紧挨着的字符串是 "system":[、"model":"、"fallbacks":、"max_tokens":、"fallback_credit_token":，和 CPA 的规则对得上。
// 样本里的 cch 没法离线核对：样本的 metadata.user_id 打了码，请求体不是原文（报告“没验证的”）。
//
// 散列的输入：cch 写成 00000 的请求体，再把每一层的 "model" 字符串值清空、去掉 max_tokens、fallbacks、fallback_credit_token
// 三种成员（逗号的去法照 CPA，含它记下的“对象末尾连着几个时留下前面的逗号”）。散列是 xxHash64，取低 20 位，写成 5 位小写十六进制。

// 种子是选项 claude_code.cch_seed（官方 4d659218e32a3268）。

// signCCH 把 body 里 billing 块的 cch=00000 换成散列。body 里没有占位时原样返回。body 会被改（调用方给的是自己的副本）。
func signCCH(body []byte, at int, seed uint64) []byte {
	if at < 0 || at+5 > len(body) {
		return body
	}
	copy(body[at:at+5], "00000")
	h := cchHash(body, seed) & 0xFFFFF
	s := strconv.FormatUint(h, 16)
	for len(s) < 5 {
		s = "0" + s
	}
	copy(body[at:at+5], s)
	return body
}

// cchHash 是散列看的那份字节（见文件开头）的 xxHash64：不拼出那份字节，按段喂给散列。body 必须是合法 JSON（转换器自己写的）。
func cchHash(body []byte, seed uint64) uint64 {
	sc := cchScanner{b: body}
	sc.value(true)
	x := newXX64(seed)
	if len(sc.edits) == 0 {
		x.write(body)
		return x.sum()
	}
	sort.Slice(sc.edits, func(i, j int) bool { return sc.edits[i][0] < sc.edits[j][0] })
	last := 0
	for _, e := range sc.edits {
		if e[0] < last {
			continue
		}
		x.write(body[last:e[0]])
		last = e[1]
	}
	x.write(body[last:])
	return x.sum()
}

// cchView 是散列看的那份字节（测试用；转换器用 cchHash，不拼出来）。
func cchView(body []byte) []byte {
	sc := cchScanner{b: body}
	sc.value(true)
	sort.Slice(sc.edits, func(i, j int) bool { return sc.edits[i][0] < sc.edits[j][0] })
	out := make([]byte, 0, len(body))
	last := 0
	for _, e := range sc.edits {
		if e[0] < last {
			continue
		}
		out = append(out, body[last:e[0]]...)
		last = e[1]
	}
	return append(out, body[last:]...)
}

type cchScanner struct {
	b     []byte
	i     int
	edits [][2]int
	ms    []cchMember // 各层对象的成员，按层叠着用（里层的读完就截掉）
}

type cchMember struct {
	start, end, commaBefore, commaAfter int
	excluded                            bool
}

func (s *cchScanner) ws() {
	for s.i < len(s.b) && (s.b[s.i] == ' ' || s.b[s.i] == '\t' || s.b[s.i] == '\r' || s.b[s.i] == '\n') {
		s.i++
	}
}

func (s *cchScanner) value(collect bool) {
	s.ws()
	if s.i >= len(s.b) {
		return
	}
	switch s.b[s.i] {
	case '{':
		s.object(collect)
	case '[':
		s.array(collect)
	case '"':
		s.str()
	default:
		for s.i < len(s.b) {
			switch s.b[s.i] {
			case ',', '}', ']', ' ', '\t', '\r', '\n':
				return
			}
			s.i++
		}
	}
}

func (s *cchScanner) str() (int, int) {
	start := s.i
	s.i++
	for s.i < len(s.b) {
		k := bytes.IndexByte(s.b[s.i:], '"')
		if k < 0 {
			s.i = len(s.b)
			break
		}
		s.i += k
		bs := 0 // 引号前面连着几个反斜杠：单数时引号是转义的
		for p := s.i - 1; p > start && s.b[p] == '\\'; p-- {
			bs++
		}
		s.i++
		if bs%2 == 0 {
			return start, s.i
		}
	}
	return start, s.i
}

func (s *cchScanner) array(collect bool) {
	s.i++
	s.ws()
	if s.i < len(s.b) && s.b[s.i] == ']' {
		s.i++
		return
	}
	for s.i < len(s.b) {
		s.value(collect)
		s.ws()
		if s.i < len(s.b) && s.b[s.i] == ',' {
			s.i++
			continue
		}
		s.i++ // ']'
		return
	}
}

func (s *cchScanner) object(collect bool) {
	s.i++
	s.ws()
	if s.i < len(s.b) && s.b[s.i] == '}' {
		s.i++
		return
	}
	base := len(s.ms)
	before := -1
	for s.i < len(s.b) {
		s.ws()
		start := s.i
		ex := s.member(collect)
		end := s.i
		s.ws()
		after := -1
		if s.i < len(s.b) && s.b[s.i] == ',' {
			after = s.i
			s.i++
		}
		s.ms = append(s.ms, cchMember{start: start, end: end, commaBefore: before, commaAfter: after, excluded: ex})
		if after >= 0 {
			before = after
			continue
		}
		s.ws()
		s.i++ // '}'
		break
	}
	if collect {
		s.dropExcluded(s.ms[base:])
	}
	s.ms = s.ms[:base]
}

// member 读对象的一个成员（键、冒号、值）；返回它是不是要去掉的成员。collect 时把 "model" 的字符串值清空。
func (s *cchScanner) member(collect bool) bool {
	ks, ke := s.str()
	key := string(s.b[ks:ke])
	s.ws()
	s.i++ // ':'
	s.ws()
	ex := collect && (key == `"max_tokens"` || key == `"fallbacks"` || key == `"fallback_credit_token"`)
	if collect && key == `"model"` && s.i < len(s.b) && s.b[s.i] == '"' {
		vs, ve := s.str()
		if ve-1 > vs+1 {
			s.edits = append(s.edits, [2]int{vs + 1, ve - 1})
		}
		return false
	}
	s.value(collect && !ex)
	return ex
}

// dropExcluded 去掉连着的几个要去掉的成员（照 CPA addExcludedMemberEdits）。
func (s *cchScanner) dropExcluded(ms []cchMember) {
	for st := 0; st < len(ms); {
		if !ms[st].excluded {
			st++
			continue
		}
		en := st
		for en+1 < len(ms) && ms[en+1].excluded {
			en++
		}
		var e [2]int
		switch {
		case en+1 < len(ms):
			e = [2]int{ms[st].start, ms[en].commaAfter + 1}
		case st > 0 && en > st:
			e = [2]int{ms[st].start, ms[en].end} // 对象末尾连着几个：留下前面的逗号（CPA 记的官方行为）
		case st > 0:
			e = [2]int{ms[st].commaBefore, ms[en].end}
		default:
			e = [2]int{ms[st].start, ms[en].end}
		}
		if e[0] < e[1] {
			s.edits = append(s.edits, e)
		}
		st = en + 1
	}
}

func rotl(x uint64, r int) uint64 { return x<<r | x>>(64-r) }

func le64(b []byte) uint64 {
	return uint64(b[0]) | uint64(b[1])<<8 | uint64(b[2])<<16 | uint64(b[3])<<24 |
		uint64(b[4])<<32 | uint64(b[5])<<40 | uint64(b[6])<<48 | uint64(b[7])<<56
}

func le32(b []byte) uint32 {
	return uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16 | uint32(b[3])<<24
}

// xx64 是流式的 xxHash64（结果和 xxh64 一样）。
type xx64 struct {
	v     [4]uint64
	total uint64
	buf   [32]byte
	n     int
	seed  uint64
}

const (
	xp1 uint64 = 11400714785074694791
	xp2 uint64 = 14029467366897019727
	xp3 uint64 = 1609587929392839161
	xp4 uint64 = 9650029242287828579
	xp5 uint64 = 2870177450012600261
)

func xround(acc, in uint64) uint64 { return rotl(acc+in*xp2, 31) * xp1 }

func newXX64(seed uint64) *xx64 {
	return &xx64{v: [4]uint64{seed + xp1 + xp2, seed + xp2, seed, seed - xp1}, seed: seed}
}

func (x *xx64) stripe(b []byte) {
	x.v[0] = xround(x.v[0], le64(b[0:]))
	x.v[1] = xround(x.v[1], le64(b[8:]))
	x.v[2] = xround(x.v[2], le64(b[16:]))
	x.v[3] = xround(x.v[3], le64(b[24:]))
}

func (x *xx64) write(b []byte) {
	x.total += uint64(len(b))
	if x.n > 0 {
		k := copy(x.buf[x.n:], b)
		x.n += k
		b = b[k:]
		if x.n < 32 {
			return
		}
		x.stripe(x.buf[:])
		x.n = 0
	}
	for len(b) >= 32 {
		x.stripe(b)
		b = b[32:]
	}
	x.n = copy(x.buf[:], b)
}

func (x *xx64) sum() uint64 {
	var h uint64
	if x.total >= 32 {
		h = rotl(x.v[0], 1) + rotl(x.v[1], 7) + rotl(x.v[2], 12) + rotl(x.v[3], 18)
		for _, v := range x.v {
			h = (h^xround(0, v))*xp1 + xp4
		}
	} else {
		h = x.seed + xp5
	}
	h += x.total
	return xtail(h, x.buf[:x.n])
}

// xtail 是 xxHash64 收尾：剩下不到 32 字节的部分和最后的混合。
func xtail(h uint64, b []byte) uint64 {
	for len(b) >= 8 {
		h ^= xround(0, le64(b))
		h = rotl(h, 27)*xp1 + xp4
		b = b[8:]
	}
	if len(b) >= 4 {
		h ^= uint64(le32(b)) * xp1
		h = rotl(h, 23)*xp2 + xp3
		b = b[4:]
	}
	for _, c := range b {
		h ^= uint64(c) * xp5
		h = rotl(h, 11) * xp1
	}
	h ^= h >> 33
	h *= xp2
	h ^= h >> 29
	h *= xp3
	h ^= h >> 32
	return h
}

// xxh64 是 xxHash64（https://github.com/Cyan4973/xxHash/blob/dev/doc/xxhash_spec.md）。
func xxh64(b []byte, seed uint64) uint64 {
	const (
		p1 uint64 = 11400714785074694791
		p2 uint64 = 14029467366897019727
		p3 uint64 = 1609587929392839161
		p4 uint64 = 9650029242287828579
		p5 uint64 = 2870177450012600261
	)
	round := func(acc, in uint64) uint64 {
		acc += in * p2
		return rotl(acc, 31) * p1
	}
	merge := func(h, v uint64) uint64 {
		h ^= round(0, v)
		return h*p1 + p4
	}
	n := len(b)
	var h uint64
	if n >= 32 {
		v1, v2, v3, v4 := seed+p1+p2, seed+p2, seed, seed-p1
		for len(b) >= 32 {
			v1 = round(v1, le64(b[0:]))
			v2 = round(v2, le64(b[8:]))
			v3 = round(v3, le64(b[16:]))
			v4 = round(v4, le64(b[24:]))
			b = b[32:]
		}
		h = rotl(v1, 1) + rotl(v2, 7) + rotl(v3, 12) + rotl(v4, 18)
		h = merge(merge(merge(merge(h, v1), v2), v3), v4)
	} else {
		h = seed + p5
	}
	h += uint64(n)
	for len(b) >= 8 {
		h ^= round(0, le64(b))
		h = rotl(h, 27)*p1 + p4
		b = b[8:]
	}
	if len(b) >= 4 {
		h ^= uint64(le32(b)) * p1
		h = rotl(h, 23)*p2 + p3
		b = b[4:]
	}
	for _, c := range b {
		h ^= uint64(c) * p5
		h = rotl(h, 11) * p1
	}
	h ^= h >> 33
	h *= p2
	h ^= h >> 29
	h *= p3
	h ^= h >> 32
	return h
}
