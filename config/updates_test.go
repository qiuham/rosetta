package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"rosetta/official"
)

// client_updates（检查更新的表，v5-detail）：没写用 official.Defaults；写了用写的；写错（方式、地址、重复、不认识的键）加载失败。
func TestClientUpdates(t *testing.T) {
	c, err := compile(t, "listen: 127.0.0.1:0\n")
	if err != nil {
		t.Fatal(err)
	}
	if got := c.UpdateSources(); len(got) != len(official.Defaults) || got[0].Client != "Claude Code" {
		t.Fatalf("没写：%+v", got)
	}
	c, err = compile(t, "client_updates:\n  - {client: Codex, kind: github, url: \"http://127.0.0.1:9/r\", prefix: rust-v}\n")
	if err != nil {
		t.Fatal(err)
	}
	if got := c.UpdateSources(); len(got) != 1 || got[0].Prefix != "rust-v" {
		t.Fatalf("写了：%+v", got)
	}
	if c, err = compile(t, "client_updates: []\n"); err != nil || len(c.UpdateSources()) != 0 {
		t.Fatalf("写成空表就不查：%v %v", err, c)
	}
	for conf, want := range map[string]string{
		"client_updates:\n  - {client: A, kind: npm, url: \"https://x\"}\n":                                                   "方式要是",
		"client_updates:\n  - {client: A, kind: json, url: \"ftp://x\"}\n":                                                    "地址要以",
		"client_updates:\n  - {client: A, kind: json, url: \"https://x\"}\n  - {client: A, kind: json, url: \"https://y\"}\n": "重复",
		"client_updates:\n  - {client: A, kind: json, url: \"https://x\", pkg: y}\n":                                          "不认识的键 pkg",
	} {
		if _, err := compile(t, conf); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q：要报“%s”，得 %v", conf, want, err)
		}
	}
}

// ReadUpdateSources（rosetta official check --save 用）：只读这一个键；没写是 Defaults。
func TestReadUpdateSources(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, File), []byte("listen: x\nclient_updates:\n  - {client: agy, kind: json, url: \"https://m\"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadUpdateSources(dir); err != nil || len(got) != 1 || got[0].Client != "agy" {
		t.Fatalf("读：%+v %v", got, err)
	}
	if err := os.WriteFile(filepath.Join(dir, File), []byte("listen: x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadUpdateSources(dir); err != nil || len(got) != len(official.Defaults) {
		t.Fatalf("没写：%+v %v", got, err)
	}
}

// SetTop、TopJSON：改顶层键只动那一段，注释、空行不动；写 null 删掉；没写时 TopJSON 是 nil。
func TestSetTop(t *testing.T) {
	out, err := SetTop([]byte(editSample), "client_updates", []byte(`[{"client":"Codex","kind":"github","url":"https://x/r","prefix":"rust-v"}]`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(out), editSample) || !strings.Contains(string(out), "client_updates:\n  - client: Codex\n") {
		t.Fatalf("加键：\n%s", out)
	}
	v, err := TopJSON(out, "client_updates")
	if list, ok := v.([]any); err != nil || !ok || len(list) != 1 {
		t.Fatalf("TopJSON：%v %v", v, err)
	}
	back, err := SetTop(out, "client_updates", []byte("null"))
	if err != nil || string(back) != editSample {
		t.Fatalf("删键要回到原文：%v\n%s", err, back)
	}
	if v, err := TopJSON(back, "client_updates"); v != nil || err != nil {
		t.Fatalf("没写时是 nil：%v %v", v, err)
	}
}
