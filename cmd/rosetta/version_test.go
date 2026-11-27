package main

import "testing"

func TestVersion(t *testing.T) {
	defer func(old string) { versionText = old }(versionText)
	for _, c := range []struct{ in, want string }{{"v0.1.0\n", "v0.1.0"}, {"", "dev"}, {" \n", "dev"}, {"dev\n", "dev"}} {
		in, want := c.in, c.want
		versionText = in
		if got := version(); got != want {
			t.Errorf("version.txt 是 %q：得到 %q，应该是 %q", in, got, want)
		}
	}
}
