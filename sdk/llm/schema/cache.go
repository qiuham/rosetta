package schema

import (
	"bytes"
	"hash/maphash"
	"sync"
)

// Cache 按原文缓存一种工具 schema 整理的结果（docs/host.md 17.5）。转换器不许用 sync，缓存放在这一层。
// 缓存只省时间，不改结果：同一个客户端每次请求带的工具定义一样，命中时只花一次哈希、一次比较。
//   - 键：原文的 maphash 64 位哈希（进程内固定种子）。命中后再用 bytes.Equal 比一遍原文，哈希撞了也不会错。
//   - 值：整理好的字节，或“不用改”（结果就是原文本身，不复制）。不可变，多个请求共享。
//   - 原文复制一份存：不引用请求体，免得一个小 schema 拖住整个请求体不释放。
//   - 上限：分新旧两代，每代最多 512 条、原文加结果合计 4 MB。新的一代满了，旧的一代整个丢掉，新的变旧的。
//     旧的一代里命中的条目搬回新的一代。所以常用的条目一直留着，不会因为一次满了全部没命中。单条超过一代上限的不放。
//   - 锁保护，并发安全。比较原文在锁外做（条目不可变）。
type Cache struct {
	seed     maphash.Seed
	mu       sync.Mutex
	cur, old generation
}

const (
	genEntries = 512
	genBytes   = 4 << 20
)

type generation struct {
	m     map[uint64]entry
	bytes int
}

type entry struct {
	raw  []byte
	out  []byte
	same bool // 不用改：结果就是原文
}

func (e entry) size() int { return len(e.raw) + len(e.out) }

// NewCache 建一个空缓存。
func NewCache() *Cache {
	return &Cache{seed: maphash.MakeSeed(), cur: generation{m: map[uint64]entry{}}}
}

// Do 返回 raw 整理后的结果：缓存里有就直接给；没有就调 f 算一次放进去。f 返回 same 为真表示不用改，结果就是 raw 本身。
func (c *Cache) Do(raw []byte, f func(raw []byte) (out []byte, same bool)) []byte {
	h := maphash.Bytes(c.seed, raw)
	if e, ok := c.get(h, raw); ok {
		if e.same {
			return raw
		}
		return e.out
	}
	out, same := f(raw)
	c.put(h, entry{raw: bytes.Clone(raw), out: out, same: same})
	if same {
		return raw
	}
	return out
}

// get 查缓存。旧的一代里命中的搬回新的一代。
func (c *Cache) get(h uint64, raw []byte) (entry, bool) {
	c.mu.Lock()
	e, ok := c.cur.m[h]
	if !ok {
		if e, ok = c.old.m[h]; ok && bytes.Equal(e.raw, raw) {
			delete(c.old.m, h)
			c.old.bytes -= e.size()
			c.add(h, e)
		}
	}
	c.mu.Unlock()
	if !ok || !bytes.Equal(e.raw, raw) {
		return entry{}, false
	}
	return e, true
}

func (c *Cache) put(h uint64, e entry) {
	if e.size() > genBytes {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.add(h, e)
}

// add 放进新的一代；满了先换代。调用方持锁。
func (c *Cache) add(h uint64, e entry) {
	if old, ok := c.cur.m[h]; ok {
		c.cur.bytes -= old.size()
		delete(c.cur.m, h)
	}
	if len(c.cur.m) >= genEntries || c.cur.bytes+e.size() > genBytes {
		c.old = c.cur
		c.cur = generation{m: make(map[uint64]entry, genEntries)}
	}
	c.cur.m[h] = e
	c.cur.bytes += e.size()
}

// gemini 缓存 Gemini 的清洗结果。两份：[0] 保留多支的 anyOf，[1] 只留一支（oneBranch；结果不同）。
var gemini = [2]*Cache{NewCache(), NewCache()}
