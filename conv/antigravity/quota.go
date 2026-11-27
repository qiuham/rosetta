package antigravity

import (
	"encoding/json"
	"math"
	"strconv"
	"time"

	"rosetta/sdk/jsonw"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/plugin"
)

// 查额度（请求类别 llm.ClassQuotaQuery：管理员在号卡片上点“查额度”，app/probe.go）。
//
// 照 agy 1.5.16 发的 POST /v1internal:retrieveUserQuotaSummary（样本 tui-unset/two-turn/side/006、020、022，
// p-unset、refresh 里也有）：HTTP/1.1，头和对话请求一样（Host、User-Agent、Content-Length、Authorization、Content-Type、
// Accept-Encoding，header()），请求体 {"project":"<项目编号>"}。地址是节点地址（同对话）。CPA 管理网页查的也是它
// （src/utils/quota/constants.ts 第 69 到 71 行）。
//
// 回复（样本 side/006 的 resp.body）：
//
//	{"groups":[{"displayName":"Gemini Models","buckets":[
//	  {"bucketId":"gemini-weekly","window":"weekly","resetTime":"2026-12-01T04:49:33Z","remainingFraction":0.99869},
//	  {"bucketId":"gemini-5h","window":"5h","resetTime":"2026-11-24T22:09:36Z","remainingFraction":0.995}]},
//	 {"displayName":"Claude and GPT models","buckets":[…]}]}
//
// 每组每个 bucket 一个窗口：窗口名 google.<bucketId>，管 displayName 那组模型，已用 = (1 − remainingFraction) × 100%，
// 窗口长度按 window（5h、daily、weekly、monthly，照 CPA builders.ts antigravityPeriodHours、labels.ts BUCKET_WINDOW_KEYS；
// 别的写 0）。没有 remainingFraction 的 bucket 跳过（同 CPA buildAntigravityQuotaGroups）。没有 displayName 的组叫
// “Quota Group N”（同 CPA）。

// quotaRequest 组装查额度的请求。
func quotaRequest(o *Options, project string, client plugin.Header, now time.Time) (*plugin.OutRequest, plugin.UpstreamReader[ir.Event]) {
	body := append(jsonw.AppendQuoted([]byte(`{"project":`), project), '}')
	return &plugin.OutRequest{Transport: plugin.TransportHTTP, Method: "POST", Path: o.Agy.QuotaPath,
		Header: header(o, client), Body: body, TLS: o.TLS}, &quotaReader{o: o, now: now}
}

// quotaReader 读查额度的回复：整个回复体一个事件，读出额度窗口交成计量。
type quotaReader struct {
	o   *Options
	now time.Time
}

// ReadHead 见 plugin.UpstreamReader：整个回复体算一个事件（Framer 为 nil）。
func (r *quotaReader) ReadHead(int, plugin.Header) plugin.Head { return plugin.Head{} }

// Feed 见 plugin.UpstreamReader。回复写不成 JSON 时一个窗口也不交。
func (r *quotaReader) Feed(ev plugin.RawEvent, out *plugin.Step[ir.Event]) {
	out.Meter = summaryMeters(out.Meter, ev.Frame)
	out.Flush = true
}

// Finish 见 plugin.UpstreamReader。
func (r *quotaReader) Finish(*plugin.Step[ir.Event]) bool { return true }

// Classify 见 plugin.UpstreamReader：同对话请求的错误表。
func (r *quotaReader) Classify(e *plugin.ErrReply) plugin.Verdict {
	info := parseError(e.Status, e.Body)
	return plugin.Verdict{Signal: classify(e.Status, e.Header, e.Body, r.o, r.now, nil),
		Failure: plugin.Failure{Status: info.Status, Code: string(info.Type), Message: info.Message, Detail: info}}
}

// summaryMeters 读 retrieveUserQuotaSummary 的回复体 b（见文件开头），把窗口接在 ms 后面。
func summaryMeters(ms []plugin.Meter, b []byte) []plugin.Meter {
	var v struct {
		Groups []struct {
			DisplayName string `json:"displayName"`
			Buckets     []struct {
				BucketID          string   `json:"bucketId"`
				Window            string   `json:"window"`
				ResetTime         string   `json:"resetTime"`
				RemainingFraction *float64 `json:"remainingFraction"`
			} `json:"buckets"`
		} `json:"groups"`
	}
	if json.Unmarshal(b, &v) != nil {
		return ms
	}
	for gi, g := range v.Groups {
		scope := g.DisplayName
		if scope == "" {
			scope = "Quota Group " + strconv.Itoa(gi+1)
		}
		for bi, bk := range g.Buckets {
			if bk.RemainingFraction == nil {
				continue
			}
			id := bk.BucketID
			if id == "" {
				id = strconv.Itoa(gi+1) + "-" + strconv.Itoa(bi+1)
			}
			ms = llm.AppendQuota(ms, "google."+id, llm.QuotaWindow{Scope: scope, Minutes: windowMinutes(bk.Window),
				UsedPercent: UsedPercent(*bk.RemainingFraction), ResetAt: ResetUnix(bk.ResetTime)})
		}
	}
	return ms
}

// windowMinutes 是 bucket 的 window 换成的窗口长度（分钟）：5h 300、daily 1440、weekly 10080、monthly 43200（30 天）；
// 认不出的是 0（不知道）。写法照 CPA（见文件开头）。
func windowMinutes(w string) int {
	switch w {
	case "5h", "five-hour", "five_hour":
		return 300
	case "daily", "day":
		return 1440
	case "weekly", "week":
		return 10080
	case "monthly", "month":
		return 43200
	}
	return 0
}

// UsedPercent 是剩余比例（0–1）换成的已用百分比，保留 3 位小数（同计量的精度），例 0.995 → 0.5、0.8 → 20。
func UsedPercent(remaining float64) float64 {
	return math.Round((1-min(max(remaining, 0), 1))*100*1000) / 1000
}

// ResetUnix 是 RFC 3339 的重置时刻换成的 Unix 秒；空或写不成时刻时是 0（不知道）。
func ResetUnix(s string) int64 {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return 0
	}
	return t.Unix()
}
