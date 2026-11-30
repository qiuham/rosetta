package app

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"rosetta/admin"
	"rosetta/config"
	"rosetta/harness"
	"rosetta/sdk/llm/reg"
)

// 客户端目录（用户 11-30 定，和平台目录对称）：框架预置的客户端（harness.Catalog），后面接客户端插件带来的
// （reg.Plugin.NewHarnesses，按插件的 Order）。客户端插件适用哪些客户端：插件声明的（reg.Plugin.Harnesses），插件页能改（state.json）。

// harnessCatalog 是客户端目录；harnessByName 是同一份按名字查；harnessErr 是不自洽的地方（插件带来的和目录里的重名、
// 插件声明了目录里没有的客户端）。checkClients 报它。
var harnessCatalog, harnessByName, harnessErr = buildHarnesses(clientPlugins)

func buildHarnesses(m map[string]*clientPluginInfo) ([]reg.Harness, map[string]*reg.Harness, error) {
	list := slices.Clone(harness.Catalog)
	var errs []error
	types := slices.SortedFunc(maps.Keys(m), func(a, b string) int { return cmp.Or(cmp.Compare(m[a].Order, m[b].Order), cmp.Compare(a, b)) })
	for _, t := range types {
		for _, h := range m[t].NewHarnesses {
			if slices.ContainsFunc(list, func(x reg.Harness) bool { return x.Name == h.Name }) {
				errs = append(errs, fmt.Errorf("插件 %s 带来的客户端 %q 在客户端目录里已经有了，写进 Harnesses 引用就行", t, h.Name))
				continue
			}
			list = append(list, h)
		}
	}
	by := make(map[string]*reg.Harness, len(list))
	for i := range list {
		by[list[i].Name] = &list[i]
	}
	for _, t := range types {
		for _, n := range m[t].Harnesses {
			if by[n] == nil {
				errs = append(errs, fmt.Errorf("插件 %s 适用的客户端 %q 不在客户端目录里", t, n))
			}
		}
	}
	return list, by, errors.Join(errs...)
}

// checkHarnesses 查改的适用客户端：至少一个、不重复、都在客户端目录里。返回原样的名字。
func checkHarnesses(names []string) ([]string, error) {
	if len(names) == 0 {
		return nil, errors.New("请选择至少一个客户端")
	}
	for i, n := range names {
		switch {
		case harnessByName[n] == nil:
			return nil, fmt.Errorf("客户端 %q 不在客户端目录里", n)
		case slices.Contains(names[:i], n):
			return nil, fmt.Errorf("客户端 %q 写了两次", n)
		}
	}
	return names, nil
}

// harnessesOf 是客户端插件 id 现在适用的客户端：插件页改过的（state.json，只留目录里还有的），没改过时是插件声明的。
// 不是客户端插件时是 nil。
func harnessesOf(cfg *config.Config, id string) []*reg.Harness {
	p := clientPlugins[cfg.PluginTypes[id]]
	if p == nil {
		return nil
	}
	names := p.Harnesses
	stateMu.Lock()
	st, err := readState(cfg.Compile.Plugins)
	stateMu.Unlock()
	if s := st.Plugins[id]; err == nil && s != nil && len(s.Harnesses) > 0 {
		names = s.Harnesses
	}
	var out []*reg.Harness
	for _, n := range names {
		if h := harnessByName[n]; h != nil {
			out = append(out, h)
		}
	}
	return out
}

// detectHarness 认请求是哪个客户端发的：在入口的插件适用的客户端 hs 里，按先后找 User-Agent 前缀（不分大小写）对上的；
// 都对不上时，只适用一个客户端就是它，否则是空串（认不出）。例：OpenAI 兼容适用 Cursor、OpenCode、pi，User-Agent 是
// opencode/1.0 的认成 opencode。
func detectHarness(hs []*reg.Harness, h http.Header) string {
	ua := strings.ToLower(h.Get("User-Agent"))
	for _, x := range hs {
		for _, p := range x.UserAgents {
			if strings.HasPrefix(ua, strings.ToLower(p)) {
				return x.Name
			}
		}
	}
	if len(hs) == 1 {
		return hs[0].Name
	}
	return ""
}

// harnessDocs 是客户端目录给网页的样子（GET /api/harnesses）：每个客户端带上接它的客户端插件吃的格式（先到先用，按插件的先后）。
func harnessDocs(cfg func() *config.Config) func() []admin.HarnessDoc {
	return func() []admin.HarnessDoc {
		c := cfg()
		format := map[string]string{}
		for _, id := range clientPluginIDs(c) {
			p := clientPlugins[c.PluginTypes[id]]
			for _, h := range harnessesOf(c, id) {
				if _, ok := format[h.Name]; !ok && len(p.convs) > 0 {
					format[h.Name] = string(p.convs[0].Format)
				}
			}
		}
		out := make([]admin.HarnessDoc, 0, len(harnessCatalog))
		for _, h := range harnessCatalog {
			out = append(out, admin.HarnessDoc{Name: h.Name, Title: h.Title, Icon: h.Icon, IconDark: h.IconDark, Color: h.Color, Format: format[h.Name]})
		}
		return out
	}
}
