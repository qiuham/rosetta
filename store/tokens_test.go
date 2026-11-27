package store

import "testing"

// 缓存命中率 = 缓存读取 ÷（未缓存输入 + 缓存读取 + 缓存写入）；输出不算；没有输入时没有命中率。
func TestHitRate(t *testing.T) {
	cases := []struct {
		t    Tokens
		want float64
		ok   bool
	}{
		{Tokens{Input: 8000, CacheRead: 90000, CacheWrite: 2000, Output: 500}, 0.9, true}, // 设计稿的例子
		{Tokens{Input: 100, Output: 7}, 0, true},
		{Tokens{CacheRead: 50, CacheWrite: 50}, 0.5, true},
		{Tokens{Output: 30}, 0, false},
		{Tokens{}, 0, false},
	}
	for _, c := range cases {
		got, ok := c.t.HitRate()
		if ok != c.ok || got != c.want {
			t.Errorf("%+v：得 %v %v，要 %v %v", c.t, got, ok, c.want, c.ok)
		}
	}
	var sum Tokens
	sum.Add(Tokens{Input: 1, CacheRead: 2, CacheWrite: 3, Output: 4})
	sum.Add(Tokens{Input: 10, CacheRead: 20, CacheWrite: 30, Output: 40})
	if sum != (Tokens{Input: 11, CacheRead: 22, CacheWrite: 33, Output: 44}) {
		t.Errorf("合计：%+v", sum)
	}
}
