package catalog

import (
	"time"

	"rosetta/sdk/cred"
)

// Report 是一个平台的号的模型清单状态。/status 和 POST /sync 的回复里用它，rosetta sync 按它打印。
type Report struct {
	Platform string          `json:"platform"`
	Accounts []AccountReport `json:"accounts"` // 这个平台当前启用的号，按加入的先后
	Models   int             `json:"models"`   // 各号清单的并集有几个模型
}

// AccountReport 是一个账号的模型清单状态。
type AccountReport struct {
	Account   string            `json:"account"`
	Count     int               `json:"count"`            // 清单里几个模型
	FetchedAt string            `json:"fetched_at"`       // 上次拉成功的北京时间；没拉到过为空
	Error     string            `json:"error,omitempty"`  // 上次拉的错误
	Models    []cred.ModelEntry `json:"models,omitempty"` // 只有 POST /sync 的回复带
}

var beijing = time.FixedZone("北京时间", 8*3600)

// beijingTime 写成北京时间，例如 2026-11-19 22:05:31；零值写空串。
func beijingTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.In(beijing).Format(time.DateTime)
}

// Reports 是全部平台的状态，按平台名排序。withModels 为真时带每个号的完整清单。
func (c *Catalog) Reports(withModels bool) []Report {
	out := []Report{}
	for _, u := range c.ordered() {
		out = append(out, c.report(u, withModels))
	}
	return out
}

func (c *Catalog) report(u *plat, withModels bool) Report {
	r := Report{Platform: u.name, Accounts: []AccountReport{}}
	u.mu.RLock()
	defer u.mu.RUnlock()
	r.Models = len(u.slugs)
	for _, a := range c.accountsOf(u.name) {
		ar := AccountReport{Account: a.ID}
		if st := u.accounts[a.ID]; st != nil && st.Gen == a.Gen {
			ar.Count, ar.FetchedAt, ar.Error = len(st.Models), beijingTime(st.FetchedAt), st.Error
			if withModels {
				ar.Models = st.Models
			}
		}
		r.Accounts = append(r.Accounts, ar)
	}
	return r
}
