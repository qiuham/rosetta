package official

import "testing"

func TestVersions(t *testing.T) {
	for _, v := range []string{"0.171.0", "1.0.10"} {
		if !ValidVersion(v) {
			t.Errorf("%s 应该合法", v)
		}
	}
	for _, v := range []string{"", "0.171", "v0.171.0", "0.171.0-alpha.1", "0.a.0", "0.171.0.1"} {
		if ValidVersion(v) {
			t.Errorf("%s 不该合法", v)
		}
	}
	cases := []struct {
		a, b string
		want int
	}{{"0.171.0", "0.146.0", 1}, {"0.99.0", "0.146.0", -1}, {"1.0.0", "1.0.0", 0}, {"0.10.1", "0.10.0", 1}}
	for _, c := range cases {
		if got := CompareVersions(c.a, c.b); got != c.want {
			t.Errorf("CompareVersions(%s, %s) = %d，要 %d", c.a, c.b, got, c.want)
		}
	}
}
