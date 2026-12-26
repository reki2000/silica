// Package borrowck implements static borrow checking, ownership/move tracking,
// second-class borrow enforcement, `become` escape checks, and `unsafe` boundary
// verification for Silica v0.2 and v0.3 HIR programs.
package borrowck

import (
	"strconv"
	"strings"

	"silica/internal/hir"
)

// AccessPath represents a rooted projection path such as `gb.ppu.vram[*]`.
// Dynamic array/slice/list indices are represented by the wildcard segment "*"
// with HasWildcard set to true.
type AccessPath struct {
	Root        string
	Fields      []string
	HasWildcard bool
}

// Field returns a copy of p with field appended.
func (p AccessPath) Field(name string) AccessPath {
	fields := make([]string, len(p.Fields)+1)
	copy(fields, p.Fields)
	fields[len(p.Fields)] = name
	return AccessPath{
		Root:        p.Root,
		Fields:      fields,
		HasWildcard: p.HasWildcard || name == "*",
	}
}

// Wildcard returns a copy of p with a wildcard element segment "*" appended.
func (p AccessPath) Wildcard() AccessPath {
	return p.Field("*")
}

// String formats p in readable Silica path syntax (e.g. `gb.ppu.vram[*]`).
func (p AccessPath) String() string {
	if p.Root == "" {
		return ""
	}
	var b strings.Builder
	b.WriteString(p.Root)
	for _, f := range p.Fields {
		if f == "*" {
			b.WriteString("[*]")
		} else if isAllDigits(f) {
			b.WriteByte('[')
			b.WriteString(f)
			b.WriteByte(']')
		} else {
			b.WriteByte('.')
			b.WriteString(f)
		}
	}
	if p.HasWildcard && !p.containsWildcardSegment() {
		b.WriteString("[*]")
	}
	return b.String()
}

