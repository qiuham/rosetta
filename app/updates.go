package app

import (
	"context"
	"net/http"
	"time"

	"rosetta/admin"
	"rosetta/config"
	"rosetta/official"
)

// updateTimeout 是检查更新查一家发布渠道的上限（同 rosetta official check）。
const updateTimeout = 30 * time.Second

// updateDeps 是管理网页的检查更新（admin/updates.go）：按当前配置的 client_updates 查（和 rosetta official check 同一个
// official.Check，只是不读本机版本），结果存进配置目录（official.Save），插件卡片读它（officialOf）。
func updateDeps(cur func() *config.Config, now func() time.Time) *admin.UpdateDeps {
	if now == nil {
		now = time.Now
	}
	schema, err := admin.SourceSchema(official.Defaults)
	if err != nil {
		panic(err) // official.Source 的标签写错了，编不进程序
	}
	return &admin.UpdateDeps{
		Schema:   schema,
		Defaults: official.Defaults,
		Check: func(ctx context.Context) ([]admin.UpdateRow, error) {
			cfg := cur()
			rows := official.Check(ctx, cfg.UpdateSources(), official.Deps{HTTP: &http.Client{Timeout: updateTimeout}, Ours: ClientVersion})
			if err := official.Save(cfg.Dir, rows, now()); err != nil {
				return nil, err
			}
			out := make([]admin.UpdateRow, 0, len(rows))
			for _, r := range rows {
				out = append(out, admin.UpdateRow{Client: r.Name, Ours: r.Ours, Latest: r.Latest, Error: r.LatestErr})
			}
			return out, nil
		},
		Last: func() (string, map[string]admin.UpdateRow) {
			s := official.Load(cur().Dir)
			out := map[string]admin.UpdateRow{}
			for name, c := range s.Clients {
				out[name] = admin.UpdateRow{Client: name, Ours: ClientVersion(name), Latest: c.Latest, Error: c.Error}
			}
			return s.CheckedAt, out
		},
	}
}
