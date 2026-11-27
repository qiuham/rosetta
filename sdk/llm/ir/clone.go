package ir

// Clone 深复制请求，每次尝试都从副本开始改。
// 字符串和 json.RawMessage 共享（按约定不可变），切片、映射、指针都复制。
func (r *Request) Clone() *Request {
	c := *r
	c.System = cloneBlocks(r.System)
	if r.Messages != nil {
		c.Messages = make([]Message, len(r.Messages))
		for i, m := range r.Messages {
			c.Messages[i] = Message{Role: m.Role, Blocks: cloneBlocks(m.Blocks), Ext: m.Ext.Clone()}
		}
	}
	if r.Tools != nil {
		c.Tools = make([]Tool, len(r.Tools))
		for i, t := range r.Tools {
			t.Ext = t.Ext.Clone()
			c.Tools[i] = t
		}
	}
	if r.ParallelTools != nil {
		v := *r.ParallelTools
		c.ParallelTools = &v
	}
	c.Sampling = r.Sampling.clone()
	c.SessionCands = cloneMap(r.SessionCands)
	c.ToolNames = cloneMap(r.ToolNames)
	c.Ext = r.Ext.Clone()
	return &c
}

func (s Sampling) clone() Sampling {
	if s.Temperature != nil {
		v := *s.Temperature
		s.Temperature = &v
	}
	if s.TopP != nil {
		v := *s.TopP
		s.TopP = &v
	}
	if s.Stop != nil {
		s.Stop = append([]string(nil), s.Stop...)
	}
	return s
}

func cloneBlocks(bs []Block) []Block {
	if bs == nil {
		return nil
	}
	out := make([]Block, len(bs))
	for i, b := range bs {
		out[i] = b.Clone()
	}
	return out
}

// Clone 深复制一个块。
func (b Block) Clone() Block {
	if b.Media != nil {
		m := *b.Media
		b.Media = &m
	}
	if b.ToolUse != nil {
		u := *b.ToolUse
		b.ToolUse = &u
	}
	if b.ToolResult != nil {
		t := *b.ToolResult
		t.Content = cloneBlocks(t.Content)
		b.ToolResult = &t
	}
	b.Ext = b.Ext.Clone()
	return b
}

// Clone 深复制附加信息；值（json.RawMessage）共享。
func (e Ext) Clone() Ext {
	if e == nil {
		return nil
	}
	out := make(Ext, len(e))
	for f, d := range e {
		out[f] = ExtData{Known: cloneMap(d.Known), Unknown: cloneMap(d.Unknown), Shape: cloneMap(d.Shape), Model: d.Model}
	}
	return out
}

func cloneMap[V any](m map[string]V) map[string]V {
	if m == nil {
		return nil
	}
	out := make(map[string]V, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}
