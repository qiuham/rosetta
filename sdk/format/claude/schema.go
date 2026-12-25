package claude

import (
	"bytes"
	"encoding/json"

	"rosetta/sdk/llm/schema"
)

// Anthropic 的工具 input_schema 只接受根节点是 object 的 schema，根层出现 oneOf、anyOf、allOf 会回 400。
// 从别家格式（例如 Codex 的 codex_app 工具）转过来时，把根层联合摊平成单个 object schema；
// 嵌套层的联合保持不动。规则照 sub2api responses_to_anthropic_tool_schema.go。

var inputSchemas = schema.NewCache()

// claudeInputSchema 返回能发给 Anthropic 的 input_schema。原文已经合用时原样返回，不改字节。
func claudeInputSchema(raw json.RawMessage) json.RawMessage {
	t := bytes.TrimSpace(raw)
	if len(t) == 0 || bytes.Equal(t, []byte("null")) {
		return emptySchema
	}
	return inputSchemas.Do(t, normalizeClaudeInputSchema)
}

// normalizeClaudeInputSchema 整理一份 schema。same 为真表示不用改，结果就是原文。
func normalizeClaudeInputSchema(raw []byte) (out []byte, same bool) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil || m == nil {
		return emptySchema, false
	}
	changed := false
	if hasRootUnion(m) {
		flattenRootUnions(m)
		changed = true
	}
	typeRaw, ok := m["type"]
	if !ok || len(bytes.TrimSpace(typeRaw)) == 0 || string(bytes.TrimSpace(typeRaw)) == "null" {
		m["type"] = json.RawMessage(`"object"`)
		changed = true
	} else {
		var typ string
		if err := json.Unmarshal(typeRaw, &typ); err != nil || typ != "object" {
			return emptySchema, false
		}
	}
	rawProps, hasProps := m["properties"]
	if !hasProps {
		// Anthropic 原生允许只写 {"type":"object"} 省掉 properties；原文不用收拾时别改它。
		if changed {
			m["properties"] = json.RawMessage(`{}`)
		}
	} else if string(bytes.TrimSpace(rawProps)) == "null" {
		m["properties"] = json.RawMessage(`{}`)
		changed = true
	}
	if !changed {
		return nil, true
	}
	b, err := json.Marshal(m)
	if err != nil {
		return emptySchema, false
	}
	return b, false
}

func hasRootUnion(m map[string]json.RawMessage) bool {
	for _, k := range []string{"oneOf", "anyOf", "allOf"} {
		if _, ok := m[k]; ok {
			return true
		}
	}
	return false
}

// flattenRootUnions 把根层的 oneOf、anyOf、allOf 摊平进 properties 和 required：
// 属性取对象分支的并集，同名属性约束不同时用嵌套 anyOf 保留；required 对 oneOf/anyOf 取交集，对 allOf 取并集。
// 非对象分支丢掉；根节点原来的 properties、required 保留。
func flattenRootUnions(schema map[string]json.RawMessage) {
	present := make([]string, 0, 3)
	for _, keyword := range []string{"allOf", "oneOf", "anyOf"} {
		if _, ok := schema[keyword]; ok {
			present = append(present, keyword)
		}
	}
	if len(present) == 0 {
		return
	}

	properties := schemaProperties(schema)
	required := append([]string(nil), branchRequired(schema)...)
	for _, keyword := range present {
		raw := schema[keyword]
		delete(schema, keyword)
		branches, ok := decodeUnionBranches(raw)
		if !ok {
			continue
		}
		group := map[string]json.RawMessage{}
		if keyword == "allOf" {
			for _, branch := range branches {
				if !branchCanBeObject(branch) {
					continue
				}
				mergeBranchProperties(group, branch, "allOf")
				required = appendRequired(required, branchRequired(branch))
			}
			// 根节点原有的属性和 allOf 组的属性都要同时满足，用 allOf 合并。
			mergeProperties(properties, group, "allOf")
		} else {
			objects := make([]map[string]json.RawMessage, 0, len(branches))
			count := map[string]int{}
			for _, branch := range branches {
				if !branchCanBeObject(branch) {
					continue
				}
				objects = append(objects, branch)
				mergeBranchProperties(group, branch, "anyOf")
				for name := range schemaProperties(branch) {
					count[name]++
				}
			}
			for name, prop := range group {
				existing, seen := properties[name]
				if !seen {
					properties[name] = prop
					continue
				}
				// 有分支没约束这个属性时，它允许任意值，不能把别的分支的约束收紧到根属性上。
				if count[name] != len(objects) {
					continue
				}
				if !sameJSON(existing, prop) {
					if b, err := json.Marshal(map[string][]json.RawMessage{"allOf": {existing, prop}}); err == nil {
						properties[name] = b
					}
				}
			}
			required = appendRequired(required, intersectRequired(objects))
		}
	}

	if len(properties) > 0 {
		if b, err := json.Marshal(properties); err == nil {
			schema["properties"] = b
		}
	}
	if len(required) > 0 {
		if b, err := json.Marshal(required); err == nil {
			schema["required"] = b
		}
	}
}

