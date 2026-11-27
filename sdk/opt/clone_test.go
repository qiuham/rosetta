package opt

import "testing"

// 映射按键合并：解到新的一份上，默认值里的映射不变（以前插件设置写一次 model_map 就改了转换器的默认值）。
func TestLoadKeepsDefaultMaps(t *testing.T) {
	type inner struct {
		M map[string]string `yaml:"m"`
	}
	type withMap struct {
		M     map[string]string `yaml:"m"`
		Inner inner             `yaml:"inner"`
	}
	def := withMap{M: map[string]string{"a": "1"}, Inner: inner{M: map[string]string{"x": "1"}}}
	got, err := Load(def, []byte("m: {b: '2'}\ninner: {m: {y: '2'}}"))
	if err != nil {
		t.Fatal(err)
	}
	if len(got.M) != 2 || len(got.Inner.M) != 2 {
		t.Fatalf("合并以后：%v %v", got.M, got.Inner.M)
	}
	if len(def.M) != 1 || len(def.Inner.M) != 1 {
		t.Errorf("默认值的映射被改了：%v %v", def.M, def.Inner.M)
	}
}
