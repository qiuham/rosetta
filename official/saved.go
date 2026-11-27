package official

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

// File 是检查结果存的文件名（在配置目录里）。
const File = ".official-check.json"

// Saved 是上一次检查的结果：什么时候查的，每个客户端查到的最新版（或失败的原因）。
// 例：{"checked_at":"2026-11-27T10:00:00+08:00","clients":{"Claude Code":{"latest":"2.1.332"},"agy":{"error":"回 404"}}}。
type Saved struct {
	CheckedAt string                 `json:"checked_at"`
	Clients   map[string]SavedClient `json:"clients"`
}

// SavedClient 是一个客户端的结果。
type SavedClient struct {
	Latest string `json:"latest,omitempty"`
	Error  string `json:"error,omitempty"`
}

// Save 把 rows 存进 <dir>/.official-check.json。
func Save(dir string, rows []Row, at time.Time) error {
	s := Saved{CheckedAt: at.Format(time.RFC3339), Clients: map[string]SavedClient{}}
	for _, r := range rows {
		s.Clients[r.Name] = SavedClient{Latest: r.Latest, Error: r.LatestErr}
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, File), append(b, '\n'), 0o644)
}

// Load 读 <dir>/.official-check.json；没查过、读不了时是空的（Clients 不是 nil）。
func Load(dir string) Saved {
	s := Saved{}
	if b, err := os.ReadFile(filepath.Join(dir, File)); err == nil {
		_ = json.Unmarshal(b, &s)
	}
	if s.Clients == nil {
		s.Clients = map[string]SavedClient{}
	}
	return s
}
