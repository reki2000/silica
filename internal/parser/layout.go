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
	Roles map[int]Role
}

// ParseLayout parses src like Parse and also returns its tokens and their layout.
func ParseLayout(file span.FileID, src string, diags *span.DiagBag) (*ast.File, []lexer.Token, *Layout) {
	return parse(file, src, diags, &Layout{Roles: map[int]Role{}}, true)
}

func (p *parser) mark(pos int, r Role) {
	if p.layout != nil {
		p.layout.Roles[pos] |= r
	}
}
