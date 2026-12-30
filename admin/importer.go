package admin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"rosetta/account"
	"rosetta/store"
)

// 批量导入（暂定名）：先预览后导入。POST /api/accounts/import/preview 解析上传的内容、认出每个号、起名、查重，
// 回预览（不写库）；用户在预览表里改名、去掉不要的，再用同样的正文调 POST /api/accounts/import 写库。
// 两个接口不存状态：导入时把上传的内容再认一遍，和预览同一个函数（plan），所以预览看到什么就写什么。
// 照 CPA 管理网页一次传几个认证文件（Cli-Proxy-API-Management-Center features/authFiles/AuthFilesPage.tsx 第 630 行、
// CLIProxyAPI internal/api/server_management.go 第 184 行 POST /auth-files）、sub2api 的账号导出导入
// （backend/internal/server/routes/admin.go 第 419 到 422 行：batch、data）。

// importSource 是上传的一份内容：文件名（贴的 JSON 写“粘贴”）和内容（base64；JSON 文件、zip 都行）。
type importSource struct {
	Name string `json:"name"`
	Data []byte `json:"data"` // encoding/json 按 base64 读
}

// importBody 是预览和导入两个接口的正文。
// platform 是加号对话框里选的平台：只给 rosetta 自己的凭据用（它不写平台），CPA、sub2api 的号按内容认平台。
// names 是用户在预览表里改的名字（键是预览的 key）；skip 是用户去掉的号（预览的 key）。
// 例：{"platform":"openai","sources":[{"name":"auths.zip","data":"UEsDB…"}],"names":{"auths.zip/claude-a.json":"cc01"},"skip":[]}。
type importBody struct {
	Platform string            `json:"platform"`
	Sources  []importSource    `json:"sources"`
	Names    map[string]string `json:"names"`
	Skip     []string          `json:"skip"`
}

// 每个号的结果。预览里是“会怎么做”，导入后是“做了什么”（写库失败的改成 fail）。
const (
	actionAdd    = "add"    // 新号
	actionUpdate = "update" // 认出是已有的号（照重复登录的规矩），只换令牌
	actionSkip   = "skip"   // 跳过：用户去掉的、这次上传里重复的、已有同一个 key 的、zip 里不是 .json 的
	actionFail   = "fail"   // 失败：认不出、缺令牌、没有对应的平台、名字不合规矩、设置查不过
)

// importRow 是预览表、结果表的一行。不含令牌。
// 例：{"key":"auths.zip/claude-a.json","format":"cpa","platform":"anthropic","auth":"oauth","name":"claude-a",
// "email":"a@example.com","action":"add","account":"claude-a","carried":[{"from":"proxy_url","to":"proxy"}],
// "dropped":[{"field":"prefix","reason":"rosetta 不按模型名前缀挑号"}]}。
type importRow struct {
	Key      string    `json:"key"`
	Format   string    `json:"format"`   // rosetta、cpa、sub2api；认不出时为空
	Platform string    `json:"platform"` // 认不出时为空
	Auth     string    `json:"auth"`
	Name     string    `json:"name"` // 新号的名字（能改）；更新时是已有的号
	Email    string    `json:"email"`
	Action   string    `json:"action"`
	Account  string    `json:"account"` // 新号的名字或被更新的号
	Reason   string    `json:"reason,omitempty"`
	Carried  []carried `json:"carried"`
	Dropped  []dropped `json:"dropped"`
	// Renamed 为真表示名字不是原名：原名不合规矩换了字，或重名加了后缀。
	Renamed bool `json:"renamed"`
}

type importReply struct {
	Rows []importRow `json:"rows"`
}

// maxImport 是正文的上限：16 MB（base64 以后的 zip、几十个凭据文件）。
const maxImport = 16 << 20

func (a *Admin) readImport(w http.ResponseWriter, r *http.Request) (importBody, bool) {
	var b importBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxImport)).Decode(&b); err != nil {
		writeError(w, http.StatusBadRequest, `正文要是 JSON：{"platform", "sources": [{"name", "data"}], "names", "skip"}（最大 16 MB）`)
		return b, false
	}
	if len(b.Sources) == 0 {
		writeError(w, http.StatusBadRequest, "请至少选择一个文件或粘贴 JSON")
		return b, false
	}
	return b, true
}

