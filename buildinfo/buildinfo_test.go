package buildinfo

import "testing"

func TestVersion(t *testing.T) {
	defer func(old string) { versionText = old }(versionText)
	for _, c := range []struct{ in, want string }{{"v0.1.0\n", "v0.1.0"}, {"", "dev"}, {" \n", "dev"}, {"dev\n", "dev"}} {
		in, want := c.in, c.want
		versionText = in
		if got := Version(); got != want {
			t.Errorf("version.txt 是 %q：得到 %q，应该是 %q", in, got, want)
		}
	}
}

// 装法：镜像里是 docker；正式版本号是 release；dev、git describe 的版本号是 source。
func TestInstall(t *testing.T) {
	defer func(old string) { versionText = old }(versionText)
	t.Setenv("ROSETTA_INSTALL", "")
	for in, want := range map[string]string{"v0.1.5": InstallRelease, "dev": InstallSource, "v0.1.5-3-g1a2b3c4": InstallSource} {
		versionText = in
		if got := Install(); got != want {
			t.Errorf("版本 %s：%s，应该是 %s", in, got, want)
		}
	}
	t.Setenv("ROSETTA_INSTALL", "docker")
	versionText = "v0.1.5"
	if got := Install(); got != InstallDocker {
		t.Errorf("镜像里：%s", got)
	}
}