func schemaProperties(schema map[string]json.RawMessage) map[string]json.RawMessage {
	props := map[string]json.RawMessage{}
	raw, ok := schema["properties"]
	if !ok {
		return props
	}
	if err := json.Unmarshal(raw, &props); err != nil || props == nil {
		return map[string]json.RawMessage{}
	}
	return props
}

func decodeUnionBranches(raw json.RawMessage) ([]map[string]json.RawMessage, bool) {
	items, ok := rawUnionBranches(raw)
	if !ok {
		return nil, false
	}
	branches := make([]map[string]json.RawMessage, 0, len(items))
	for _, item := range items {
		var branch map[string]json.RawMessage
		if err := json.Unmarshal(item, &branch); err != nil || branch == nil {
			branches = append(branches, nil)
			continue
		}
		if !branchCanBeObject(branch) {
			branches = append(branches, nil)
			continue
		}
		flattenRootUnions(branch)
		branches = append(branches, branch)
	}
	return branches, true
}

func rawUnionBranches(raw json.RawMessage) ([]json.RawMessage, bool) {
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil || len(items) == 0 {
		return nil, false
	}
	return items, true
}

// branchCanBeObject 判断分支是否可能是对象：显式 type 不能排除对象（允许 object），
// 同层联合也要允许对象；省略 type 的只写 required/properties 算对象分支，纯非对象联合不算。
func branchCanBeObject(branch map[string]json.RawMessage) bool {
	if branch == nil {
		return false
	}
	if raw, ok := branch["type"]; ok {
		var typ string
		if json.Unmarshal(raw, &typ) == nil {
			if typ != "object" {
				return false
			}
		} else {
			var types []string
			if json.Unmarshal(raw, &types) != nil {
				return false
			}
			found := false
			for _, t := range types {
				if t == "object" {
					found = true
					break
				}
			}
			if !found {
				return false
			}
		}
	}
	for _, kw := range []string{"oneOf", "anyOf"} {
		raw, ok := branch[kw]
		if !ok {
			continue
		}
		items, ok := rawUnionBranches(raw)
		if !ok {
			return false
		}
		possible := false
		for _, item := range items {
			var sub map[string]json.RawMessage
			if json.Unmarshal(item, &sub) == nil && branchCanBeObject(sub) {
				possible = true
				break
			}
		}
		if !possible {
			return false
		}
	}
	if raw, ok := branch["allOf"]; ok {
		items, ok := rawUnionBranches(raw)
		if !ok {
			return false
		}
		for _, item := range items {
			var sub map[string]json.RawMessage
			if json.Unmarshal(item, &sub) != nil || !branchCanBeObject(sub) {
				return false
			}
		}
	}
	return true
}

func mergeBranchProperties(into map[string]json.RawMessage, branch map[string]json.RawMessage, combine string) {
	mergeProperties(into, schemaProperties(branch), combine)
}

func mergeProperties(into, src map[string]json.RawMessage, combine string) {
	for name, prop := range src {
		existing, seen := into[name]
		if !seen {
			into[name] = prop
			continue
		}
		if sameJSON(existing, prop) {
			continue
		}
		merged, err := json.Marshal(map[string][]json.RawMessage{combine: {existing, prop}})
		if err == nil {
			into[name] = merged
		}
	}
}

func branchRequired(branch map[string]json.RawMessage) []string {
	if branch == nil {
		return nil
	}
	raw, ok := branch["required"]
	if !ok {
		return nil
	}
	var req []string
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil
	}
	return req
}

func intersectRequired(branches []map[string]json.RawMessage) []string {
	lists := make([][]string, 0, len(branches))
	for _, branch := range branches {
		if branchCanBeObject(branch) {
			lists = append(lists, branchRequired(branch))
		}
	}
	return intersectLists(lists)
}

func intersectLists(lists [][]string) []string {
	if len(lists) == 0 {
		return nil
	}
	result := lists[0]
	for _, list := range lists[1:] {
		if len(result) == 0 {
			return nil
		}
		next := make([]string, 0, len(result))
		for _, name := range result {
			if containsName(list, name) {
				next = append(next, name)
			}
		}
		result = next
	}
	return result
}

func appendRequired(required, names []string) []string {
	merged := make([]string, 0, len(required)+len(names))
	merged = append(merged, required...)
	for _, name := range names {
		if !containsName(merged, name) {
			merged = append(merged, name)
		}
	}
	return merged
}

func containsName(names []string, target string) bool {
	for _, name := range names {
		if name == target {
			return true
		}
	}
	return false
}

func sameJSON(a, b json.RawMessage) bool {
	var ca, cb bytes.Buffer
	if json.Compact(&ca, a) != nil || json.Compact(&cb, b) != nil {
		return false
	}
	return ca.String() == cb.String()
}