// previewImport 是 POST /api/accounts/import/preview：认出每个号，回预览，不写库。
func (a *Admin) previewImport(w http.ResponseWriter, r *http.Request) {
	b, ok := a.readImport(w, r)
	if !ok {
		return
	}
	_, rows, err := a.plan(r.Context(), b)
	if err != nil {
		a.storeError(w, "导入", err)
		return
	}
	writeJSON(w, http.StatusOK, importReply{Rows: rows})
}

// importAccounts 是 POST /api/accounts/import：和预览同样认一遍，再一个一个写库。回每个号的结果（回 200）。
// 新号用 Deps.AddAccount（和 rosetta account add 同一套检查）；已有的号用 Deps.Relogin（只换令牌和身份，别的设置不动，
// 同网页重新登录）。
func (a *Admin) importAccounts(w http.ResponseWriter, r *http.Request) {
	b, ok := a.readImport(w, r)
	if !ok {
		return
	}
	items, rows, err := a.plan(r.Context(), b)
	if err != nil {
		a.storeError(w, "导入", err)
		return
	}
	n := 0
	for i := range rows {
		row, it := &rows[i], items[i]
		switch row.Action {
		case actionAdd:
			it.Acct.ID = row.Account
			err = a.d.AddAccount(r.Context(), it.Acct, it.Cred, false)
		case actionUpdate:
			err = a.d.Relogin(r.Context(), row.Account, it.Acct.InferenceSlot, it.Cred)
		default:
			continue
		}
		if err != nil {
			row.Action, row.Reason = actionFail, err.Error()
			continue
		}
		n++
	}
	a.d.Log.Info("批量导入", "rows", len(rows), "written", n)
	writeJSON(w, http.StatusOK, importReply{Rows: rows})
}

// plan 认出上传的每个号，定每个号怎么做（rows 和 items 一一对应）：
//  1. 用户去掉的、zip 里不是 .json 的：跳过；认不出、缺令牌的：失败。
//  2. 登录号先按身份找已有的号（同一个平台，邮箱相同、账号编号和组织不冲突，sameAccount，同网页重新登录）：找到就更新；
//     和这次上传里前面的号是同一个号的跳过。API key 号：同一个平台里已有同一个 key 的跳过。
//  3. 新号起名：用户改过的用用户的；否则原名换掉不许的字，和已有的号、前面的新号重名时加 -2、-3……
//  4. 新号和加号同一套检查（Deps.CheckNew）。带过来的设置查不过的，不带它（列进“没带过来的字段”）再查；别的问题算失败。
func (a *Admin) plan(ctx context.Context, b importBody) ([]importItem, []importRow, error) {
	var items []importItem
	for _, s := range b.Sources {
		name := strings.TrimSpace(s.Name)
		if name == "" {
			name = "粘贴"
		}
		items = append(items, parseSource(name, s.Data, b.Platform)...)
	}
	uniqueKeys(items)
	p := planner{a: a, b: b, creds: map[string]store.Credential{}, taken: map[string]bool{}}
	var err error
	if p.accts, err = a.d.Store.Accounts(ctx); err != nil {
		return nil, nil, err
	}
	for _, x := range p.accts {
		p.taken[x.ID] = true
		if c, err := a.d.Store.Credential(ctx, x.ID, x.InferenceSlot); err == nil {
			p.creds[x.ID] = c
		}
	}
	rows := make([]importRow, len(items))
	for i := range items {
		if err := p.decide(ctx, items, rows, i); err != nil {
			return nil, nil, err
		}
	}
	return items, rows, nil
}

// planner 是 plan 用的库里现有的号：号、凭据、已经用了的名字（新号定了名字也记进来）。
type planner struct {
	a     *Admin
	b     importBody
	accts []store.Account
	creds map[string]store.Credential
	taken map[string]bool
}

