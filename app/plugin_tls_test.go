package app

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"rosetta/config"
	"rosetta/conv/antigravity"
	"rosetta/core"
	"rosetta/sdk/cred"
	"rosetta/testsupport/fakeag"
	"rosetta/testsupport/pluginids"
)

// accountSettings（执行器读的插件选项；Google 刷新令牌用其中的 tls）：没写时是 antigravity 第 1 层的档案（和主请求同一份），
// 插件设置改了就是改过的，tls: null 时是 nil（Go 标准库）；插件不在本程序里时没有选项（执行器用默认值）。
func TestPluginTLS(t *testing.T) {
	for _, c := range []struct {
		options string
		want    *core.TLSProfile
	}{
		{"{}", antigravity.Defaults().TLS},
		{"{tls: {cipher_suites: [0x1301, 0x1302]}}", func() *core.TLSProfile {
			p := antigravity.Defaults().TLS.Clone()
			p.CipherSuites = []uint16{0x1301, 0x1302}
			return p
		}()},
		{"{tls: null}", nil},
	} {
		dir := t.TempDir()
		for name, body := range map[string]string{
			"resources/agy/1.5.18/prompt.json": fakeag.Prompt,
			"rosetta.yaml": "listen: 127.0.0.1:0\ndatabase: data/rosetta.db\nplugin_settings:\n" +
				"  google: " + c.options + "\n",
		} {
			if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		pluginids.Seed(t, dir)
		l, err := config.NewLoader(dir, Wiring, checkOptions, nil)
		if err != nil {
			t.Fatal(err)
		}
		o, ok := newAccountSettings(l.Current, pluginids.Google, nil).of(cred.Account{}).(*antigravity.Options)
		if !ok || !reflect.DeepEqual(o.TLS, c.want) {
			t.Errorf("options %s：取到 %v，档案对 %v", c.options, ok, ok && reflect.DeepEqual(o.TLS, c.want))
		}
		if o := newAccountSettings(l.Current, "nope", nil).of(cred.Account{}); o != nil {
			t.Error("插件不在本程序里时没有选项")
		}
	}
}
