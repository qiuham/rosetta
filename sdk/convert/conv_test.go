package convert

import (
	"errors"
	"testing"
)

func TestInputRequestBoundaries(t *testing.T) {
	t.Run("nil decoder", func(t *testing.T) {
		in := NewInput[int](&Req{}, nil)
		if m, err := in.Request(); err == nil || m != nil {
			t.Fatalf("要报没有中间值：%v %v", m, err)
		}
	})
	t.Run("nil preset", func(t *testing.T) {
		in := MidInput[int](&Req{}, nil)
		if m, err := in.Request(); err == nil || m != nil {
			t.Fatalf("要报没有中间值：%v %v", m, err)
		}
	})
	t.Run("decode returns nil", func(t *testing.T) {
		in := NewInput[int](&Req{}, func() (*int, error) { return nil, nil })
		if m, err := in.Request(); err == nil || m != nil {
			t.Fatalf("要报没有中间值：%v %v", m, err)
		}
	})
	t.Run("error cached once", func(t *testing.T) {
		var n int
		want := errors.New("bad")
		in := NewInput[int](&Req{}, func() (*int, error) { n++; return nil, want })
		for range 3 {
			if _, err := in.Request(); !errors.Is(err, want) {
				t.Fatalf("err=%v", err)
			}
		}
		if n != 1 {
			t.Fatalf("decode 调了 %d 次", n)
		}
	})
	t.Run("success cached once", func(t *testing.T) {
		var n int
		v := 5
		in := NewInput[int](&Req{}, func() (*int, error) { n++; return &v, nil })
		a, err := in.Request()
		b, err2 := in.Request()
		if err != nil || err2 != nil || a != b || *a != 5 || n != 1 {
			t.Fatalf("a=%v b=%v err=%v %v n=%d", a, b, err, err2, n)
		}
	})
	t.Run("preset does not decode", func(t *testing.T) {
		var n int
		v := 3
		in := MidInput[int](&Req{}, &v)
		_ = NewInput[int](&Req{}, func() (*int, error) { n++; return &v, nil })
		m, err := in.Request()
		if err != nil || *m != 3 || n != 0 {
			t.Fatalf("m=%v err=%v n=%d", m, err, n)
		}
	})
}