// decide 定第 i 个号怎么做，写进 rows[i]。
func (p *planner) decide(ctx context.Context, items []importItem, rows []importRow, i int) error {
	it, row := &items[i], &rows[i]
	if it.Skip == "" && it.Fail == "" {
		it.Fail = p.a.fitPlatform(it)
	}
	*row = importRow{Key: it.Key, Format: it.Format, Platform: it.Acct.Platform, Auth: string(it.Acct.Auth), Email: it.Cred.Email,
		Carried: []carried{}, Dropped: []dropped{}}
	switch {
	case it.Skip != "":
		row.Action, row.Reason = actionSkip, it.Skip
		return nil
	case it.Fail != "":
		row.Action, row.Reason = actionFail, it.Fail
		return nil
	case slices.Contains(p.b.Skip, it.Key):
		row.Action, row.Reason = actionSkip, "未选择"
		return nil
	}
	if who, why := existing(it, p.accts, p.creds); who != "" {
		row.Name, row.Account = who, who
		if why == actionUpdate {
			for _, x := range p.accts {
				if x.ID == who {
					it.Acct.InferenceSlot = x.InferenceSlot
					break
				}
			}
			row.Action = actionUpdate
			row.Dropped = append(row.Dropped, settingsOf(it, "已有账号只更新凭证")...)
		} else {
			row.Action, row.Reason = actionSkip, why
		}
		return nil
	}
	if who := sameInBatch(items[:i], rows[:i], it); who != "" {
		row.Action, row.Reason = actionSkip, "与 "+who+" 是同一账号"
		return nil
	}
	return p.addNew(ctx, it, row)
}

// fitPlatform 查认出的平台在本程序里、收这种认证方式，返回不能导入的原因（能导入是空串）；再按平台补格式：
// 只有一种格式的平台不写；sub2api 的格式平台没有时用平台的第一种。
func (a *Admin) fitPlatform(it *importItem) string {
	d, ok := a.typeDoc(KindPlatform, it.Acct.Platform)
	switch {
	case !ok:
		return "暂不支持平台 " + it.Acct.Platform
	case !slices.Contains(d.Auths, it.Acct.Auth):
		return fmt.Sprintf("平台 %s 不支持 %s 账号", d.Title, it.Acct.Auth)
	case len(d.Formats) == 1:
		it.Acct.Format = ""
	case it.Format == formatSub2api && len(d.Formats) > 1 && !slices.Contains(d.Formats, it.Acct.Format):
		it.Acct.Format = d.Formats[0]
	}
	return ""
}

// addNew 给新号起名、查一遍（checkImport），过了记成 add。
func (p *planner) addNew(ctx context.Context, it *importItem, row *importRow) error {
	if n, ok := p.b.Names[it.Key]; ok {
		row.Name = strings.TrimSpace(n)
		if p.taken[row.Name] {
			row.Action, row.Reason = actionFail, "名称 "+row.Name+" 已存在"
			return nil
		}
	} else {
		row.Name = freeName(cleanName(it.Name), it.Acct.Platform, p.taken)
		row.Renamed = row.Name != it.Name
	}
	problems, err := p.a.checkImport(ctx, row.Name, it)
	if err != nil {
		return err
	}
	row.Carried = append(row.Carried, it.Carried...)
	row.Dropped = append(row.Dropped, it.Dropped...)
	if len(problems) > 0 {
		row.Action, row.Reason = actionFail, joinProblems(problems)
		return nil
	}
	p.taken[row.Name] = true
	row.Action, row.Account = actionAdd, row.Name
	return nil
}

// existing 找这个号在库里是不是已经有了。登录号按身份认（sameAccount），回号名和 actionUpdate；
// API key 号同一个平台里已有同一个 key，回号名和跳过的原因。都不是回空串。
func existing(it *importItem, accts []store.Account, creds map[string]store.Credential) (string, string) {
	for _, x := range accts {
		if x.Platform != it.Acct.Platform || (x.Auth == account.AuthAPIKey) != (it.Acct.Auth == account.AuthAPIKey) {
			continue
		}
		c, ok := creds[x.ID]
		switch {
		case !ok:
		case it.Acct.Auth == account.AuthAPIKey && c.AccessToken == it.Cred.AccessToken:
			return x.ID, "已有相同 API Key 的账号 " + x.ID
		case it.Acct.Auth != account.AuthAPIKey && sameAccount(c, it.Cred):
			return x.ID, actionUpdate
		}
	}
	return "", ""
}

