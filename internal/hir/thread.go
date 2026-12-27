package hir

import (
	"fmt"

	"silica/internal/ast"
	"silica/internal/span"
)

// messageType is a use of a type of `std.thread` with an element type.
type messageType struct {
	template string
	elem     *Type
	span     span.Span
}

// checkSpawn checks `spawn callee(args...)`. The result is the call itself with the type of
// the handle, so that the borrow checker treats its arguments as those of any call.
func (c *checker) checkSpawn(e *ast.SpawnExpr) Expr {
	if !c.prog.UsesThreads {
		c.errorf("E0201", e.Span, "`spawn` needs `import std.thread`")
		return &ErrorExpr{Span: e.Span}
	}
	inner := c.checkExpr(e.Call, nil)
	if inner.ExprType().Kind == TypeError {
		return inner
	}
	call, ok := inner.(*CallExpr)
	if !ok || call.IsExtern || call.IsBuiltinRuntime || call.Callee != nil || call.CalleeMangled == "" {
		c.errorf("E0201", e.Span, "`spawn` needs a direct call of a function or a method of the program")
		return &ErrorExpr{Span: e.Span}
	}
	ret := call.Type
	call.SpawnResult = ret
	if ret == nil || ret.Kind == TypeVoid {
		call.SpawnResult = VoidType()
		call.Type = StructType("thread__Handle")
	} else {
		call.Type = c.instantiateStruct("thread__JoinHandle", []*Type{ret}, e.Span)
	}
	call.Span = e.Span
	return call
}

// checkMessageTypes checks what goes through pipes and latches, when all types are known.
func (c *checker) checkMessageTypes() {
	seen := make(map[string]bool)
	for _, m := range c.messageTypes {
		key := m.elem.String()
		if m.template == "thread__JoinHandle" {
			key = "join " + key
		}
		if seen[key] || m.elem.Kind == TypeError || m.elem.Kind == TypeConst {
			continue
		}
		seen[key] = true
		if code, why := c.prog.SendProblem(m.elem); code != "" {
			c.errorf(code, m.span, why)
			continue
		}
		if m.template != "thread__JoinHandle" && !m.elem.IsPlainData(c.prog) {
			c.errorf("E0310", m.span, fmt.Sprintf("`%s` owns memory; a pipe or a latch takes plain data only", m.elem.String()))
		}
	}
}

// SendProblem tells why a value of type t cannot go to another thread: the code of the
// diagnostic and its text, or empty strings when it can.
func (p *Program) SendProblem(t *Type) (code, why string) {
	return p.sendProblem(t, make(map[string]bool))
}

func (p *Program) sendProblem(t *Type, visiting map[string]bool) (code, why string) {
	if t == nil {
		return "", ""
	}
	first := func(ts ...*Type) (string, string) {
		for _, x := range ts {
			if code, why := p.sendProblem(x, visiting); code != "" {
				return code, why
			}
		}
		return "", ""
	}
	switch t.Kind {
	case TypeSlice, TypeView:
		return "E0310", fmt.Sprintf("`%s` is a borrow, which cannot go to another thread", t.String())
	case TypePtr:
		return "E0313", fmt.Sprintf("raw pointer `%s` cannot go to another thread outside `unsafe`; put it in a struct with `@unsafe_send`", t.String())
	case TypeOwn, TypeList, TypeArray:
		return first(t.Elem)
	case TypeMap:
		return first(t.Key, t.Val)
	case TypeUnion:
		return first(t.Members...)
	case TypeTuple:
		return first(t.Elems...)
	case TypeStruct:
		sd := p.Structs[t.Name]
		if sd == nil || hasAttr(sd.Attrs, "unsafe_send") || visiting["s:"+t.Name] {
			return "", ""
		}
		if hasAttr(sd.Attrs, "nonsend") {
			return "E0310", fmt.Sprintf("`%s` belongs to one thread (`@nonsend`)", t.String())
		}
		visiting["s:"+t.Name] = true
		for _, name := range sd.Order {
			if code, why := first(sd.Fields[name].Type); code != "" {
				return code, fmt.Sprintf("%s (in field `%s` of `%s`)", why, name, t.String())
			}
		}
	case TypeEnum:
		ed := p.Enums[t.Name]
		if ed == nil || visiting["e:"+t.Name] {
			return "", ""
		}
		visiting["e:"+t.Name] = true
		for _, v := range ed.Variants {
			if code, why := first(v.Payloads...); code != "" {
				return code, why
			}
		}
	}
	return "", ""
}
