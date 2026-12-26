package parser

import (
	"silica/internal/ast"
	"silica/internal/lexer"
	"silica/internal/span"
)

// Role is a set of layout properties the parser assigns to a token.
type Role uint16

const (
	tightBefore Role = 1 << iota // no space before the token
	tightAfter                   // no space after the token
	spaceBefore                  // space before a token that is tight by default
	lineStart                    // token starts a declaration, member, statement, or arm
	structLit                    // `{` of a struct literal
	armsOpen                     // `{` of a branching `if`
	armStart                     // `case` or `else` of an arm
	keepSemi                     // `;` that discards the value of the expression before it
)

// Exported names for the formatter.
const (
	TightBefore = tightBefore
	TightAfter  = tightAfter
	SpaceBefore = spaceBefore
	LineStart   = lineStart
	StructLit   = structLit
	ArmsOpen    = armsOpen
	ArmStart    = armStart
	KeepSemi    = keepSemi
)

// Layout records, per token index, what the formatter needs to know about the syntax.
type Layout struct {
	Roles   map[int]Role
	Rewrite map[int]string // replacement text; empty drops the token
	Prefix  map[int]string // text inserted directly before the token
	Suffix  map[int]string // text inserted directly after the token
}

// ParseLayout parses src like Parse and also returns its tokens and their layout,
// including the rewrites that turn deprecated syntax into current syntax.
func ParseLayout(file span.FileID, src string, diags *span.DiagBag) (*ast.File, []lexer.Token, *Layout) {
	return parse(file, src, diags, &Layout{
		Roles:   map[int]Role{},
		Rewrite: map[int]string{},
		Prefix:  map[int]string{},
		Suffix:  map[int]string{},
	})
}

func (p *parser) mark(pos int, r Role) {
	if p.layout != nil {
		p.layout.Roles[pos] |= r
	}
}

func (p *parser) rewrite(pos int, text string) {
	if p.layout != nil {
		p.layout.Rewrite[pos] = text
	}
}

// rewriteOption turns `?T`, spanning tokens first..last, into `T | None`.
func (p *parser) rewriteOption(first, last int, nested bool) {
	if p.layout == nil {
		return
	}
	p.layout.Rewrite[first] = ""
	if nested {
		p.layout.Prefix[first+1] = "(" + p.layout.Prefix[first+1]
		p.layout.Suffix[last] += " | None)"
	} else {
		p.layout.Suffix[last] += " | None"
	}
}
