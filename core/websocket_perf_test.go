package core

import (
	"bytes"
	"compress/flate"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestWSDeflateLevels 量 permessage-deflate 压一条大消息的时间和大小（ROSETTA_PERF=1 才跑；输入 ROSETTA_WS_IN 指定的目录里的 *.json）。
func TestWSDeflateLevels(t *testing.T) {
	dir := os.Getenv("ROSETTA_WS_IN")
	if os.Getenv("ROSETTA_PERF") != "1" || dir == "" {
		t.Skip("ROSETTA_PERF=1 和 ROSETTA_WS_IN 才跑")
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*.json"))
	var in [][]byte
	total := 0
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		in = append(in, b)
		total += len(b)
	}
	for _, lv := range []int{flate.BestSpeed, 3, flate.DefaultCompression} {
		var buf bytes.Buffer
		w, _ := flate.NewWriter(&buf, lv)
		out := 0
		t0 := time.Now()
		for _, b := range in {
			buf.Reset()
			w.Reset(&buf)
			_, _ = w.Write(b)
			_ = w.Flush()
			out += buf.Len()
		}
		d := time.Since(t0)
		t.Logf("级别 %d：%d 条 %d 字节 → %d 字节（%.0f%%），每条 %.0f 微秒", lv, len(in), total, out, 100*float64(out)/float64(total),
			float64(d.Microseconds())/float64(len(in)))
	}
}
