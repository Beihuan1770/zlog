package main

import (
	"sort"
	"strings"
)

// kwTerm 是关键词表达式里的一个条件；neg 表示排除。
type kwTerm struct {
	s   string // 已转小写
	neg bool
}

// Expr 是解析后的关键词表达式：多个条件之间是 AND，not 开头的是排除项。
type Expr struct {
	raw   string
	terms []kwTerm
}

// ParseExpr 解析输入，如：error and timeout not debug
// - 用空格分隔；双引号包裹含空格的关键词
// - and 可省略（相邻词默认 AND）
// - not xxx 表示该行不能包含 xxx
func ParseExpr(input string) *Expr {
	e := &Expr{raw: strings.TrimSpace(input)}
	var toks []string
	var cur strings.Builder
	inQ := false
	flush := func() {
		if cur.Len() > 0 {
			toks = append(toks, cur.String())
			cur.Reset()
		}
	}
	for _, r := range input {
		switch {
		case r == '"':
			inQ = !inQ
		case (r == ' ' || r == '\t') && !inQ:
			flush()
		default:
			cur.WriteRune(r)
		}
	}
	flush()
	neg := false
	for _, tk := range toks {
		low := strings.ToLower(tk)
		if low == "and" {
			continue
		}
		if low == "not" {
			neg = true
			continue
		}
		e.terms = append(e.terms, kwTerm{s: low, neg: neg})
		neg = false
	}
	return e
}

func (e *Expr) Empty() bool {
	return e == nil || len(e.terms) == 0
}

// Match 判断一行是否满足表达式。
func (e *Expr) Match(line string) bool {
	if e.Empty() {
		return true
	}
	low := strings.ToLower(line)
	for _, t := range e.terms {
		has := strings.Contains(low, t.s)
		if has == t.neg {
			return false
		}
	}
	return true
}

// hit 是行内一个需要高亮的字节区间，idx 用于分配颜色。
type hit struct {
	start int
	end   int
	idx   int
}

// Hits 返回正向关键词在行内的所有命中区间（按起点排序）。
func (e *Expr) Hits(line string) []hit {
	if e.Empty() {
		return nil
	}
	low := strings.ToLower(line)
	var out []hit
	for i, t := range e.terms {
		if t.neg || t.s == "" {
			continue
		}
		from := 0
		for {
			j := strings.Index(low[from:], t.s)
			if j < 0 {
				break
			}
			s := from + j
			out = append(out, hit{start: s, end: s + len(t.s), idx: i})
			from = s + len(t.s)
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a].start < out[b].start })
	return out
}
