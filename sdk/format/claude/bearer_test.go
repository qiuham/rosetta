package claude

import (
	"testing"

	"rosetta/sdk/convert"
	"rosetta/sdk/llm/ir"
)

// Bearer 用 Authorization 槽，不用 X-Api-Key。
func TestBearerHeaders(t *testing.T) {
	o := DefaultOptions()
	raw := &convert.Req{Body: []byte(`{"model":"m","messages":[]}`)}
	out, _, err := (Bearer{}).Build(convert.NewInput[ir.Request](raw, nil), &convert.Attempt{Opts: &o, ClientFormat: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Header.Get("Authorization") != "" || !out.Header.Has("Authorization") || out.Header.Has("X-Api-Key") {
		t.Fatalf("鉴权槽不对：%v", out.Header)
	}
	if out.Header.Get("Anthropic-Version") != "2023-06-01" {
		t.Fatalf("身份头不对：%v", out.Header)
	}
}