func (p AccessPath) containsWildcardSegment() bool {
	for _, f := range p.Fields {
		if f == "*" {
			return true
		}
	}
	return false
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// Overlaps reports whether access paths a and b may alias the same memory.
// Two paths overlap iff they share the same non-empty Root and one is a prefix
// of the other, treating "*" wildcard segments as matching any field/index at
// that depth.
func Overlaps(a, b AccessPath) bool {
	if a.Root == "" || b.Root == "" || a.Root != b.Root {
		return false
	}
	minLen := len(a.Fields)
	if len(b.Fields) < minLen {
		minLen = len(b.Fields)
	}
	for i := 0; i < minLen; i++ {
		af := a.Fields[i]
		bf := b.Fields[i]
		if af == "*" || bf == "*" {
			continue
		}
		if af != bf {
			return false
		}
	}
	return true
}

// ExpandViewPaths recursively expands `viewName` projected from `base` into
// its read and write AccessPaths. Nested read-only `sub as SubView` fields
// downgrade all inner `mut` fields of SubView to reads.
func ExpandViewPaths(prog *hir.Program, base AccessPath, viewName string) (reads []AccessPath, writes []AccessPath) {
	if prog == nil || viewName == "" {
		return nil, nil
	}
	visiting := make(map[string]bool)
	expandViewPathsRec(prog, base, viewName, false, visiting, &reads, &writes)
	return reads, writes
}

func expandViewPathsRec(
	prog *hir.Program,
	base AccessPath,
	viewName string,
	downgradeToRead bool,
	visiting map[string]bool,
	reads *[]AccessPath,
	writes *[]AccessPath,
) {
	if visiting[viewName] {
		return
	}
	vd := prog.LookupView(viewName)
	if vd == nil {
		return
	}
	visiting[viewName] = true
	defer delete(visiting, viewName)

	for _, fname := range vd.Order {
		vf := vd.Fields[fname]
		if vf == nil {
			continue
		}
		fp := base.Field(fname)
		isWrite := vf.Mode == hir.ModeMut && !downgradeToRead
		if vf.SubView != "" {
			expandViewPathsRec(prog, fp, vf.SubView, !isWrite, visiting, reads, writes)
		} else if isWrite {
			*writes = append(*writes, fp)
		} else {
			*reads = append(*reads, fp)
		}
	}
}

// exprToPath extracts a rooted AccessPath for place expressions.
// Returns (path, true) if expr names a trackable place.
func exprToPath(expr hir.Expr) (AccessPath, bool) {
	if expr == nil {
		return AccessPath{}, false
	}
	switch e := expr.(type) {
	case *hir.IdentExpr:
		if e.IsConst {
			return AccessPath{}, false
		}
		return AccessPath{Root: e.Name}, true

	case *hir.MoveExpr:
		return exprToPath(e.Value)

	case *hir.NarrowMemberExpr:
		return exprToPath(e.Base)

	case *hir.UnionSubsetExpr:
		return exprToPath(e.Base)

	case *hir.FieldExpr:
		base, ok := exprToPath(e.Target)
		if !ok {
			return AccessPath{}, false
		}
		// Bitstruct `.raw` and individual bitfields physically share the
		// backing integer word, so they alias the target bitstruct itself.
		if e.IsRaw || e.IsBitField {
			return base, true
		}
		return base.Field(e.Field), true

	case *hir.PtrFieldExpr:
		base, ok := exprToPath(e.Ptr)
		if !ok {
			return AccessPath{}, false
		}
		deref := AccessPath{Root: "(*" + base.String() + ")"}
		if e.IsRaw || e.IsBitField {
			return deref, true
		}
		return deref.Field(e.Field), true

	case *hir.TupleIndexExpr:
		base, ok := exprToPath(e.Target)
		if !ok {
			return AccessPath{}, false
		}
		return base.Field(strconv.Itoa(e.Index)), true

	case *hir.IndexExpr:
		base, ok := exprToPath(e.Target)
		if !ok {
			return AccessPath{}, false
		}
		if tt := e.Target.ExprType(); tt != nil && tt.Kind == hir.TypePtr {
			base = AccessPath{
				Root:        "(*" + base.String() + ")",
				HasWildcard: false,
			}
		}
		if lit, isLit := e.Index.(*hir.IntLitExpr); isLit && !lit.Negative {
			return base.Field(strconv.FormatUint(lit.Value, 10)), true
		}
		return base.Wildcard(), true

	case *hir.SliceRangeExpr:
		base, ok := exprToPath(e.Target)
		if !ok {
			return AccessPath{}, false
		}
		return base.Wildcard(), true

	case *hir.UnaryExpr:
		switch e.Op {
		case hir.UnaryDeref:
			base, ok := exprToPath(e.Operand)
			if !ok {
				return AccessPath{}, false
			}
			return AccessPath{Root: "(*" + base.String() + ")"}, true
		case hir.UnaryAddrOf, hir.UnaryAddrOfMut:
			return exprToPath(e.Operand)
		default:
			return AccessPath{}, false
		}

	default:
		return AccessPath{}, false
	}
}

// rootIdentName returns the root local/parameter identifier backing a direct
// place expression (without crossing a raw pointer dereference or constant).
func rootIdentName(expr hir.Expr) (string, bool) {
	if expr == nil {
		return "", false
	}
	switch e := expr.(type) {
	case *hir.IdentExpr:
		if e.IsConst {
			return "", false
		}
		return e.Name, true
	case *hir.MoveExpr:
		return rootIdentName(e.Value)
	case *hir.NarrowMemberExpr:
		return rootIdentName(e.Base)
	case *hir.UnionSubsetExpr:
		return rootIdentName(e.Base)
	case *hir.FieldExpr:
		return rootIdentName(e.Target)
	case *hir.TupleIndexExpr:
		return rootIdentName(e.Target)
	case *hir.PtrFieldExpr:
		return "", false
	case *hir.IndexExpr:
		if e.Target.ExprType() != nil && e.Target.ExprType().Kind == hir.TypePtr {
			return "", false
		}
		return rootIdentName(e.Target)
	case *hir.SliceRangeExpr:
		return rootIdentName(e.Target)
	default:
		return "", false
	}
}

// isDirectPlace reports whether expr accesses a direct variable/field/element
// path without crossing a raw pointer dereference.
func isDirectPlace(expr hir.Expr) bool {
	_, ok := rootIdentName(expr)
	return ok
}

// downgradeWritesToReads moves all write paths into reads and returns the combined slice.
func downgradeWritesToReads(reads, writes []AccessPath) ([]AccessPath, []AccessPath) {
	if len(writes) == 0 {
		return reads, nil
	}
	combined := make([]AccessPath, 0, len(reads)+len(writes))
	combined = append(combined, reads...)
	combined = append(combined, writes...)
	return combined, nil
}