// sameInBatch 找这次上传里前面要新加的号有没有和 it 是同一个号（同一个平台；登录号身份相同，API key 号 key 相同），回它的名字。
func sameInBatch(prev []importItem, rows []importRow, it *importItem) string {
	for i, p := range prev {
		if rows[i].Action != actionAdd || p.Acct.Platform != it.Acct.Platform || p.Acct.Auth != it.Acct.Auth {
			continue
		}
		if it.Acct.Auth == account.AuthAPIKey && p.Cred.AccessToken == it.Cred.AccessToken ||
			it.Acct.Auth != account.AuthAPIKey && sameAccount(p.Cred, it.Cred) {
			return rows[i].Account
		}
	}
	return ""
}

// checkImport 查要新加的号（Deps.CheckNew）。带过来的设置查不过时去掉它、列进 Dropped，再查一次；回剩下的问题。
func (a *Admin) checkImport(ctx context.Context, name string, it *importItem) ([]Problem, error) {
	for range 4 { // 带过来的设置最多 6 项，每次至少去掉一项；4 次后还有问题就报
		x := it.Acct
		x.ID = name
		ps, err := a.d.CheckNew(ctx, x, false)
		if err != nil {
			return nil, err
		}
		var rest []Problem
		dropAny := false
		for _, p := range ps {
			if dropSetting(it, p) {
				dropAny = true
			} else {
				rest = append(rest, p)
			}
		}
		if !dropAny {
			return rest, nil
		}
	}
	return nil, fmt.Errorf("导入 %s：设置查了 4 次还有问题", it.Key)
}

// dropSetting 把查不过的那一项带过来的设置去掉（号上清空），原字段列进 Dropped。没有对应的带过来的设置回 false。
func dropSetting(it *importItem, p Problem) bool {
	hit := false
	kept := it.Carried[:0]
	for _, c := range it.Carried {
		if c.To != p.Field {
			kept = append(kept, c)
			continue
		}
		hit = true
		it.Dropped = append(it.Dropped, dropped{Field: c.From, Reason: p.Message})
	}
	it.Carried = kept
	if !hit {
		return false
	}
	switch p.Field {
	case "proxy":
		it.Acct.Proxy = ""
	case "headers":
		it.Acct.Headers = nil
	case "options":
		it.Acct.Options = ""
	case "note":
		it.Acct.Note = ""
	case "max_concurrency":
		it.Acct.MaxConcurrency = 0
	}
	return true
}

// settingsOf 是带过来的设置都改成“没带过来”（已有的号只换令牌，原因写 why）。
func settingsOf(it *importItem, why string) []dropped {
	out := []dropped{}
	for _, c := range it.Carried {
		out = append(out, dropped{Field: c.From, Reason: why})
	}
	return append(out, it.Dropped...)
}

// freeName 起一个没人用的名字：base 空时用平台名；重名时加 -2、-3……
func freeName(base, platform string, taken map[string]bool) string {
	if base == "" {
		base = platform
	}
	if !taken[base] {
		return base
	}
	for i := 2; ; i++ {
		if n := fmt.Sprintf("%s-%d", base, i); !taken[n] {
			return n
		}
	}
}

// uniqueKeys 让每个号的 key 唯一：同名的文件传了两次时，后面的加“ (2)”。
func uniqueKeys(items []importItem) {
	seen := map[string]int{}
	for i := range items {
		k := items[i].Key
		seen[k]++
		if seen[k] > 1 {
			items[i].Key = fmt.Sprintf("%s (%d)", k, seen[k])
		}
	}
}

func joinProblems(ps []Problem) string {
	ms := make([]string, len(ps))
	for i, p := range ps {
		ms[i] = p.Message
	}
	return strings.Join(ms, "；")
}
