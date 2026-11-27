package cred

import "net/http"

// MergeHeaders 叠出执行器自己发的请求（拉模型清单、取资料等）的头，后写的盖前面的：
//
//	① 执行器的默认身份档案 profile
//	② 号的头（Account.Headers）
//	③ 执行器的固定头（令牌、账号编号等），由执行器拿到结果后再写，号盖不掉
//
// ①② 的值里能写 {version}，换成 version；② 的值为空串表示不发这个头。发对话的头由转换器按选项叠，不用它。
func MergeHeaders(profile, account map[string]string, version string) http.Header {
	h := http.Header{}
	for k, v := range profile {
		h.Set(k, FillVersion(v, version))
	}
	for k, v := range account {
		if v == "" {
			h.Del(k)
			continue
		}
		h.Set(k, FillVersion(v, version))
	}
	return h
}
