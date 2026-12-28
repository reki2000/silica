// Package parser implements the recursive-descent and Pratt parser for Silica v0.2 and v0.3.
package parser

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"silica/internal/ast"
	"silica/internal/lexer"
	"silica/internal/span"
)

// Parse lexes and parses src into an *ast.File, recording syntax errors
// (code E0101) in diags if diags is non-nil.
func Parse(file span.FileID, src string, diags *span.DiagBag) *ast.File {
	f, _, _ := parse(file, src, diags, nil, false)
	return f
}

// ParseInternal is like Parse, but relaxes user-facing naming conventions
// (e.g. `gpu__DeviceConfig`) for embedded standard-library sources.
func ParseInternal(file span.FileID, src string, diags *span.DiagBag) *ast.File {
	f, _, _ := parse(file, src, diags, nil, true)
	return f
}

func parse(file span.FileID, src string, diags *span.DiagBag, layout *Layout, allowInternal bool) (*ast.File, []lexer.Token, *Layout) {
	lex := lexer.New(file, src, diags)
	tokens := lex.Tokenize()
	p := &parser{
		file:               file,
		tokens:             tokens,
		diags:              diags,
		lastErrPos:         -1,
		layout:             layout,
		allowInternalNames: allowInternal,
	}
	return p.parseFile(), tokens, layout
}

type parser struct {
	file               span.FileID
	tokens             []lexer.Token
	pos                int
	diags              *span.DiagBag
	lastErrPos         int
	parenDepth         int
	inBrackets         bool    // parsing directly inside `target[...]`, where type syntax is also accepted
	layout             *Layout // token roles for the formatter; nil during compilation
	allowInternalNames bool    // skip naming-convention checks for internal stdlib sources
}

func isUpperStart(name string) bool {
	return len(name) > 0 && name[0] >= 'A' && name[0] <= 'Z'
}

func isStrictSnakeCase(name string) bool {
	if len(name) == 0 || name[0] < 'a' || name[0] > 'z' || name[len(name)-1] == '_' {
		return false
	}
	for i := 0; i < len(name); i++ {
		b := name[i]
		if (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') {
			continue
		}
		if b == '_' {
			if i > 0 && name[i-1] == '_' {
				return false
			}
			continue
		}
		return false
	}
	return true
}

func (p *parser) checkUpperName(tok lexer.Token, what string) {
	if p.allowInternalNames || isUpperStart(tok.Text) {
		return
	}
	p.error(tok.Span, fmt.Sprintf("%s `%s` must start with an uppercase letter", what, tok.Text))
}

func (p *parser) checkSnakeName(tok lexer.Token, what string) {
	if p.allowInternalNames || isStrictSnakeCase(tok.Text) {
		return
	}
	p.error(tok.Span, fmt.Sprintf("%s `%s` must be snake_case", what, tok.Text))
}

func (p *parser) cur() lexer.Token {
	if p.pos < len(p.tokens) {
		return p.tokens[p.pos]
	}
	return p.tokens[len(p.tokens)-1]
}

func (p *parser) peek(offset int) lexer.Token {
	idx := p.pos + offset
	if idx < 0 {
		idx = 0
	}
	if idx < len(p.tokens) {
		return p.tokens[idx]
	}
	return p.tokens[len(p.tokens)-1]
}

func (p *parser) prev() lexer.Token {
	if p.pos > 0 && p.pos-1 < len(p.tokens) {
		return p.tokens[p.pos-1]
	}
	return p.cur()
}

func (p *parser) advance() lexer.Token {
	tok := p.cur()
	if p.pos < len(p.tokens)-1 {
		p.pos++
	}
	return tok
}

func (p *parser) at(kind lexer.Kind) bool {
	return p.cur().Kind == kind
}

func (p *parser) atAny(kinds ...lexer.Kind) bool {
	k := p.cur().Kind
	for _, want := range kinds {
		if k == want {
			return true
		}
	}
	return false
}

// atWord reports whether the current token is the contextual keyword word.
func (p *parser) atWord(word string) bool {
	return p.at(lexer.TokenIdent) && p.cur().Text == word
}

// atDeclWord reports whether the current token starts a declaration introduced by a
// contextual keyword: `view Name` or `error Name`.
func (p *parser) atDeclWord() bool {
	return (p.atWord("view") || p.atWord("error")) && p.peek(1).Kind == lexer.TokenIdent && !p.peek(1).AfterNL
}

// continuesLine reports whether the binary operator at the current token belongs to the
// expression before it. An operator that can never start an expression always continues the
// previous line; `-`, `*`, and `&` do so only on the same line or inside brackets.
func (p *parser) continuesLine() bool {
	if !p.cur().AfterNL || p.parenDepth > 0 {
		return true
	}
	return !p.atAny(lexer.TokenMinus, lexer.TokenStar, lexer.TokenAmp)
}

// intLit consumes an integer literal and rejects ambiguous leading zeros.
func (p *parser) intLit(what string) (lexer.Token, bool) {
	if p.at(lexer.TokenIntLit) || p.at(lexer.TokenFloatLit) {
		t := p.cur().Text
		if len(t) > 1 && t[0] == '0' && (t[1] == '_' || (t[1] >= '0' && t[1] <= '9')) {
			p.errorAtCur(fmt.Sprintf("leading zeros are not allowed in `%s`; write octal literals as `0o...`", t))
		}
	}
	return p.expect(lexer.TokenIntLit, what)
}

func (p *parser) match(kind lexer.Kind) bool {
	if p.at(kind) {
		p.advance()
		return true
	}
	return false
}

func (p *parser) spanFrom(start span.Span) span.Span {
	end := p.prev().Span
	if end.End < start.Start {
		return start
	}
	return span.Span{
		File:  p.file,
		Start: start.Start,
		End:   end.End,
	}
}

func (p *parser) error(sp span.Span, msg string) {
	if p.diags == nil {
		return
	}
	if p.pos == p.lastErrPos {
		return
	}
	p.lastErrPos = p.pos
	p.diags.Errorf("E0101", sp, msg)
}

func (p *parser) errorAtCur(msg string) {
	p.error(p.cur().Span, msg)
}

func (p *parser) expect(kind lexer.Kind, what string) (lexer.Token, bool) {
	if p.at(kind) {
		return p.advance(), true
	}
	p.errorAtCur(fmt.Sprintf("expected %s, found %s", what, tokenDesc(p.cur())))
	return p.cur(), false
}

func tokenDesc(tok lexer.Token) string {
	switch tok.Kind {
	case lexer.TokenEOF:
		return "end of file"
	case lexer.TokenIdent:
		return fmt.Sprintf("identifier %q", tok.Text)
	case lexer.TokenIntLit, lexer.TokenFloatLit, lexer.TokenStringLit, lexer.TokenCharLit:
		return fmt.Sprintf("%s %q", tok.Kind.String(), tok.Text)
	default:
		return fmt.Sprintf("%q", tok.Kind.String())
	}
}

// --- File, Imports, Attributes, Top-Level Declarations ---

func (p *parser) parseFile() *ast.File {
	start := p.cur().Span
	file := &ast.File{}

	p.mark(p.pos, lineStart)
	if p.match(lexer.TokenPackage) {
		if nameTok, ok := p.expect(lexer.TokenIdent, "package name"); ok {
			p.checkSnakeName(nameTok, "package name")
			file.Package = nameTok.Text
		}
		file.PackageSpan = p.spanFrom(start)
		p.match(lexer.TokenSemicolon)
	} else {
		p.errorAtCur("expected `package` declaration at start of file")
	}

	for p.at(lexer.TokenImport) {
		p.mark(p.pos, lineStart)
		file.Imports = append(file.Imports, p.parseImport())
	}

	for !p.at(lexer.TokenEOF) {
		before := p.pos
		p.mark(p.pos, lineStart)
		decl := p.parseTopDecl()
		if decl != nil {
			file.Decls = append(file.Decls, decl)
		}
		if p.pos == before {
			p.advance()
		}
	}

	file.Span = p.spanFrom(start)
	return file
}

func (p *parser) parseImport() ast.ImportDecl {
	start := p.cur().Span
	p.advance() // consume `import`
	var path []string
	if seg, ok := p.expect(lexer.TokenIdent, "import path identifier"); ok {
		p.checkSnakeName(seg, "import package name")
		path = append(path, seg.Text)
	}
	for p.match(lexer.TokenDot) {
		if seg, ok := p.expect(lexer.TokenIdent, "import path identifier"); ok {
			p.checkSnakeName(seg, "import package name")
			path = append(path, seg.Text)
		} else {
			break
		}
	}
	p.match(lexer.TokenSemicolon)
	return ast.ImportDecl{
		Path: path,
		Span: p.spanFrom(start),
	}
}

func (p *parser) parseAttrs() []ast.Attr {
	var attrs []ast.Attr
	for p.at(lexer.TokenAt) {
		p.mark(p.pos, lineStart|tightAfter)
		attrs = append(attrs, p.parseAttr())
	}
	return attrs
}

func (p *parser) parseAttr() ast.Attr {
	start := p.cur().Span
	p.advance() // consume `@`
	var name string
	if tok, ok := p.expect(lexer.TokenIdent, "attribute name"); ok {
		name = tok.Text
	}
	var args []ast.Expr
	if p.at(lexer.TokenLParen) {
		p.mark(p.pos, tightBefore)
		p.advance()
		p.parenDepth++
		for !p.at(lexer.TokenRParen) && !p.at(lexer.TokenEOF) {
			args = append(args, p.parseExpr(true))
			if !p.match(lexer.TokenComma) {
				break
			}
		}
		p.expect(lexer.TokenRParen, "`)`")
		p.parenDepth--
	}
	return ast.Attr{
		Name: name,
		Args: args,
		Span: p.spanFrom(start),
	}
}

func (p *parser) parseTopDecl() ast.Decl {
	start := p.cur().Span
	attrs := p.parseAttrs()
	p.mark(p.pos, lineStart)
	pub := p.match(lexer.TokenPub)

	switch p.cur().Kind {
	case lexer.TokenConst:
		if len(attrs) > 0 {
			p.error(attrs[0].Span, "attributes are not allowed on `const` declarations")
		}
		return p.parseConstDecl(start, pub)
	case lexer.TokenStruct:
		return p.parseStructDecl(start, attrs, pub)
	case lexer.TokenEnum:
		return p.parseEnumDecl(start, attrs, pub, false)
	case lexer.TokenIdent:
		if p.atDeclWord() {
			if p.cur().Text == "view" {
				return p.parseViewDecl(start, attrs, pub)
			}
			return p.parseEnumDecl(start, attrs, pub, true)
		}
		p.errorAtCur(fmt.Sprintf("expected top-level declaration, found %s", tokenDesc(p.cur())))
		p.synchronizeTopLevel()
		return nil
	case lexer.TokenBitStruct:
		return p.parseBitStructDecl(start, attrs, pub)
	case lexer.TokenInterface:
		return p.parseInterfaceDecl(start, attrs, pub)
	case lexer.TokenImpl:
		return p.parseImplDecl(start, attrs, pub)
	case lexer.TokenUnsafe:
		if p.peek(1).Kind != lexer.TokenFn {
			p.errorAtCur("`unsafe` is only allowed before `fn` in top-level declarations")
			p.synchronizeTopLevel()
			return nil
		}
		return p.parseFnDecl(start, attrs, pub)
	case lexer.TokenFn:
		return p.parseFnDecl(start, attrs, pub)
	case lexer.TokenExtern:
		return p.parseExternBlock(start, attrs, pub)
	default:
		p.errorAtCur(fmt.Sprintf("expected top-level declaration, found %s", tokenDesc(p.cur())))
		p.synchronizeTopLevel()
		return nil
	}
}

func (p *parser) synchronizeTopLevel() {
	if !p.at(lexer.TokenEOF) {
		p.advance()
	}
	for !p.at(lexer.TokenEOF) {
		if p.atTopDeclStart() {
			return
		}
		p.advance()
	}
}

func (p *parser) atTopDeclStart() bool {
	switch p.cur().Kind {
	case lexer.TokenAt, lexer.TokenPub, lexer.TokenConst, lexer.TokenStruct,
		lexer.TokenEnum, lexer.TokenBitStruct, lexer.TokenInterface,
		lexer.TokenImpl, lexer.TokenFn, lexer.TokenUnsafe, lexer.TokenExtern:
		return true
	default:
		return p.cur().AfterNL && p.atDeclWord()
	}
}

// consumeMemberSep consumes a comma/semicolon or accepts a newline or closing token
// between members of a declaration block. Returns true to continue parsing members.
func (p *parser) consumeMemberSep(closeKind lexer.Kind) bool {
	if p.match(lexer.TokenComma) || p.match(lexer.TokenSemicolon) {
		return true
	}
	if p.at(closeKind) || p.at(lexer.TokenEOF) {
		return false
	}
	if p.cur().AfterNL {
		return true
	}
	p.errorAtCur(fmt.Sprintf("expected `,`, `;`, newline, or %q, found %s", closeKind.String(), tokenDesc(p.cur())))
	p.synchronizeMember(closeKind)
	return !p.at(closeKind) && !p.at(lexer.TokenEOF)
}

func (p *parser) expectMemberName(what string) (lexer.Token, bool) {
	if p.at(lexer.TokenIdent) || p.cur().Kind.IsKeyword() {
		return p.advance(), true
	}
	p.errorAtCur(fmt.Sprintf("expected %s, found %s", what, tokenDesc(p.cur())))
	return p.cur(), false
}

// synchronizeMember skips a malformed member and the separator after it. It always
// consumes a token, except at the closing token or the end of the file, so a loop over
// members that calls it cannot stall.
func (p *parser) synchronizeMember(closeKind lexer.Kind) {
	if !p.at(lexer.TokenComma) && !p.at(lexer.TokenSemicolon) && !p.at(closeKind) && !p.at(lexer.TokenEOF) {
		p.advance()
	}
	for !p.at(lexer.TokenEOF) {
		if p.match(lexer.TokenComma) || p.match(lexer.TokenSemicolon) {
			return
		}
		if p.at(closeKind) || p.cur().AfterNL {
			return
		}
		if p.atTopDeclStart() {
			return
		}
		p.advance()
	}
}

func (p *parser) parseConstDecl(start span.Span, pub bool) *ast.ConstDecl {
	p.advance() // consume `const`
	var name string
	if tok, ok := p.expect(lexer.TokenIdent, "constant name"); ok {
		name = tok.Text
	}
	typ := p.parseType()
	p.expect(lexer.TokenEq, "`=`")
	val := p.parseExpr(true)
	if !p.match(lexer.TokenSemicolon) && !p.cur().AfterNL && !p.at(lexer.TokenEOF) {
		p.errorAtCur(fmt.Sprintf("expected `;` or newline after `const` declaration, found %s", tokenDesc(p.cur())))
		p.synchronizeTopLevel()
	}
	return &ast.ConstDecl{
		Pub:   pub,
		Name:  name,
		Type:  typ,
		Value: val,
		Span:  p.spanFrom(start),
	}
}

func (p *parser) parseStructDecl(start span.Span, attrs []ast.Attr, pub bool) *ast.StructDecl {
	p.advance() // consume `struct`
	var name string
	if tok, ok := p.expect(lexer.TokenIdent, "struct name"); ok {
		p.checkUpperName(tok, "struct name")
		name = tok.Text
	}
	var typeParams []string
	var typeParamTypes []ast.TypeExpr
	if p.at(lexer.TokenLBracket) && !p.cur().AfterNL {
		typeParams, typeParamTypes = p.parseTypeParams()
	}
	p.expect(lexer.TokenLBrace, "`{`")

	var fields []ast.FieldDecl
	for !p.at(lexer.TokenRBrace) && !p.at(lexer.TokenEOF) {
		fStart := p.cur().Span
		p.mark(p.pos, lineStart)
		tok, ok := p.expectMemberName("field name")
		if !ok {
			p.synchronizeMember(lexer.TokenRBrace)
			continue
		}
		fType := p.parseType()
		fields = append(fields, ast.FieldDecl{
			Name: tok.Text,
			Type: fType,
			Span: p.spanFrom(fStart),
		})
		if !p.consumeMemberSep(lexer.TokenRBrace) {
			break
		}
	}
	p.expect(lexer.TokenRBrace, "`}`")

	return &ast.StructDecl{
		Attrs:          attrs,
		Pub:            pub,
		Name:           name,
		TypeParams:     typeParams,
		TypeParamTypes: typeParamTypes,
		Fields:         fields,
		Span:           p.spanFrom(start),
	}
}

func (p *parser) parseEnumDecl(start span.Span, attrs []ast.Attr, pub bool, isError bool) *ast.EnumDecl {
	p.advance() // consume `enum` or `error`
	var name string
	if tok, ok := p.expect(lexer.TokenIdent, "enum name"); ok {
		what := "enum name"
		if isError {
			what = "error name"
		}
		p.checkUpperName(tok, what)
		name = tok.Text
	}
	p.expect(lexer.TokenLBrace, "`{`")

	var variants []ast.EnumVariant
	for !p.at(lexer.TokenRBrace) && !p.at(lexer.TokenEOF) {
		vStart := p.cur().Span
		p.mark(p.pos, lineStart)
		tok, ok := p.expectMemberName("enum variant name")
		if !ok {
			p.synchronizeMember(lexer.TokenRBrace)
			continue
		}
		p.checkUpperName(tok, "enum variant name")
		var payloads []ast.TypeExpr
		var val ast.Expr
		hasVal := false
		if p.at(lexer.TokenLParen) && !p.cur().AfterNL {
			p.mark(p.pos, tightBefore)
			p.advance()
			p.parenDepth++
			for !p.at(lexer.TokenRParen) && !p.at(lexer.TokenEOF) {
				payloads = append(payloads, p.parseType())
				if !p.match(lexer.TokenComma) {
					break
				}
			}
			p.expect(lexer.TokenRParen, "`)`")
			p.parenDepth--
		} else if p.match(lexer.TokenEq) {
			hasVal = true
			val = p.parseIntOrNegLit()
		}
		variants = append(variants, ast.EnumVariant{
			Name:     tok.Text,
			Payloads: payloads,
			Value:    val,
			HasValue: hasVal,
			Span:     p.spanFrom(vStart),
		})
		if !p.consumeMemberSep(lexer.TokenRBrace) {
			break
		}
	}
	p.expect(lexer.TokenRBrace, "`}`")

	return &ast.EnumDecl{
		Attrs:    attrs,
		Pub:      pub,
		IsError:  isError,
		Name:     name,
		Variants: variants,
		Span:     p.spanFrom(start),
	}
}

func (p *parser) parseIntOrNegLit() ast.Expr {
	start := p.cur().Span
	if p.at(lexer.TokenMinus) {
		p.mark(p.pos, tightAfter)
		p.advance()
		lit, _ := p.intLit("integer literal")
		return &ast.UnaryExpr{
			Op:      ast.UnaryNeg,
			Operand: &ast.IntLitExpr{Raw: lit.Text, Span: lit.Span},
			Span:    p.spanFrom(start),
		}
	}
	lit, _ := p.intLit("integer literal")
	return &ast.IntLitExpr{Raw: lit.Text, Span: lit.Span}
}

func (p *parser) parseBitStructDecl(start span.Span, attrs []ast.Attr, pub bool) *ast.BitStructDecl {
	p.advance() // consume `bitstruct`
	var name string
	if tok, ok := p.expect(lexer.TokenIdent, "bitstruct name"); ok {
		p.checkUpperName(tok, "bitstruct name")
		name = tok.Text
	}
	p.mark(p.pos, spaceBefore)
	p.expect(lexer.TokenColon, "`:`")
	underlying := p.parseType()
	p.expect(lexer.TokenLBrace, "`{`")

	var fields []ast.BitField
	for !p.at(lexer.TokenRBrace) && !p.at(lexer.TokenEOF) {
		fStart := p.cur().Span
		p.mark(p.pos, lineStart)
		var fName string
		if p.match(lexer.TokenUnderscore) {
			fName = "_"
		} else if p.at(lexer.TokenIdent) || p.cur().Kind.IsKeyword() {
			fName = p.advance().Text
		} else {
			p.errorAtCur(fmt.Sprintf("expected bitfield name or `_`, found %s", tokenDesc(p.cur())))
			p.synchronizeMember(lexer.TokenRBrace)
			continue
		}

		// Parse simple field type without consuming `[msb:lsb]` / `[b]` as generic args.
		var fType ast.TypeExpr
		if p.at(lexer.TokenIdent) {
			tTok := p.advance()
			fType = &ast.NamedType{Name: tTok.Text, Span: tTok.Span}
		} else {
			fType = p.parseType()
		}

		var msb, lsb string
		hasRange := false
		if p.at(lexer.TokenLBracket) && !p.cur().AfterNL {
			p.advance()
			if tok, ok := p.intLit("bit index"); ok {
				msb = tok.Text
			}
			if p.at(lexer.TokenColon) {
				p.mark(p.pos, tightAfter)
				p.advance()
				hasRange = true
				if tok, ok := p.intLit("LSB bit index"); ok {
					lsb = tok.Text
				}
			}
			p.expect(lexer.TokenRBracket, "`]`")
		}

		var fixedVal string
		hasFixed := false
		if p.match(lexer.TokenEq) {
			hasFixed = true
			if tok, ok := p.intLit("fixed bitfield value"); ok {
				fixedVal = tok.Text
			}
		}

		fields = append(fields, ast.BitField{
			Name:        fName,
			Type:        fType,
			MSB:         msb,
			LSB:         lsb,
			HasRange:    hasRange,
			FixedVal:    fixedVal,
			HasFixedVal: hasFixed,
			Span:        p.spanFrom(fStart),
		})
		if !p.consumeMemberSep(lexer.TokenRBrace) {
			break
		}
	}
	p.expect(lexer.TokenRBrace, "`}`")

	return &ast.BitStructDecl{
		Attrs:          attrs,
		Pub:            pub,
		Name:           name,
		UnderlyingType: underlying,
		Fields:         fields,
		Span:           p.spanFrom(start),
	}
}

func (p *parser) parseViewDecl(start span.Span, attrs []ast.Attr, pub bool) *ast.ViewDecl {
	p.advance() // consume `view`
	var name, target string
	if tok, ok := p.expect(lexer.TokenIdent, "view name"); ok {
		p.checkUpperName(tok, "view name")
		name = tok.Text
	}
	if p.atWord("of") {
		p.advance()
	} else {
		p.errorAtCur(fmt.Sprintf("expected `of`, found %s", tokenDesc(p.cur())))
	}
	if tok, ok := p.expect(lexer.TokenIdent, "target struct name"); ok {
		target = tok.Text
	}
	p.expect(lexer.TokenLBrace, "`{`")

	var fields []ast.ViewField
	for !p.at(lexer.TokenRBrace) && !p.at(lexer.TokenEOF) {
		fStart := p.cur().Span
		p.mark(p.pos, lineStart)
		mode := ast.ModeRead
		if p.match(lexer.TokenMut) {
			mode = ast.ModeMut
		}

		var fName string
		if tok, ok := p.expectMemberName("view field name"); ok {
			fName = tok.Text
		} else {
			p.synchronizeMember(lexer.TokenRBrace)
			continue
		}
		var subView string
		if p.atWord("as") && !p.cur().AfterNL {
			p.advance()
			if tok, ok := p.expect(lexer.TokenIdent, "sub-view name"); ok {
				subView = tok.Text
			}
		}
		fields = append(fields, ast.ViewField{
			Mode:    mode,
			Name:    fName,
			SubView: subView,
			Span:    p.spanFrom(fStart),
		})
		if !p.consumeMemberSep(lexer.TokenRBrace) {
			break
		}
	}
	p.expect(lexer.TokenRBrace, "`}`")

	return &ast.ViewDecl{
		Attrs:  attrs,
		Pub:    pub,
		Name:   name,
		Target: target,
		Fields: fields,
		Span:   p.spanFrom(start),
	}
}

func (p *parser) parseInterfaceDecl(start span.Span, attrs []ast.Attr, pub bool) *ast.InterfaceDecl {
	p.advance() // consume `interface`
	var name string
	if tok, ok := p.expect(lexer.TokenIdent, "interface name"); ok {
		p.checkUpperName(tok, "interface name")
		name = tok.Text
	}
	p.expect(lexer.TokenLBrace, "`{`")

	var methods []ast.FnSig
	for !p.at(lexer.TokenRBrace) && !p.at(lexer.TokenEOF) {
		p.mark(p.pos, lineStart)
		if !p.atMethodSigStart() {
			p.errorAtCur("expected `fn` signature inside interface")
			p.synchronizeMember(lexer.TokenRBrace)
			continue
		}
		methods = append(methods, p.parseMethodSig())
		if !p.match(lexer.TokenSemicolon) && !p.cur().AfterNL && !p.at(lexer.TokenRBrace) && !p.at(lexer.TokenEOF) {
			p.errorAtCur("expected `;` or newline after `fn` signature")
			p.synchronizeMember(lexer.TokenRBrace)
		}
	}
	p.expect(lexer.TokenRBrace, "`}`")

	return &ast.InterfaceDecl{
		Attrs:   attrs,
		Pub:     pub,
		Name:    name,
		Methods: methods,
		Span:    p.spanFrom(start),
	}
}

func (p *parser) parseImplDecl(start span.Span, attrs []ast.Attr, pub bool) *ast.ImplDecl {
	p.advance() // consume `impl`
	var typeParams []string
	var typeParamTypes []ast.TypeExpr
	if p.at(lexer.TokenLBracket) && !p.cur().AfterNL {
		typeParams, typeParamTypes = p.parseTypeParams()
	}

	var ifaceName, targetName string
	var targetTypeArgs []ast.TypeArg
	if tok, ok := p.expect(lexer.TokenIdent, "type or interface name"); ok {
		if p.at(lexer.TokenDot) {
			// an interface of another package
			p.advance()
			if iTok, ok2 := p.expect(lexer.TokenIdent, "interface name"); ok2 {
				tok.Text += "." + iTok.Text
			}
			if !p.at(lexer.TokenFor) {
				p.errorAtCur("a package can only add methods to its own types")
			}
		}
		if p.match(lexer.TokenFor) {
			ifaceName = tok.Text
			if tTok, ok2 := p.expect(lexer.TokenIdent, "target type name"); ok2 {
				targetName = tTok.Text
			}
		} else {
			targetName = tok.Text
		}
		if p.at(lexer.TokenLBracket) && !p.cur().AfterNL {
			targetTypeArgs = p.parseTypeArgs()
		}
	}
	p.expect(lexer.TokenLBrace, "`{`")

	var methods []*ast.FnDecl
	for !p.at(lexer.TokenRBrace) && !p.at(lexer.TokenEOF) {
		mStart := p.cur().Span
		p.mark(p.pos, lineStart)
		mAttrs := p.parseAttrs()
		p.mark(p.pos, lineStart)
		mPub := p.match(lexer.TokenPub)
		if !p.atMethodFnStart() {
			p.errorAtCur("expected `fn` declaration inside `impl` block")
			p.synchronizeDelim(lexer.TokenRBrace, lexer.TokenRBrace)
			break
		}
		methods = append(methods, p.parseMethodDecl(mStart, mAttrs, mPub))
	}
	p.expect(lexer.TokenRBrace, "`}`")

	return &ast.ImplDecl{
		Attrs:          attrs,
		Pub:            pub,
		TypeParams:     typeParams,
		TypeParamTypes: typeParamTypes,
		InterfaceName:  ifaceName,
		TargetName:     targetName,
		TargetTypeArgs: targetTypeArgs,
		Methods:        methods,
		Span:           p.spanFrom(start),
	}
}

func (p *parser) parseExternBlock(start span.Span, attrs []ast.Attr, pub bool) *ast.ExternBlock {
	p.advance() // consume `extern`
	var abi string
	if p.at(lexer.TokenFn) {
		p.errorAtCur("expected an `extern` block, as in `extern \"C\" { fn ... }`")
		p.synchronizeTopLevel()
		return &ast.ExternBlock{Attrs: attrs, Pub: pub, Span: p.spanFrom(start)}
	}
	if tok, ok := p.expect(lexer.TokenStringLit, "ABI string literal"); ok {
		abi = unquoteString(tok.Text)
	}
	if _, ok := p.expect(lexer.TokenLBrace, "`{`"); !ok {
		p.synchronizeTopLevel()
		return &ast.ExternBlock{Attrs: attrs, Pub: pub, ABI: abi, Span: p.spanFrom(start)}
	}

	var sigs []ast.FnSig
	for !p.at(lexer.TokenRBrace) && !p.at(lexer.TokenEOF) {
		p.mark(p.pos, lineStart)
		if !p.at(lexer.TokenFn) {
			p.errorAtCur("expected `fn` signature inside `extern` block")
			p.synchronizeMember(lexer.TokenRBrace)
			continue
		}
		sigs = append(sigs, p.parseFnSig())
		if !p.match(lexer.TokenSemicolon) && !p.cur().AfterNL && !p.at(lexer.TokenRBrace) && !p.at(lexer.TokenEOF) {
			p.errorAtCur("expected `;` or newline after `fn` signature")
			p.synchronizeMember(lexer.TokenRBrace)
		}
	}
	p.expect(lexer.TokenRBrace, "`}`")

	return &ast.ExternBlock{
		Attrs: attrs,
		Pub:   pub,
		ABI:   abi,
		Sigs:  sigs,
		Span:  p.spanFrom(start),
	}
}

func (p *parser) atReturnTypeOmitted() bool {
	return p.atAny(lexer.TokenLBrace, lexer.TokenEq, lexer.TokenSemicolon, lexer.TokenRBrace, lexer.TokenEOF) ||
		p.cur().AfterNL
}

func (p *parser) parseFnSig() ast.FnSig {
	start := p.cur().Span
	p.advance() // consume `fn`
	var name string
	if tok, ok := p.expect(lexer.TokenIdent, "function name"); ok {
		name = tok.Text
	}
	params := p.parseParamList()
	var retType ast.TypeExpr
	if !p.atReturnTypeOmitted() {
		retType = p.parseType()
	}
	return ast.FnSig{
		Name:       name,
		Params:     params,
		ReturnType: retType,
		Span:       p.spanFrom(start),
	}
}

func (p *parser) atMethodQual() bool {
	if p.at(lexer.TokenMut) || p.at(lexer.TokenMove) {
		return p.peek(1).Kind == lexer.TokenFn
	}
	if p.at(lexer.TokenIdent) && p.cur().Text == "static" {
		return p.peek(1).Kind == lexer.TokenFn
	}
	return false
}

func (p *parser) atMethodSigStart() bool {
	return p.at(lexer.TokenFn) || p.atMethodQual()
}

func (p *parser) atMethodFnStart() bool {
	if p.at(lexer.TokenUnsafe) {
		next := p.peek(1)
		if next.Kind == lexer.TokenFn {
			return true
		}
		if (next.Kind == lexer.TokenMut || next.Kind == lexer.TokenMove || (next.Kind == lexer.TokenIdent && next.Text == "static")) &&
			p.peek(2).Kind == lexer.TokenFn {
			return true
		}
		return false
	}
	return p.atMethodSigStart()
}

func (p *parser) parseMethodQual() (isStatic bool, mode ast.ParamMode, hasExplicit bool) {
	if p.match(lexer.TokenMut) {
		return false, ast.ModeMut, true
	}
	if p.match(lexer.TokenMove) {
		return false, ast.ModeMove, true
	}
	if p.at(lexer.TokenIdent) && p.cur().Text == "static" {
		p.advance()
		return true, ast.ModeRead, false
	}
	return false, ast.ModeRead, false
}

func (p *parser) parseMethodSig() ast.FnSig {
	start := p.cur().Span
	isStatic, selfMode, hasExplicit := p.parseMethodQual()
	sig := p.parseFnSig()
	sig.Span = p.spanFrom(start)
	if !isStatic {
		selfParam := ast.Param{
			Name:            "self",
			Mode:            selfMode,
			IsSelf:          true,
			HasExplicitMode: hasExplicit,
			Span:            start,
		}
		sig.Params = append([]ast.Param{selfParam}, sig.Params...)
	}
	return sig
}

func (p *parser) parseMethodDecl(start span.Span, attrs []ast.Attr, pub bool) *ast.FnDecl {
	isUnsafe := p.match(lexer.TokenUnsafe)
	qStart := p.cur().Span
	isStatic, selfMode, hasExplicit := p.parseMethodQual()
	fn := p.parseFnDeclBody(start, attrs, pub, isUnsafe)
	if !isStatic {
		selfParam := ast.Param{
			Name:            "self",
			Mode:            selfMode,
			IsSelf:          true,
			HasExplicitMode: hasExplicit,
			Span:            qStart,
		}
		fn.Params = append([]ast.Param{selfParam}, fn.Params...)
	}
	return fn
}

func (p *parser) parseFnDecl(start span.Span, attrs []ast.Attr, pub bool) *ast.FnDecl {
	isUnsafe := p.match(lexer.TokenUnsafe)
	return p.parseFnDeclBody(start, attrs, pub, isUnsafe)
}

func (p *parser) parseFnDeclBody(start span.Span, attrs []ast.Attr, pub bool, isUnsafe bool) *ast.FnDecl {
	p.expect(lexer.TokenFn, "`fn`")
	var name string
	if tok, ok := p.expect(lexer.TokenIdent, "function name"); ok {
		name = tok.Text
	}
	var typeParams []string
	var typeParamTypes []ast.TypeExpr
	if p.at(lexer.TokenLBracket) && !p.cur().AfterNL {
		typeParams, typeParamTypes = p.parseTypeParams()
	}
	params := p.parseParamList()
	var retType ast.TypeExpr
	if !p.atReturnTypeOmitted() {
		retType = p.parseType()
	}

	var body *ast.BlockExpr
	isExprBody := false
	if p.at(lexer.TokenLBrace) {
		body = p.parseBlock()
	} else if p.match(lexer.TokenEq) {
		expr := p.parseExpr(true)
		p.match(lexer.TokenSemicolon)
		body = &ast.BlockExpr{
			TailExpr: expr,
			Span:     expr.NodeSpan(),
		}
		isExprBody = true
	} else {
		p.errorAtCur("expected function body `{ ... }` or `= expr`")
	}
	return &ast.FnDecl{
		Attrs:          attrs,
		Pub:            pub,
		Unsafe:         isUnsafe,
		Name:           name,
		TypeParams:     typeParams,
		TypeParamTypes: typeParamTypes,
		Params:         params,
		ReturnType:     retType,
		Body:           body,
		IsExprBody:     isExprBody,
		Span:           p.spanFrom(start),
	}
}

// parseTypeParams parses `[T, N usize]`. types is nil when every parameter is a type.
func (p *parser) parseTypeParams() (params []string, types []ast.TypeExpr) {
	p.mark(p.pos, tightBefore)
	p.expect(lexer.TokenLBracket, "`[`")
	hasConst := false
	for !p.at(lexer.TokenRBracket) && !p.at(lexer.TokenEOF) {
		tok, ok := p.expect(lexer.TokenIdent, "type parameter name")
		if !ok {
			p.synchronizeDelim(lexer.TokenComma, lexer.TokenRBracket)
			if !p.match(lexer.TokenComma) {
				break
			}
			continue
		}
		params = append(params, tok.Text)
		var ct ast.TypeExpr
		if !p.at(lexer.TokenComma) && !p.at(lexer.TokenRBracket) {
			ct = p.parseType()
			hasConst = true
		} else {
			p.checkUpperName(tok, "type parameter name")
		}
		types = append(types, ct)
		if !p.match(lexer.TokenComma) {
			break
		}
	}
	p.expect(lexer.TokenRBracket, "`]`")
	if !hasConst {
		types = nil
	}
	return params, types
}

func (p *parser) parseParamList() []ast.Param {
	p.mark(p.pos, tightBefore)
	p.expect(lexer.TokenLParen, "`(`")
	p.parenDepth++
	var params []ast.Param
	for !p.at(lexer.TokenRParen) && !p.at(lexer.TokenEOF) {
		pStart := p.cur().Span
		mode := ast.ModeRead
		hasExplicit := false
		if p.match(lexer.TokenMut) {
			mode = ast.ModeMut
			hasExplicit = true
		} else if p.match(lexer.TokenMove) {
			mode = ast.ModeMove
			hasExplicit = true
		}

		if p.at(lexer.TokenSelf) {
			p.errorAtCur("explicit `self` parameter is not allowed; use `fn`, `mut fn`, `move fn`, or `static fn`")
			p.advance()
			if !p.at(lexer.TokenComma) && !p.at(lexer.TokenRParen) && !p.at(lexer.TokenEOF) {
				p.parseType()
			}
		} else {
			tok, ok := p.expect(lexer.TokenIdent, "parameter name")
			if !ok {
				p.synchronizeDelim(lexer.TokenComma, lexer.TokenRParen)
				if !p.match(lexer.TokenComma) {
					break
				}
				continue
			}
			typ := p.parseType()
			params = append(params, ast.Param{
				Name:            tok.Text,
				Mode:            mode,
				Type:            typ,
				IsSelf:          false,
				HasExplicitMode: hasExplicit,
				Span:            p.spanFrom(pStart),
			})
		}
		if !p.match(lexer.TokenComma) {
			break
		}
	}
	p.expect(lexer.TokenRParen, "`)`")
	p.parenDepth--
	return params
}

// --- Type Parsing ---

func (p *parser) parseType() ast.TypeExpr {
	start := p.cur().Span
	first := p.parseTypeAtom()
	if !p.at(lexer.TokenPipe) {
		return first
	}
	members := []ast.TypeExpr{first}
	for p.at(lexer.TokenPipe) {
		p.advance()
		members = append(members, p.parseTypeAtom())
	}
	return &ast.UnionType{
		Members: members,
		Span:    p.spanFrom(start),
	}
}

func (p *parser) parseTypeAtom() ast.TypeExpr {
	start := p.cur().Span
	switch p.cur().Kind {
	case lexer.TokenMut:
		p.advance()
		p.expect(lexer.TokenLBracket, "`[`")
		p.mark(p.pos, tightAfter)
		p.expect(lexer.TokenRBracket, "`]`")
		elem := p.parseTypeAtom()
		return &ast.SliceType{
			Mutable: true,
			Elem:    elem,
			Span:    p.spanFrom(start),
		}
	case lexer.TokenLBracket:
		p.advance()
		if p.at(lexer.TokenRBracket) {
			p.mark(p.pos, tightAfter)
			p.advance()
			elem := p.parseTypeAtom()
			return &ast.SliceType{
				Mutable: false,
				Elem:    elem,
				Span:    p.spanFrom(start),
			}
		}
		if p.at(lexer.TokenUnderscore) && p.peek(1).Kind == lexer.TokenRBracket {
			p.advance() // _
			p.mark(p.pos, tightAfter)
			p.advance() // ]
			elem := p.parseTypeAtom()
			return &ast.ArrayType{
				InferredLen: true,
				Elem:        elem,
				Span:        p.spanFrom(start),
			}
		}
		var lenStr string
		var lenExpr ast.Expr
		if p.at(lexer.TokenIntLit) && p.peek(1).Kind == lexer.TokenRBracket {
			tok, _ := p.intLit("array length")
			lenStr = tok.Text
			lenExpr = &ast.IntLitExpr{Raw: tok.Text, Span: tok.Span}
		} else {
			savedBrackets := p.inBrackets
			p.inBrackets = false
			lenExpr = p.parseExpr(false)
			p.inBrackets = savedBrackets
			if id, ok := lenExpr.(*ast.IdentExpr); ok {
				lenStr = id.Name
			}
		}
		p.mark(p.pos, tightAfter)
		p.expect(lexer.TokenRBracket, "`]`")
		elem := p.parseTypeAtom()
		return &ast.ArrayType{
			Len:     lenStr,
			LenExpr: lenExpr,
			Elem:    elem,
			Span:    p.spanFrom(start),
		}
	case lexer.TokenStar:
		p.mark(p.pos, tightAfter)
		p.advance()
		mutable := false
		if p.match(lexer.TokenConst) {
			mutable = false
		} else if p.match(lexer.TokenMut) {
			mutable = true
		} else {
			p.errorAtCur("expected `const` or `mut` after `*` in pointer type")
		}
		elem := p.parseTypeAtom()
		return &ast.PtrType{
			Mutable: mutable,
			Elem:    elem,
			Span:    p.spanFrom(start),
		}
	case lexer.TokenFn:
		p.advance()
		p.mark(p.pos, tightBefore)
		p.expect(lexer.TokenLParen, "`(`")
		p.parenDepth++
		ft := &ast.FnType{}
		for !p.at(lexer.TokenRParen) && !p.at(lexer.TokenEOF) {
			mode := ast.ModeRead
			if p.at(lexer.TokenMut) && p.peek(1).Kind != lexer.TokenLBracket {
				p.advance()
				mode = ast.ModeMut
			} else if p.match(lexer.TokenMove) {
				mode = ast.ModeMove
			}
			ft.Modes = append(ft.Modes, mode)
			ft.Params = append(ft.Params, p.parseType())
			if !p.match(lexer.TokenComma) {
				break
			}
		}
		p.parenDepth--
		p.expect(lexer.TokenRParen, "`)`")
		if startsType(p.cur().Kind) && !p.cur().AfterNL {
			ft.Return = p.parseTypeAtom()
		}
		ft.Span = p.spanFrom(start)
		return ft
	case lexer.TokenLParen:
		p.advance()
		var elems []ast.TypeExpr
		hasComma := false
		for !p.at(lexer.TokenRParen) && !p.at(lexer.TokenEOF) {
			elems = append(elems, p.parseType())
			if !p.match(lexer.TokenComma) {
				break
			}
			hasComma = true
		}
		p.expect(lexer.TokenRParen, "`)`")
		if len(elems) == 0 {
			p.error(p.spanFrom(start), "empty tuple type is not supported; use `void`")
		}
		if len(elems) == 1 && !hasComma {
			return elems[0]
		}
		return &ast.TupleType{
			Elems: elems,
			Span:  p.spanFrom(start),
		}
	case lexer.TokenIdent:
		tok := p.advance()
		name := tok.Text
		if p.at(lexer.TokenDot) && !p.cur().AfterNL && p.peek(1).Kind == lexer.TokenIdent {
			p.advance() // consume `.`
			symTok := p.advance()
			name = name + "." + symTok.Text
		}
		var typeArgs []ast.TypeArg
		if p.at(lexer.TokenLBracket) && !p.cur().AfterNL {
			typeArgs = p.parseTypeArgs()
		}
		return &ast.NamedType{
			Name:     name,
			TypeArgs: typeArgs,
			Span:     p.spanFrom(start),
		}
	default:
		p.errorAtCur(fmt.Sprintf("expected type, found %s", tokenDesc(p.cur())))
		return &ast.NamedType{Name: "<error>", Span: start}
	}
}

func (p *parser) parseTypeArgs() []ast.TypeArg {
	p.mark(p.pos, tightBefore)
	p.expect(lexer.TokenLBracket, "`[`")
	p.parenDepth++
	defer func() { p.parenDepth-- }()
	var args []ast.TypeArg
	for !p.at(lexer.TokenRBracket) && !p.at(lexer.TokenEOF) {
		args = append(args, ast.ExprToTypeArg(p.parseBracketItem()))
		if !p.match(lexer.TokenComma) {
			break
		}
	}
	p.expect(lexer.TokenRBracket, "`]`")
	return args
}

// parseBracketItem parses one item inside `target[...]`: an index, a slice range, or a
// generic argument. Type-only syntax (`[]T`, `*const T`, ...) yields a TypeArgExpr.
func (p *parser) parseBracketItem() ast.Expr {
	saved := p.inBrackets
	p.inBrackets = true
	e := p.parseExpr(true)
	p.inBrackets = saved
	return e
}

func (p *parser) parseBracketTypeAtom() ast.Expr {
	start := p.cur().Span
	return &ast.TypeArgExpr{Type: p.parseTypeAtom(), Span: p.spanFrom(start)}
}

// --- Blocks and Statements ---

func (p *parser) parseBlock() *ast.BlockExpr {
	start := p.cur().Span
	p.expect(lexer.TokenLBrace, "`{`")

	savedParen, savedBrackets := p.parenDepth, p.inBrackets
	p.parenDepth, p.inBrackets = 0, false
	stmts, tailExpr := p.parseStmtList(lexer.TokenRBrace)
	p.parenDepth, p.inBrackets = savedParen, savedBrackets

	p.expect(lexer.TokenRBrace, "`}`")
	return &ast.BlockExpr{
		Stmts:    stmts,
		TailExpr: tailExpr,
		Span:     p.spanFrom(start),
	}
}

func (p *parser) parseStmtList(stopKinds ...lexer.Kind) ([]ast.Stmt, ast.Expr) {
	var stmts []ast.Stmt
	var tailExpr ast.Expr

	for !p.atAny(stopKinds...) && !p.at(lexer.TokenEOF) {
		before := p.pos
		p.mark(p.pos, lineStart)
		switch p.cur().Kind {
		case lexer.TokenLet:
			stmts = append(stmts, p.parseLetStmt(true))
		case lexer.TokenVar:
			stmts = append(stmts, p.parseVarStmt(true))
		case lexer.TokenReturn:
			stmts = append(stmts, p.parseReturnStmt(stopKinds...))
		case lexer.TokenBecome:
			stmts = append(stmts, p.parseBecomeStmt(stopKinds...))
		case lexer.TokenBreak:
			stmts = append(stmts, p.parseBreakStmt(stopKinds...))
		case lexer.TokenContinue:
			stmts = append(stmts, p.parseContinueStmt(stopKinds...))
		case lexer.TokenDefer:
			stmts = append(stmts, p.parseDeferStmt(stopKinds...))
		case lexer.TokenFor:
			stmts = append(stmts, p.parseForStmt())
		case lexer.TokenSemicolon:
			p.advance()
		default:
			stmt, tail := p.parseAssignOrExprStmt(stopKinds...)
			if tail != nil {
				tailExpr = tail
				return stmts, tailExpr
			}
			if stmt != nil {
				stmts = append(stmts, stmt)
			}
		}
		if p.pos == before {
			p.advance()
		}
	}
	return stmts, tailExpr
}

func (p *parser) consumeStmtTerm(stopKinds ...lexer.Kind) {
	if p.match(lexer.TokenSemicolon) {
		return
	}
	if p.cur().AfterNL || p.at(lexer.TokenEOF) || p.atAny(stopKinds...) {
		return
	}
	p.errorAtCur(fmt.Sprintf("expected `;` or newline after statement, found %s", tokenDesc(p.cur())))
	p.synchronizeStmt(stopKinds...)
}

func (p *parser) parseLetStmt(consumeTerm bool) ast.Stmt {
	start := p.cur().Span
	p.advance() // consume `let`

	if p.at(lexer.TokenLParen) {
		return p.parseLetTupleStmt(start, false, consumeTerm)
	}

	var name string
	if p.match(lexer.TokenUnderscore) {
		name = "_"
	} else if tok, ok := p.expect(lexer.TokenIdent, "variable name"); ok {
		name = tok.Text
	}
	var typ ast.TypeExpr
	if !p.at(lexer.TokenEq) && !p.at(lexer.TokenSemicolon) && !p.cur().AfterNL && !p.at(lexer.TokenRBrace) && !p.at(lexer.TokenElse) && !p.at(lexer.TokenEOF) {
		typ = p.parseType()
	}
	p.expect(lexer.TokenEq, "`=`")
	init := p.parseExpr(true)
	if consumeTerm {
		p.consumeStmtTerm(lexer.TokenRBrace, lexer.TokenElse)
	}
	return &ast.LetStmt{
		Name: name,
		Type: typ,
		Init: init,
		Span: p.spanFrom(start),
	}
}

func (p *parser) parseVarStmt(consumeTerm bool) ast.Stmt {
	start := p.cur().Span
	p.advance() // consume `var`

	if p.at(lexer.TokenLParen) {
		return p.parseLetTupleStmt(start, true, consumeTerm)
	}

	var name string
	if p.match(lexer.TokenUnderscore) {
		name = "_"
	} else if tok, ok := p.expect(lexer.TokenIdent, "variable name"); ok {
		name = tok.Text
	}
	var typ ast.TypeExpr
	if !p.at(lexer.TokenEq) && !p.at(lexer.TokenSemicolon) && !p.cur().AfterNL && !p.at(lexer.TokenRBrace) && !p.at(lexer.TokenElse) && !p.at(lexer.TokenEOF) {
		typ = p.parseType()
	}
	var init ast.Expr
	if p.match(lexer.TokenEq) {
		init = p.parseExpr(true)
	} else if typ == nil {
		p.errorAtCur("expected type or `=` in `var` declaration")
	}
	if consumeTerm {
		p.consumeStmtTerm(lexer.TokenRBrace, lexer.TokenElse)
	}
	return &ast.VarStmt{
		Name: name,
		Type: typ,
		Init: init,
		Span: p.spanFrom(start),
	}
}

func (p *parser) parseLetTupleStmt(start span.Span, mutable bool, consumeTerm bool) ast.Stmt {
	p.expect(lexer.TokenLParen, "`(`")
	p.parenDepth++
	var names []string
	for !p.at(lexer.TokenRParen) && !p.at(lexer.TokenEOF) {
		if p.match(lexer.TokenUnderscore) {
			names = append(names, "_")
		} else if tok, ok := p.expect(lexer.TokenIdent, "tuple binding name"); ok {
			names = append(names, tok.Text)
		} else {
			p.synchronizeDelim(lexer.TokenComma, lexer.TokenRParen)
			if !p.match(lexer.TokenComma) {
				break
			}
			continue
		}
		if !p.match(lexer.TokenComma) {
			break
		}
	}
	p.expect(lexer.TokenRParen, "`)`")
	p.parenDepth--
	p.expect(lexer.TokenEq, "`=`")
	init := p.parseExpr(true)
	if consumeTerm {
		p.consumeStmtTerm(lexer.TokenRBrace, lexer.TokenElse)
	}
	return &ast.LetTupleStmt{
		Names:   names,
		Mutable: mutable,
		Init:    init,
		Span:    p.spanFrom(start),
	}
}

func (p *parser) parseReturnStmt(stopKinds ...lexer.Kind) ast.Stmt {
	start := p.cur().Span
	p.advance() // consume `return`
	var val ast.Expr
	if !p.cur().AfterNL && !p.at(lexer.TokenSemicolon) && !p.at(lexer.TokenEOF) && !p.atAny(stopKinds...) {
		val = p.parseExpr(true)
	}
	p.consumeStmtTerm(stopKinds...)
	return &ast.ReturnStmt{
		Value: val,
		Span:  p.spanFrom(start),
	}
}

func (p *parser) parseBecomeStmt(stopKinds ...lexer.Kind) ast.Stmt {
	start := p.cur().Span
	p.advance() // consume `become`
	call := p.parseExpr(true)
	switch call.(type) {
	case *ast.CallExpr, *ast.MethodCallExpr, *ast.TypeAssocExpr, *ast.IdentExpr, *ast.FieldExpr:
	default:
		p.error(call.NodeSpan(), "expected call expression after `become`")
	}
	p.consumeStmtTerm(stopKinds...)
	return &ast.BecomeStmt{
		Call: call,
		Span: p.spanFrom(start),
	}
}

func (p *parser) parseBreakStmt(stopKinds ...lexer.Kind) ast.Stmt {
	start := p.cur().Span
	p.advance() // consume `break`
	p.consumeStmtTerm(stopKinds...)
	return &ast.BreakStmt{Span: p.spanFrom(start)}
}

func (p *parser) parseContinueStmt(stopKinds ...lexer.Kind) ast.Stmt {
	start := p.cur().Span
	p.advance() // consume `continue`
	p.consumeStmtTerm(stopKinds...)
	return &ast.ContinueStmt{Span: p.spanFrom(start)}
}

func (p *parser) parseDeferStmt(stopKinds ...lexer.Kind) ast.Stmt {
	start := p.cur().Span
	p.advance() // consume `defer`
	var body *ast.BlockExpr
	if p.at(lexer.TokenLBrace) {
		body = p.parseBlock()
	} else {
		expr := p.parseExpr(true)
		p.consumeStmtTerm(stopKinds...)
		body = &ast.BlockExpr{
			Stmts: []ast.Stmt{&ast.ExprStmt{Expr: expr, Span: expr.NodeSpan()}},
			Span:  expr.NodeSpan(),
		}
	}
	return &ast.DeferStmt{Body: body, Span: p.spanFrom(start)}
}

func (p *parser) parseForStmt() ast.Stmt {
	start := p.cur().Span
	p.advance() // consume `for`

	// Infinite loop `for { ... }`
	if p.at(lexer.TokenLBrace) {
		body := p.parseBlock()
		return &ast.WhileStmt{
			Cond: &ast.BoolLitExpr{Value: true, Span: start},
			Body: body,
			Span: p.spanFrom(start),
		}
	}

	// 1-var `for x in iter { ... }`
	if (p.at(lexer.TokenIdent) || p.at(lexer.TokenUnderscore)) &&
		p.peek(1).Kind == lexer.TokenIdent && p.peek(1).Text == "in" {
		vTok := p.advance()
		p.advance() // consume `in`
		iter := p.parseExpr(false)
		var body *ast.BlockExpr
		if p.at(lexer.TokenLBrace) {
			body = p.parseBlock()
		} else {
			p.errorAtCur("expected `{` for `for` body")
		}
		return &ast.ForInStmt{
			ValVar: vTok.Text,
			Iter:   iter,
			Body:   body,
			Span:   p.spanFrom(start),
		}
	}

	// 2-var `for i, x in iter { ... }`
	if (p.at(lexer.TokenIdent) || p.at(lexer.TokenUnderscore)) &&
		p.peek(1).Kind == lexer.TokenComma &&
		(p.peek(2).Kind == lexer.TokenIdent || p.peek(2).Kind == lexer.TokenUnderscore) &&
		p.peek(3).Kind == lexer.TokenIdent && p.peek(3).Text == "in" {
		kTok := p.advance()
		p.advance() // consume `,`
		vTok := p.advance()
		p.advance() // consume `in`
		iter := p.parseExpr(false)
		var body *ast.BlockExpr
		if p.at(lexer.TokenLBrace) {
			body = p.parseBlock()
		} else {
			p.errorAtCur("expected `{` for `for` body")
		}
		return &ast.ForInStmt{
			KeyVar: kTok.Text,
			ValVar: vTok.Text,
			Iter:   iter,
			Body:   body,
			Span:   p.spanFrom(start),
		}
	}

	// 3-clause `for init; cond; post { ... }` or condition-only `for cond { ... }`
	var initStmt ast.Stmt
	if !p.at(lexer.TokenSemicolon) {
		switch p.cur().Kind {
		case lexer.TokenVar:
			initStmt = p.parseVarStmt(false)
		case lexer.TokenLet:
			initStmt = p.parseLetStmt(false)
		default:
			initStmt = p.parseSimpleAssignOrExprStmt()
			if p.at(lexer.TokenLBrace) {
				if es, ok := initStmt.(*ast.ExprStmt); ok {
					body := p.parseBlock()
					return &ast.WhileStmt{
						Cond: es.Expr,
						Body: body,
						Span: p.spanFrom(start),
					}
				}
			}
		}
	}
	p.expect(lexer.TokenSemicolon, "`;`")

	var cond ast.Expr
	if !p.at(lexer.TokenSemicolon) {
		cond = p.parseExpr(false)
	}
	p.expect(lexer.TokenSemicolon, "`;`")

	var post ast.Stmt
	if !p.at(lexer.TokenLBrace) && !p.at(lexer.TokenEOF) {
		post = p.parseSimpleAssignOrExprStmt()
	}

	var body *ast.BlockExpr
	if p.at(lexer.TokenLBrace) {
		body = p.parseBlock()
	} else {
		p.errorAtCur("expected `{` for `for` body")
	}
	return &ast.ForClauseStmt{
		Init: initStmt,
		Cond: cond,
		Post: post,
		Body: body,
		Span: p.spanFrom(start),
	}
}

func (p *parser) parseSimpleAssignOrExprStmt() ast.Stmt {
	start := p.cur().Span
	lhs := p.parseExpr(false)
	if op, ok := parseAssignOp(p.cur().Kind); ok {
		p.advance()
		rhs := p.parseExpr(false)
		return &ast.AssignStmt{
			LHS:  lhs,
			Op:   op,
			RHS:  rhs,
			Span: p.spanFrom(start),
		}
	}
	return &ast.ExprStmt{
		Expr: lhs,
		Span: p.spanFrom(start),
	}
}

func (p *parser) parseAssignOrExprStmt(stopKinds ...lexer.Kind) (ast.Stmt, ast.Expr) {
	start := p.cur().Span
	lhs := p.parseExpr(true)

	if op, ok := parseAssignOp(p.cur().Kind); ok {
		p.advance()
		rhs := p.parseExpr(true)
		p.consumeStmtTerm(stopKinds...)
		return &ast.AssignStmt{
			LHS:  lhs,
			Op:   op,
			RHS:  rhs,
			Span: p.spanFrom(start),
		}, nil
	}

	if p.at(lexer.TokenSemicolon) {
		p.mark(p.pos, keepSemi)
		p.advance()
		return &ast.ExprStmt{
			Expr: lhs,
			Span: p.spanFrom(start),
		}, nil
	}

	if p.atAny(stopKinds...) {
		return nil, lhs
	}

	if p.cur().AfterNL || isBlockEndingExpr(lhs) || p.at(lexer.TokenEOF) {
		return &ast.ExprStmt{
			Expr: lhs,
			Span: lhs.NodeSpan(),
		}, nil
	}

	p.errorAtCur(fmt.Sprintf("expected `;`, newline, or `}` after expression, found %s", tokenDesc(p.cur())))
	p.synchronizeStmt(stopKinds...)
	return &ast.ExprStmt{
		Expr: lhs,
		Span: p.spanFrom(start),
	}, nil
}

func parseAssignOp(k lexer.Kind) (ast.AssignOp, bool) {
	switch k {
	case lexer.TokenEq:
		return ast.AssignEq, true
	case lexer.TokenPlusEq:
		return ast.AssignPlusEq, true
	case lexer.TokenMinusEq:
		return ast.AssignMinusEq, true
	case lexer.TokenPipeEq:
		return ast.AssignPipeEq, true
	case lexer.TokenAmpEq:
		return ast.AssignAmpEq, true
	case lexer.TokenCaretEq:
		return ast.AssignCaretEq, true
	case lexer.TokenShlEq:
		return ast.AssignShlEq, true
	case lexer.TokenShrEq:
		return ast.AssignShrEq, true
	default:
		return 0, false
	}
}

func isBlockEndingExpr(e ast.Expr) bool {
	switch e.(type) {
	case *ast.IfExpr, *ast.SwitchExpr, *ast.UnsafeExpr, *ast.BlockExpr:
		return true
	default:
		return false
	}
}

func (p *parser) synchronizeStmt(stopKinds ...lexer.Kind) {
	for !p.at(lexer.TokenEOF) {
		if p.match(lexer.TokenSemicolon) {
			return
		}
		if p.cur().AfterNL || p.atAny(stopKinds...) {
			return
		}
		switch p.cur().Kind {
		case lexer.TokenRBrace, lexer.TokenLet, lexer.TokenVar, lexer.TokenReturn,
			lexer.TokenBecome, lexer.TokenBreak, lexer.TokenContinue, lexer.TokenDefer, lexer.TokenFor:
			return
		}
		if p.atTopDeclStart() {
			return
		}
		p.advance()
	}
}

func (p *parser) synchronizeDelim(comma, closeKind lexer.Kind) {
	for !p.at(lexer.TokenEOF) {
		if p.at(comma) || p.at(closeKind) {
			return
		}
		if p.atTopDeclStart() {
			return
		}
		p.advance()
	}
}

// --- Expression Parser (Cascade -> Range -> Coalesce -> Pratt Binary -> Unary -> Postfix -> Primary) ---

func (p *parser) parseExpr(allowStructLit bool) ast.Expr {
	return p.parseCascade(allowStructLit)
}

func (p *parser) parseCascade(allowStructLit bool) ast.Expr {
	target := p.parseRange(allowStructLit)
	if !p.at(lexer.TokenDotDot) {
		return target
	}

	var steps []ast.CascadeStep
	for p.at(lexer.TokenDotDot) {
		sStart := p.cur().Span
		p.mark(p.pos, tightAfter)
		p.advance() // consume `..`

		if p.match(lexer.TokenLBracket) {
			p.parenDepth++
			idx := p.parseExpr(true)
			p.expect(lexer.TokenRBracket, "`]`")
			p.parenDepth--
			op, ok := parseAssignOp(p.cur().Kind)
			if !ok {
				p.errorAtCur("expected assignment operator (`=`, `+=`, etc.) after cascade index")
				op = ast.AssignEq
			} else {
				p.advance()
			}
			val := p.parseCoalesce(true)
			steps = append(steps, ast.CascadeStep{
				Kind:  ast.CascadeIndexAssign,
				Index: idx,
				Op:    op,
				Value: val,
				Span:  p.spanFrom(sStart),
			})
			continue
		}

		memberTok, ok := p.expectMemberName("cascade field or method name")
		if !ok {
			break
		}
		if op, ok := parseAssignOp(p.cur().Kind); ok {
			p.advance()
			val := p.parseCoalesce(true)
			steps = append(steps, ast.CascadeStep{
				Kind:  ast.CascadeFieldAssign,
				Name:  memberTok.Text,
				Op:    op,
				Value: val,
				Span:  p.spanFrom(sStart),
			})
		} else if p.at(lexer.TokenLParen) && !p.cur().AfterNL {
			args := p.parseCallArgs()
			steps = append(steps, ast.CascadeStep{
				Kind:      ast.CascadeCall,
				Name:      memberTok.Text,
				HasParens: true,
				Args:      args,
				Span:      p.spanFrom(sStart),
			})
		} else {
			steps = append(steps, ast.CascadeStep{
				Kind:      ast.CascadeCall,
				Name:      memberTok.Text,
				HasParens: false,
				Span:      p.spanFrom(sStart),
			})
		}
	}

	return &ast.CascadeExpr{
		Target: target,
		Steps:  steps,
		Span: span.Span{
			File:  p.file,
			Start: target.NodeSpan().Start,
			End:   p.prev().Span.End,
		},
	}
}

func (p *parser) parseRange(allowStructLit bool) ast.Expr {
	left := p.parseCoalesce(allowStructLit)
	if p.at(lexer.TokenDotDotLT) || p.at(lexer.TokenDotDotEq) {
		tok := p.advance()
		inclusive := tok.Kind == lexer.TokenDotDotEq
		if p.at(lexer.TokenRBracket) && !inclusive { // `a[lo..<]`
			return &ast.RangeExpr{Lo: left, Span: span.Span{
				File:  p.file,
				Start: left.NodeSpan().Start,
				End:   tok.Span.End,
			}}
		}
		right := p.parseCoalesce(allowStructLit)
		return &ast.RangeExpr{
			Lo:        left,
			Hi:        right,
			Inclusive: inclusive,
			Span: span.Span{
				File:  p.file,
				Start: left.NodeSpan().Start,
				End:   right.NodeSpan().End,
			},
		}
	}
	return left
}

func (p *parser) parseCoalesce(allowStructLit bool) ast.Expr {
	left := p.parseBinary(1, allowStructLit)
	if p.at(lexer.TokenQuestionQuestion) {
		p.advance()
		right := p.parseCoalesce(allowStructLit) // right-associative
		return &ast.CoalesceExpr{
			Left:  left,
			Right: right,
			Span: span.Span{
				File:  p.file,
				Start: left.NodeSpan().Start,
				End:   right.NodeSpan().End,
			},
		}
	}
	return left
}

func (p *parser) parseBinary(minPrec int, allowStructLit bool) ast.Expr {
	left := p.parseUnary(allowStructLit)

	for {
		if !p.continuesLine() {
			break
		}
		if minPrec <= 3 && p.atWord("is") && (!p.cur().AfterNL || p.parenDepth > 0) {
			p.advance() // consume `is`
			negated := false
			if p.atWord("not") && !p.peek(1).AfterNL && startsType(p.peek(1).Kind) {
				p.advance()
				negated = true
			}
			var target ast.TypeExpr
			if p.at(lexer.TokenNone) {
				tok := p.advance()
				p.error(tok.Span, "expected type after `is` (use `None` for the type or `== none` for value comparison)")
				target = &ast.NamedType{Name: "None", Span: tok.Span}
			} else {
				target = p.parseType()
			}
			left = &ast.TypeTestExpr{
				Value:  left,
				Target: target,
				Span: span.Span{
					File:  p.file,
					Start: left.NodeSpan().Start,
					End:   target.NodeSpan().End,
				},
			}
			if negated {
				left = &ast.UnaryExpr{Op: ast.UnaryNot, Operand: left, Span: left.NodeSpan()}
			}
			continue
		}
		op, prec, ok := binaryOpInfo(p.cur().Kind)
		if !ok || prec < minPrec {
			break
		}
		p.advance()
		right := p.parseBinary(prec+1, allowStructLit)
		left = &ast.BinaryExpr{
			Op:    op,
			Left:  left,
			Right: right,
			Span: span.Span{
				File:  p.file,
				Start: left.NodeSpan().Start,
				End:   right.NodeSpan().End,
			},
		}
	}
	return left
}

func binaryOpInfo(k lexer.Kind) (ast.BinaryOp, int, bool) {
	switch k {
	case lexer.TokenOrOr:
		return ast.BinLogOr, 1, true
	case lexer.TokenAndAnd:
		return ast.BinLogAnd, 2, true
	case lexer.TokenEqEq:
		return ast.BinEq, 3, true
	case lexer.TokenBangEq:
		return ast.BinNe, 3, true
	case lexer.TokenLT:
		return ast.BinLt, 3, true
	case lexer.TokenLE:
		return ast.BinLe, 3, true
	case lexer.TokenGT:
		return ast.BinGt, 3, true
	case lexer.TokenGE:
		return ast.BinGe, 3, true
	case lexer.TokenPipe:
		return ast.BinBitOr, 4, true
	case lexer.TokenCaret:
		return ast.BinBitXor, 5, true
	case lexer.TokenAmp:
		return ast.BinBitAnd, 6, true
	case lexer.TokenShl:
		return ast.BinShl, 7, true
	case lexer.TokenShr:
		return ast.BinShr, 7, true
	case lexer.TokenPlus:
		return ast.BinAdd, 8, true
	case lexer.TokenMinus:
		return ast.BinSub, 8, true
	case lexer.TokenStar:
		return ast.BinMul, 9, true
	case lexer.TokenSlash:
		return ast.BinDiv, 9, true
	case lexer.TokenPercent:
		return ast.BinMod, 9, true
	default:
		return 0, 0, false
	}
}

// startsType reports whether k can begin a type expression.
func startsType(k lexer.Kind) bool {
	switch k {
	case lexer.TokenIdent, lexer.TokenMut, lexer.TokenLBracket, lexer.TokenStar, lexer.TokenLParen, lexer.TokenFn:
		return true
	default:
		return false
	}
}

func (p *parser) parseUnary(allowStructLit bool) ast.Expr {
	start := p.cur().Span
	if p.inBrackets && p.at(lexer.TokenStar) && (p.peek(1).Kind == lexer.TokenConst || p.peek(1).Kind == lexer.TokenMut) {
		return p.parseBracketTypeAtom()
	}
	if p.atAny(lexer.TokenMinus, lexer.TokenBang, lexer.TokenTilde, lexer.TokenStar, lexer.TokenAmp) {
		p.mark(p.pos, tightAfter)
	}
	switch p.cur().Kind {
	case lexer.TokenMinus:
		p.advance()
		operand := p.parseUnary(allowStructLit)
		return &ast.UnaryExpr{
			Op:      ast.UnaryNeg,
			Operand: operand,
			Span:    p.spanFrom(start),
		}
	case lexer.TokenBang:
		p.advance()
		operand := p.parseUnary(allowStructLit)
		return &ast.UnaryExpr{
			Op:      ast.UnaryNot,
			Operand: operand,
			Span:    p.spanFrom(start),
		}
	case lexer.TokenTilde:
		p.advance()
		operand := p.parseUnary(allowStructLit)
		return &ast.UnaryExpr{
			Op:      ast.UnaryBitNot,
			Operand: operand,
			Span:    p.spanFrom(start),
		}
	case lexer.TokenStar:
		p.advance()
		operand := p.parseUnary(allowStructLit)
		return &ast.UnaryExpr{
			Op:      ast.UnaryDeref,
			Operand: operand,
			Span:    p.spanFrom(start),
		}
	case lexer.TokenAmp:
		p.advance()
		op := ast.UnaryAddrOf
		if p.match(lexer.TokenMut) {
			op = ast.UnaryAddrOfMut
		}
		operand := p.parseUnary(allowStructLit)
		return &ast.UnaryExpr{
			Op:      op,
			Operand: operand,
			Span:    p.spanFrom(start),
		}
	case lexer.TokenMove:
		p.advance()
		operand := p.parseUnary(allowStructLit)
		return &ast.UnaryExpr{
			Op:      ast.UnaryMove,
			Operand: operand,
			Span:    p.spanFrom(start),
		}
	default:
		return p.parsePostfix(allowStructLit)
	}
}

func (p *parser) parsePostfix(allowStructLit bool) ast.Expr {
	expr := p.parsePrimary(allowStructLit)
	for {
		switch p.cur().Kind {
		case lexer.TokenLParen:
			if p.cur().AfterNL {
				return expr
			}
			args := p.parseCallArgs()
			expr = &ast.CallExpr{
				Callee: expr,
				Args:   args,
				Span: span.Span{
					File:  p.file,
					Start: expr.NodeSpan().Start,
					End:   p.prev().Span.End,
				},
			}
		case lexer.TokenDot:
			if p.cur().AfterNL && p.parenDepth == 0 && p.looksLikeDotArmStart() {
				return expr
			}
			p.advance() // `.` continues across newlines
			if p.at(lexer.TokenIntLit) {
				idxTok := p.advance()
				idx, err := strconv.Atoi(idxTok.Text)
				if err != nil || idx < 0 {
					p.error(idxTok.Span, fmt.Sprintf("invalid tuple index %q", idxTok.Text))
				}
				expr = &ast.TupleIndexExpr{
					Target:    expr,
					Index:     idx,
					IndexText: idxTok.Text,
					Span: span.Span{
						File:  p.file,
						Start: expr.NodeSpan().Start,
						End:   idxTok.Span.End,
					},
				}
				continue
			}
			if p.at(lexer.TokenFloatLit) {
				if first, second, ok := splitTupleFloat(p.cur()); ok {
					tok := p.advance()
					idx1, _ := strconv.Atoi(first)
					idx2, _ := strconv.Atoi(second)
					dotPos := tok.Span.Start + uint32(len(first))
					expr = &ast.TupleIndexExpr{
						Target:    expr,
						Index:     idx1,
						IndexText: first,
						Span: span.Span{
							File:  p.file,
							Start: expr.NodeSpan().Start,
							End:   dotPos,
						},
					}
					expr = &ast.TupleIndexExpr{
						Target:    expr,
						Index:     idx2,
						IndexText: second,
						Span: span.Span{
							File:  p.file,
							Start: expr.NodeSpan().Start,
							End:   tok.Span.End,
						},
					}
					continue
				}
			}
			memberTok, ok := p.expectMemberName("field, method, or tuple index")
			if !ok {
				return expr
			}
			if p.at(lexer.TokenLParen) && !p.cur().AfterNL {
				args := p.parseCallArgs()
				expr = &ast.MethodCallExpr{
					Receiver: expr,
					Method:   memberTok.Text,
					Args:     args,
					Span: span.Span{
						File:  p.file,
						Start: expr.NodeSpan().Start,
						End:   p.prev().Span.End,
					},
				}
			} else {
				expr = &ast.FieldExpr{
					Target: expr,
					Field:  memberTok.Text,
					Span: span.Span{
						File:  p.file,
						Start: expr.NodeSpan().Start,
						End:   memberTok.Span.End,
					},
				}
			}
		case lexer.TokenArrow:
			p.advance() // `->` continues across newlines
			memberTok, ok := p.expectMemberName("field name after `->`")
			if !ok {
				return expr
			}
			expr = &ast.PtrFieldExpr{
				Ptr:       expr,
				Field:     memberTok.Text,
				FieldSpan: memberTok.Span,
				Span: span.Span{
					File:  p.file,
					Start: expr.NodeSpan().Start,
					End:   memberTok.Span.End,
				},
			}
		case lexer.TokenLBracket:
			if p.cur().AfterNL {
				return expr
			}
			expr = p.parseBrackets(expr)
		case lexer.TokenQuestion:
			if p.cur().AfterNL {
				return expr
			}
			p.mark(p.pos, tightBefore)
			q := p.advance()
			expr = &ast.TryExpr{
				Expr: expr,
				Span: span.Span{
					File:  p.file,
					Start: expr.NodeSpan().Start,
					End:   q.Span.End,
				},
			}
		case lexer.TokenLBrace:
			if allowStructLit && !p.cur().AfterNL {
				if fe, ok := expr.(*ast.FieldExpr); ok {
					if id, ok2 := fe.Target.(*ast.IdentExpr); ok2 && len(fe.Field) > 0 && fe.Field[0] >= 'A' && fe.Field[0] <= 'Z' {
						expr = p.parseStructLit(lexer.Token{Text: id.Name + "." + fe.Field, Span: fe.Span})
						continue
					}
				}
			}
			return expr
		default:
			return expr
		}
	}
}

// parseBrackets parses `target[index]`, `target[lo..<hi]`, or `target[T1, T2]`.
func (p *parser) parseBrackets(target ast.Expr) ast.Expr {
	p.mark(p.pos, tightBefore)
	p.advance() // consume `[`
	p.parenDepth++
	spanHere := func() span.Span {
		return span.Span{File: p.file, Start: target.NodeSpan().Start, End: p.prev().Span.End}
	}
	closeSlice := func(lo, hi ast.Expr) ast.Expr {
		p.expect(lexer.TokenRBracket, "`]`")
		p.parenDepth--
		return &ast.SliceExpr{Target: target, Lo: lo, Hi: hi, Span: spanHere()}
	}
	optHi := func() ast.Expr {
		if p.at(lexer.TokenRBracket) {
			return nil
		}
		return p.parseCoalesce(true)
	}
	if p.at(lexer.TokenDotDotLT) {
		p.advance()
		return closeSlice(nil, optHi())
	}
	first := p.parseBracketItem()
	if rng, ok := first.(*ast.RangeExpr); ok {
		if rng.Inclusive {
			p.error(rng.Span, "slices take a half-open range; write `a[lo..<hi]`")
		}
		return closeSlice(rng.Lo, rng.Hi)
	}
	items := []ast.Expr{first}
	for p.match(lexer.TokenComma) {
		if p.at(lexer.TokenRBracket) {
			break
		}
		items = append(items, p.parseBracketItem())
	}
	p.expect(lexer.TokenRBracket, "`]`")
	p.parenDepth--
	if len(items) == 1 && !ast.OnlyTypeSyntax(first) {
		return &ast.IndexExpr{Target: target, Index: first, Span: spanHere()}
	}
	args := make([]ast.TypeArg, len(items))
	for i, it := range items {
		args[i] = ast.ExprToTypeArg(it)
	}
	return &ast.GenericInstExpr{Target: target, Args: args, Span: spanHere()}
}

func splitTupleFloat(tok lexer.Token) (string, string, bool) {
	s := tok.Text
	if strings.ContainsAny(s, "eE_") {
		return "", "", false
	}
	dot := strings.IndexByte(s, '.')
	if dot <= 0 || dot >= len(s)-1 {
		return "", "", false
	}
	first := s[:dot]
	second := s[dot+1:]
	for i := 0; i < len(first); i++ {
		if first[i] < '0' || first[i] > '9' {
			return "", "", false
		}
	}
	for i := 0; i < len(second); i++ {
		if second[i] < '0' || second[i] > '9' {
			return "", "", false
		}
	}
	return first, second, true
}

// parseClosureExpr parses `|| body` or `|p1, p2| body`.
func (p *parser) parseClosureExpr(allowStructLit bool) ast.Expr {
	start := p.cur().Span
	var params []ast.Param
	if p.match(lexer.TokenOrOr) {
		// zero-parameter closure `|| ...`
	} else {
		p.expect(lexer.TokenPipe, "`|`")
		for !p.at(lexer.TokenPipe) && !p.at(lexer.TokenEOF) {
			pStart := p.cur().Span
			mode := ast.ModeRead
			hasMode := false
			if p.match(lexer.TokenMut) {
				mode = ast.ModeMut
				hasMode = true
			} else if p.match(lexer.TokenMove) {
				mode = ast.ModeMove
				hasMode = true
			}
			nameTok, _ := p.expect(lexer.TokenIdent, "parameter name")
			var pType ast.TypeExpr
			if !p.atAny(lexer.TokenComma, lexer.TokenPipe, lexer.TokenEOF) {
				pType = p.parseTypeAtom()
			}
			params = append(params, ast.Param{
				Name:            nameTok.Text,
				Mode:            mode,
				Type:            pType,
				HasExplicitMode: hasMode,
				Span:            p.spanFrom(pStart),
			})
			if !p.match(lexer.TokenComma) {
				break
			}
		}
		p.expect(lexer.TokenPipe, "`|`")
	}
	var body *ast.BlockExpr
	if p.at(lexer.TokenLBrace) {
		body = p.parseBlock()
	} else {
		expr := p.parseExpr(allowStructLit)
		body = &ast.BlockExpr{
			TailExpr: expr,
			Span:     expr.NodeSpan(),
		}
	}
	return &ast.ClosureExpr{
		Params: params,
		Body:   body,
		Span:   p.spanFrom(start),
	}
}

func (p *parser) parsePrimary(allowStructLit bool) ast.Expr {
	start := p.cur().Span
	if p.inBrackets && p.atAny(lexer.TokenMut, lexer.TokenLBracket, lexer.TokenFn) {
		return p.parseBracketTypeAtom()
	}
	switch p.cur().Kind {
	case lexer.TokenDot:
		return p.parseEnumShorthand()
	case lexer.TokenIntLit:
		tok, _ := p.intLit("integer literal")
		return &ast.IntLitExpr{Raw: tok.Text, Span: tok.Span}
	case lexer.TokenFloatLit:
		tok := p.advance()
		return &ast.FloatLitExpr{Raw: tok.Text, Span: tok.Span}
	case lexer.TokenStringLit:
		tok := p.advance()
		return &ast.StringLitExpr{
			Value: unquoteString(tok.Text),
			Raw:   tok.Text,
			Span:  tok.Span,
		}
	case lexer.TokenFStringLit:
		return p.parseFString(p.advance())
	case lexer.TokenCharLit:
		tok := p.advance()
		return &ast.CharLitExpr{
			Value: unquoteChar(tok.Text),
			Raw:   tok.Text,
			Span:  tok.Span,
		}
	case lexer.TokenTrue:
		tok := p.advance()
		return &ast.BoolLitExpr{Value: true, Span: tok.Span}
	case lexer.TokenFalse:
		tok := p.advance()
		return &ast.BoolLitExpr{Value: false, Span: tok.Span}
	case lexer.TokenNone:
		tok := p.advance()
		return &ast.NoneExpr{Span: tok.Span}
	case lexer.TokenSelf:
		tok := p.advance()
		return &ast.SelfExpr{Span: tok.Span}
	case lexer.TokenLParen:
		p.advance()
		p.parenDepth++
		if p.at(lexer.TokenRParen) {
			p.advance()
			p.parenDepth--
			p.error(p.spanFrom(start), "empty tuple literal is not supported")
			return &ast.TupleLitExpr{Span: p.spanFrom(start)}
		}
		first := p.parseExpr(true)
		if p.match(lexer.TokenComma) {
			elems := []ast.Expr{first}
			for !p.at(lexer.TokenRParen) && !p.at(lexer.TokenEOF) {
				elems = append(elems, p.parseExpr(true))
				if !p.match(lexer.TokenComma) {
					break
				}
			}
			p.expect(lexer.TokenRParen, "`)`")
			p.parenDepth--
			return &ast.TupleLitExpr{
				Elems: elems,
				Span:  p.spanFrom(start),
			}
		}
		p.expect(lexer.TokenRParen, "`)`")
		p.parenDepth--
		return first
	case lexer.TokenLBracket:
		return p.parseArrayLit()
	case lexer.TokenLBrace:
		return p.parseBlock()
	case lexer.TokenPipe, lexer.TokenOrOr:
		return p.parseClosureExpr(allowStructLit)
	case lexer.TokenIf:
		return p.parseIfExpr()
	case lexer.TokenUnsafe:
		p.advance()
		var body *ast.BlockExpr
		if p.at(lexer.TokenLBrace) {
			body = p.parseBlock()
		} else {
			p.errorAtCur("expected `{` after `unsafe`")
		}
		return &ast.UnsafeExpr{
			Body: body,
			Span: p.spanFrom(start),
		}
	case lexer.TokenReturn:
		p.advance()
		var val ast.Expr
		if !p.cur().AfterNL && !p.atAny(lexer.TokenSemicolon, lexer.TokenRBrace, lexer.TokenRParen, lexer.TokenRBracket, lexer.TokenComma, lexer.TokenEOF) {
			val = p.parseExpr(allowStructLit)
		}
		sp := p.spanFrom(start)
		return &ast.DivergeExpr{Stmt: &ast.ReturnStmt{Value: val, Span: sp}, Span: sp}
	case lexer.TokenBreak:
		p.advance()
		sp := p.spanFrom(start)
		return &ast.DivergeExpr{Stmt: &ast.BreakStmt{Span: sp}, Span: sp}
	case lexer.TokenContinue:
		p.advance()
		sp := p.spanFrom(start)
		return &ast.DivergeExpr{Stmt: &ast.ContinueStmt{Span: sp}, Span: sp}
	case lexer.TokenIdent:
		// Check `asm(...)`.
		if p.cur().Text == "asm" && p.peek(1).Kind == lexer.TokenLParen && !p.peek(1).AfterNL {
			return p.parseAsmExpr()
		}

		// `spawn callee(args...)`. Two names in a row have no other meaning.
		if p.cur().Text == "spawn" && p.peek(1).Kind == lexer.TokenIdent && !p.peek(1).AfterNL {
			p.advance()
			call := p.parsePostfix(allowStructLit)
			return &ast.SpawnExpr{Call: call, Span: p.spanFrom(start)}
		}

		// `thread.scope { ... }`: lexical scoped parallel borrowing block.
		if p.cur().Text == "thread" &&
			p.peek(1).Kind == lexer.TokenDot && !p.peek(1).AfterNL &&
			p.peek(2).Kind == lexer.TokenIdent && p.peek(2).Text == "scope" &&
			p.peek(3).Kind == lexer.TokenLBrace && !p.peek(3).AfterNL {
			p.advance() // thread
			p.advance() // .
			p.advance() // scope
			body := p.parseBlock()
			return &ast.ScopeExpr{Body: body, Span: p.spanFrom(start)}
		}

		tok := p.advance()

		// Check `bitcast(DstType, src)`.
		if tok.Text == "bitcast" && p.at(lexer.TokenLParen) && !p.cur().AfterNL {
			return p.parseBitcastCall(tok)
		}

		// Check `size_of(Type)`.
		if tok.Text == "size_of" && p.at(lexer.TokenLParen) && !p.cur().AfterNL {
			p.mark(p.pos, tightBefore)
			p.advance() // consume `(`
			p.parenDepth++
			t := p.parseType()
			p.expect(lexer.TokenRParen, "`)`")
			p.parenDepth--
			return &ast.SizeOfExpr{
				Type: t,
				Span: p.spanFrom(start),
			}
		}
		if tok.Text == "offset_of" && p.at(lexer.TokenLParen) && !p.cur().AfterNL {
			p.mark(p.pos, tightBefore)
			p.advance() // consume `(`
			p.parenDepth++
			t := p.parseType()
			p.expect(lexer.TokenComma, "`,`")
			fieldTok, _ := p.expectMemberName("field name")
			p.expect(lexer.TokenRParen, "`)`")
			p.parenDepth--
			return &ast.OffsetOfExpr{
				Type:  t,
				Field: fieldTok.Text,
				Span:  p.spanFrom(start),
			}
		}

		// Check `BuiltinType.member(...)` or `BuiltinType.member` (e.g., `u8x16.load(...)`, `String.new`, `u16be.from(v)`).
		if isBuiltinTypeName(tok.Text) && p.at(lexer.TokenDot) && p.peek(1).Kind == lexer.TokenIdent {
			p.advance() // consume `.`
			memberTok := p.advance()
			hasParens := false
			var args []ast.CallArg
			if p.at(lexer.TokenLParen) && !p.cur().AfterNL {
				hasParens = true
				args = p.parseCallArgs()
			}
			return &ast.TypeAssocExpr{
				Type:      &ast.NamedType{Name: tok.Text, Span: tok.Span},
				Member:    memberTok.Text,
				HasParens: hasParens,
				Args:      args,
				Span:      p.spanFrom(start),
			}
		}

		// Check `Ident { field: val, ... }`.
		if allowStructLit && p.at(lexer.TokenLBrace) && !p.cur().AfterNL {
			return p.parseStructLit(tok)
		}

		return &ast.IdentExpr{Name: tok.Text, Span: tok.Span}
	default:
		p.errorAtCur(fmt.Sprintf("expected expression, found %s", tokenDesc(p.cur())))
		switch p.cur().Kind {
		case lexer.TokenSemicolon, lexer.TokenRBrace, lexer.TokenRParen,
			lexer.TokenRBracket, lexer.TokenComma, lexer.TokenColon,
			lexer.TokenElse, lexer.TokenEOF:
		default:
			p.advance()
		}
		return &ast.IdentExpr{Name: "<error>", Span: start}
	}
}

// parseEnumShorthand parses `.Variant` or `.Variant(args...)`.
func (p *parser) parseEnumShorthand() ast.Expr {
	start := p.cur().Span
	p.mark(p.pos, spaceBefore|tightAfter)
	p.advance() // consume `.`
	name, _ := p.expectMemberName("enum variant name after `.`")
	e := &ast.EnumShorthandExpr{Variant: name.Text}
	if p.at(lexer.TokenLParen) && !p.cur().AfterNL {
		e.HasParens = true
		e.Args = p.parseCallArgs()
	}
	e.Span = p.spanFrom(start)
	return e
}

func (p *parser) parseBitcastCall(tok lexer.Token) ast.Expr {
	p.mark(p.pos, tightBefore)
	p.expect(lexer.TokenLParen, "`(`")
	p.parenDepth++
	var args []ast.CallArg
	if !p.at(lexer.TokenRParen) && !p.at(lexer.TokenEOF) {
		dstType := p.parseType()
		tSpan := dstType.NodeSpan()
		args = append(args, ast.CallArg{
			Mode:  ast.ModeRead,
			Value: &ast.TypeArgExpr{Type: dstType, Span: tSpan},
			Span:  tSpan,
		})
		for p.match(lexer.TokenComma) {
			if p.at(lexer.TokenRParen) {
				break
			}
			aStart := p.cur().Span
			mode := ast.ModeRead
			if p.match(lexer.TokenMut) {
				mode = ast.ModeMut
			} else if p.match(lexer.TokenMove) {
				mode = ast.ModeMove
			}
			val := p.parseExpr(true)
			args = append(args, ast.CallArg{
				Mode:  mode,
				Value: val,
				Span:  p.spanFrom(aStart),
			})
		}
	}
	p.expect(lexer.TokenRParen, "`)`")
	p.parenDepth--
	return &ast.CallExpr{
		Callee: &ast.IdentExpr{Name: tok.Text, Span: tok.Span},
		Args:   args,
		Span:   p.spanFrom(tok.Span),
	}
}

func (p *parser) parseCallArgs() []ast.CallArg {
	savedBrackets := p.inBrackets
	p.inBrackets = false
	defer func() { p.inBrackets = savedBrackets }()
	p.mark(p.pos, tightBefore)
	p.expect(lexer.TokenLParen, "`(`")
	p.parenDepth++
	var args []ast.CallArg
	for !p.at(lexer.TokenRParen) && !p.at(lexer.TokenEOF) {
		aStart := p.cur().Span
		mode := ast.ModeRead
		if p.match(lexer.TokenMut) {
			mode = ast.ModeMut
		} else if p.match(lexer.TokenMove) {
			mode = ast.ModeMove
		}
		val := p.parseExpr(true)
		args = append(args, ast.CallArg{
			Mode:  mode,
			Value: val,
			Span:  p.spanFrom(aStart),
		})
		if !p.match(lexer.TokenComma) {
			break
		}
	}
	p.expect(lexer.TokenRParen, "`)`")
	p.parenDepth--
	return args
}

func (p *parser) parseArrayLit() ast.Expr {
	start := p.cur().Span
	p.advance() // consume `[`
	p.parenDepth++
	var elems []ast.Expr
	for !p.at(lexer.TokenRBracket) && !p.at(lexer.TokenEOF) {
		elems = append(elems, p.parseExpr(true))
		if !p.match(lexer.TokenComma) {
			break
		}
	}
	p.expect(lexer.TokenRBracket, "`]`")
	p.parenDepth--
	return &ast.ArrayLitExpr{
		Elems: elems,
		Span:  p.spanFrom(start),
	}
}

func (p *parser) parseStructLit(nameTok lexer.Token) ast.Expr {
	savedBrackets := p.inBrackets
	p.inBrackets = false
	defer func() { p.inBrackets = savedBrackets }()
	p.mark(p.pos, structLit)
	p.advance() // consume `{`
	var fields []ast.StructLitField
	for !p.at(lexer.TokenRBrace) && !p.at(lexer.TokenEOF) {
		fStart := p.cur().Span
		p.mark(p.pos, lineStart)
		fTok, ok := p.expectMemberName("struct field name")
		if !ok {
			p.synchronizeMember(lexer.TokenRBrace)
			continue
		}
		var val ast.Expr
		if p.match(lexer.TokenColon) {
			val = p.parseExpr(true)
		} else if p.at(lexer.TokenComma) || p.at(lexer.TokenRBrace) || p.cur().AfterNL {
			val = &ast.IdentExpr{Name: fTok.Text, Span: fTok.Span}
		} else {
			p.expect(lexer.TokenColon, "`:`")
			val = p.parseExpr(true)
		}
		fields = append(fields, ast.StructLitField{
			Name:  fTok.Text,
			Value: val,
			Span:  p.spanFrom(fStart),
		})
		if !p.consumeMemberSep(lexer.TokenRBrace) {
			break
		}
	}
	p.mark(p.pos, tightBefore)
	p.expect(lexer.TokenRBrace, "`}`")
	return &ast.StructLitExpr{
		Name:   nameTok.Text,
		Fields: fields,
		Span:   p.spanFrom(nameTok.Span),
	}
}

func (p *parser) looksLikeDotArmStart() bool {
	if !p.at(lexer.TokenDot) {
		return false
	}
	next := p.peek(1)
	if next.Kind != lexer.TokenIdent && !next.Kind.IsKeyword() {
		return false
	}
	off := 2
	if p.peek(off).Kind == lexer.TokenLParen {
		depth := 1
		off++
		for depth > 0 {
			k := p.peek(off).Kind
			if k == lexer.TokenEOF {
				return false
			}
			if k == lexer.TokenLParen {
				depth++
			} else if k == lexer.TokenRParen {
				depth--
			}
			off++
		}
	}
	k := p.peek(off).Kind
	if k == lexer.TokenFatArrow {
		return true
	}
	if k != lexer.TokenPipe {
		return false
	}
	// Multi-pattern arm starting with `.Variant | ... =>`
	paren, bracket, brace := 0, 0, 0
	prev := k
	for off++; ; off++ {
		tok := p.peek(off)
		tk := tok.Kind
		if tk == lexer.TokenEOF {
			return false
		}
		if paren == 0 && bracket == 0 && brace == 0 {
			if tk == lexer.TokenFatArrow {
				return true
			}
			if tk == lexer.TokenRBrace || tk == lexer.TokenSemicolon {
				return false
			}
			if tok.AfterNL && prev != lexer.TokenPipe {
				return false
			}
		}
		switch tk {
		case lexer.TokenLParen:
			paren++
		case lexer.TokenRParen:
			if paren > 0 {
				paren--
			}
		case lexer.TokenLBracket:
			bracket++
		case lexer.TokenRBracket:
			if bracket > 0 {
				bracket--
			}
		case lexer.TokenLBrace:
			brace++
		case lexer.TokenRBrace:
			if brace > 0 {
				brace--
			}
		}
		prev = tk
	}
}

func (p *parser) looksLikeBranchArmsBlock() bool {
	if !p.at(lexer.TokenLBrace) {
		return false
	}
	// Scan the first item at nesting depth 0 to check whether it is followed by `=>`.
	paren, bracket, brace := 0, 0, 0
	var prevKind lexer.Kind
	for off := 1; ; off++ {
		tok := p.peek(off)
		k := tok.Kind
		if k == lexer.TokenEOF {
			return false
		}
		if paren == 0 && bracket == 0 && brace == 0 {
			if k == lexer.TokenFatArrow {
				return true
			}
			if k == lexer.TokenRBrace || k == lexer.TokenSemicolon {
				return false
			}
			if off > 1 && tok.AfterNL && prevKind != lexer.TokenPipe {
				return false
			}
			switch k {
			case lexer.TokenLet, lexer.TokenVar, lexer.TokenFor, lexer.TokenReturn,
				lexer.TokenBreak, lexer.TokenContinue, lexer.TokenDefer, lexer.TokenBecome,
				lexer.TokenIf, lexer.TokenEq, lexer.TokenPlusEq, lexer.TokenMinusEq,
				lexer.TokenPipeEq, lexer.TokenAmpEq, lexer.TokenCaretEq,
				lexer.TokenShlEq, lexer.TokenShrEq:
				return false
			}
		}
		switch k {
		case lexer.TokenLParen:
			paren++
		case lexer.TokenRParen:
			if paren > 0 {
				paren--
			}
		case lexer.TokenLBracket:
			bracket++
		case lexer.TokenRBracket:
			if bracket > 0 {
				bracket--
			}
		case lexer.TokenLBrace:
			brace++
		case lexer.TokenRBrace:
			if brace > 0 {
				brace--
			}
		}
		prevKind = k
	}
}

func (p *parser) parseIfExpr() ast.Expr {
	start := p.cur().Span
	p.advance() // consume `if`

	// Tagless conditional branching: `if { cond1: val1, else: val2 }`
	if p.at(lexer.TokenLBrace) {
		return p.parseSwitchBody(start, nil)
	}

	cond := p.parseExpr(false)

	// Pattern / value branching: `if expr { pat: val, else: val2 }`
	if p.looksLikeBranchArmsBlock() {
		return p.parseSwitchBody(start, cond)
	}

	var thenBlock *ast.BlockExpr
	if p.at(lexer.TokenLBrace) {
		thenBlock = p.parseBlock()
	} else {
		p.errorAtCur("expected `{` after `if` condition")
	}
	var elseExpr ast.Expr
	if p.at(lexer.TokenElse) {
		p.advance()
		if p.at(lexer.TokenIf) {
			elseExpr = p.parseIfExpr()
		} else if p.at(lexer.TokenLBrace) {
			elseExpr = p.parseBlock()
		} else {
			p.errorAtCur("expected `{` or `if` after `else`")
		}
	}
	return &ast.IfExpr{
		Cond: cond,
		Then: thenBlock,
		Else: elseExpr,
		Span: p.spanFrom(start),
	}
}

func (p *parser) parseSwitchBody(start span.Span, scrutinee ast.Expr) ast.Expr {
	p.mark(p.pos, armsOpen)
	p.expect(lexer.TokenLBrace, "`{`")

	var arms []ast.SwitchArm
	for !p.at(lexer.TokenRBrace) && !p.at(lexer.TokenEOF) {
		aStart := p.cur().Span
		p.mark(p.pos, lineStart|armStart)
		if p.at(lexer.TokenUnderscore) && p.peek(1).Kind == lexer.TokenFatArrow {
			p.advance() // consume `_`
			p.advance() // consume `=>`
			body := p.parseSwitchArmBody()
			arms = append(arms, ast.SwitchArm{
				IsDefault: true,
				Body:      body,
				Span:      p.spanFrom(aStart),
			})
			p.consumeArmSep()
			continue
		}

		var patterns []ast.Pattern
		var conds []ast.Expr
		if scrutinee == nil {
			for !p.at(lexer.TokenFatArrow) && !p.at(lexer.TokenEOF) {
				conds = append(conds, p.parseExpr(false))
				if !p.match(lexer.TokenComma) {
					break
				}
			}
		} else {
			for !p.at(lexer.TokenFatArrow) && !p.at(lexer.TokenEOF) {
				patterns = append(patterns, p.parsePattern())
				if !p.match(lexer.TokenPipe) {
					break
				}
			}
		}
		if _, ok := p.expect(lexer.TokenFatArrow, "`=>`"); !ok {
			p.synchronizeSwitchArm()
			continue
		}
		body := p.parseSwitchArmBody()
		arms = append(arms, ast.SwitchArm{
			IsDefault: false,
			Patterns:  patterns,
			Conds:     conds,
			Body:      body,
			Span:      p.spanFrom(aStart),
		})
		p.consumeArmSep()
	}
	p.expect(lexer.TokenRBrace, "`}`")
	return &ast.SwitchExpr{
		Scrutinee: scrutinee,
		Arms:      arms,
		Span:      p.spanFrom(start),
	}
}

func (p *parser) consumeArmSep() {
	if p.match(lexer.TokenComma) || p.match(lexer.TokenSemicolon) {
		return
	}
	if p.at(lexer.TokenRBrace) || p.at(lexer.TokenEOF) || p.cur().AfterNL {
		return
	}
	p.errorAtCur(fmt.Sprintf("expected `,` or newline after branch arm, found %s", tokenDesc(p.cur())))
}

func (p *parser) parseSwitchArmBody() *ast.BlockExpr {
	if p.at(lexer.TokenLBrace) {
		return p.parseBlock()
	}
	start := p.cur().Span
	savedParen, savedBrackets := p.parenDepth, p.inBrackets
	p.parenDepth, p.inBrackets = 0, false
	defer func() {
		p.parenDepth, p.inBrackets = savedParen, savedBrackets
	}()

	// Empty arm body before `,`, `;`, or `}` (e.g. `else:}` or `else:,`).
	if p.atAny(lexer.TokenComma, lexer.TokenSemicolon, lexer.TokenRBrace, lexer.TokenEOF) {
		return &ast.BlockExpr{Span: span.Span{File: p.file, Start: start.Start, End: start.Start}}
	}

	switch p.cur().Kind {
	case lexer.TokenReturn:
		p.advance()
		var val ast.Expr
		if !p.cur().AfterNL && !p.atAny(lexer.TokenComma, lexer.TokenSemicolon, lexer.TokenRBrace, lexer.TokenEOF) {
			val = p.parseExpr(true)
		}
		sp := p.spanFrom(start)
		return &ast.BlockExpr{Stmts: []ast.Stmt{&ast.ReturnStmt{Value: val, Span: sp}}, Span: sp}
	case lexer.TokenBreak:
		p.advance()
		return &ast.BlockExpr{Stmts: []ast.Stmt{&ast.BreakStmt{Span: start}}, Span: start}
	case lexer.TokenContinue:
		p.advance()
		return &ast.BlockExpr{Stmts: []ast.Stmt{&ast.ContinueStmt{Span: start}}, Span: start}
	case lexer.TokenBecome:
		p.advance()
		call := p.parseExpr(true)
		sp := p.spanFrom(start)
		return &ast.BlockExpr{Stmts: []ast.Stmt{&ast.BecomeStmt{Call: call, Span: sp}}, Span: sp}
	}

	expr := p.parseExpr(true)
	if op, isAssign := parseAssignOp(p.cur().Kind); isAssign {
		p.advance()
		rhs := p.parseExpr(true)
		sp := p.spanFrom(start)
		return &ast.BlockExpr{Stmts: []ast.Stmt{&ast.AssignStmt{LHS: expr, Op: op, RHS: rhs, Span: sp}}, Span: sp}
	}
	return &ast.BlockExpr{TailExpr: expr, Span: p.spanFrom(start)}
}

func (p *parser) synchronizeSwitchArm() {
	for !p.at(lexer.TokenEOF) {
		if p.atAny(lexer.TokenRBrace, lexer.TokenComma, lexer.TokenSemicolon) {
			p.match(lexer.TokenComma)
			p.match(lexer.TokenSemicolon)
			return
		}
		if p.cur().AfterNL {
			return
		}
		p.advance()
	}
}

func (p *parser) parsePattern() ast.Pattern {
	start := p.cur().Span
	switch p.cur().Kind {
	case lexer.TokenUnderscore:
		p.advance()
		return &ast.WildcardPattern{Span: start}
	case lexer.TokenNone:
		p.advance()
		return &ast.NonePattern{Span: start}
	case lexer.TokenIntLit, lexer.TokenMinus, lexer.TokenCharLit:
		return p.parseValuePattern()
	case lexer.TokenDot:
		p.mark(p.pos, spaceBefore|tightAfter)
		p.advance() // consume `.`
		name, _ := p.expectMemberName("enum variant name after `.`")
		return &ast.EnumPattern{
			VariantName: name.Text,
			Bindings:    p.parseEnumPatternBindings(),
			Span:        p.spanFrom(start),
		}
	case lexer.TokenLBracket, lexer.TokenMut, lexer.TokenStar, lexer.TokenLParen, lexer.TokenFn:
		typ := p.parseTypeAtom()
		return &ast.TypePattern{
			Type: typ,
			Span: p.spanFrom(start),
		}
	case lexer.TokenIdent:
		if p.cur().Text == "bits" && p.peek(1).Kind == lexer.TokenLParen && !p.peek(1).AfterNL {
			return p.parseBitPattern()
		}
		p1 := p.peek(1)
		switch p1.Kind {
		case lexer.TokenDotDotEq, lexer.TokenDotDotLT:
			return p.parseValuePattern()
		case lexer.TokenFatArrow, lexer.TokenPipe:
			tok := p.advance()
			return &ast.TypePattern{
				Type: &ast.NamedType{Name: tok.Text, Span: tok.Span},
				Span: tok.Span,
			}
		case lexer.TokenDot:
			if !p1.AfterNL && p.peek(2).Kind == lexer.TokenIdent && p.peek(3).Kind == lexer.TokenLBracket && !p.peek(3).AfterNL {
				typ := p.parseTypeAtom()
				return &ast.TypePattern{
					Type: typ,
					Span: p.spanFrom(start),
				}
			}
			if k := p.peek(3).Kind; p.peek(2).Kind == lexer.TokenIdent && (k == lexer.TokenDotDotEq || k == lexer.TokenDotDotLT) {
				return p.parseValuePattern()
			}
			enumTok := p.advance()
			enumName := enumTok.Text
			p.expect(lexer.TokenDot, "`.`")
			var varName string
			if varTok, ok := p.expectMemberName("enum variant name"); ok {
				varName = varTok.Text
			}
			if p.at(lexer.TokenDot) && !p.cur().AfterNL {
				p.advance()
				enumName = enumName + "." + varName
				if varTok2, ok := p.expectMemberName("enum variant name"); ok {
					varName = varTok2.Text
				}
			}
			bindings := p.parseEnumPatternBindings()
			return &ast.EnumPattern{
				EnumName:    enumName,
				VariantName: varName,
				Bindings:    bindings,
				Span:        p.spanFrom(start),
			}
		case lexer.TokenLBracket:
			if !p1.AfterNL {
				depth := 0
				off := 1
				for {
					tk := p.peek(off)
					if tk.Kind == lexer.TokenEOF {
						break
					}
					if tk.Kind == lexer.TokenLBracket {
						depth++
					} else if tk.Kind == lexer.TokenRBracket {
						depth--
						if depth == 0 {
							off++
							break
						}
					}
					off++
				}
				next := p.peek(off)
				if next.Kind == lexer.TokenFatArrow || next.Kind == lexer.TokenPipe {
					typ := p.parseTypeAtom()
					return &ast.TypePattern{
						Type: typ,
						Span: p.spanFrom(start),
					}
				}
				tok := p.advance()
				typ := p.parseTypeAtom()
				return &ast.TypePattern{
					Binding: tok.Text,
					Type:    typ,
					Span:    p.spanFrom(start),
				}
			}
		case lexer.TokenIdent, lexer.TokenStar, lexer.TokenMut, lexer.TokenLParen, lexer.TokenFn:
			if !p1.AfterNL {
				tok := p.advance()
				typ := p.parseTypeAtom()
				return &ast.TypePattern{
					Binding: tok.Text,
					Type:    typ,
					Span:    p.spanFrom(start),
				}
			}
		}
		tok := p.advance()
		return &ast.TypePattern{
			Type: &ast.NamedType{Name: tok.Text, Span: tok.Span},
			Span: tok.Span,
		}
	default:
		p.errorAtCur(fmt.Sprintf("expected pattern, found %s", tokenDesc(p.cur())))
		p.advance()
		return &ast.WildcardPattern{Span: start}
	}
}

func (p *parser) parseEnumPatternBindings() []string {
	var bindings []string
	if p.at(lexer.TokenLParen) && !p.cur().AfterNL {
		p.mark(p.pos, tightBefore)
		p.advance()
		for !p.at(lexer.TokenRParen) && !p.at(lexer.TokenEOF) {
			if p.match(lexer.TokenUnderscore) {
				bindings = append(bindings, "_")
			} else if bTok, ok := p.expect(lexer.TokenIdent, "enum variant binding"); ok {
				bindings = append(bindings, bTok.Text)
			} else {
				p.synchronizeDelim(lexer.TokenComma, lexer.TokenRParen)
				p.match(lexer.TokenComma)
				continue
			}
			if !p.match(lexer.TokenComma) {
				break
			}
		}
		p.expect(lexer.TokenRParen, "`)`")
	}
	return bindings
}

// parseValuePattern parses `lo`, `lo..=hi`, or `lo..<hi`.
func (p *parser) parseValuePattern() ast.Pattern {
	start := p.cur().Span
	pat := &ast.IntPattern{}
	pat.Val, pat.Lo = p.parsePatternBound()
	if p.at(lexer.TokenDotDotEq) || p.at(lexer.TokenDotDotLT) {
		pat.HasRange = true
		pat.HalfOpen = p.advance().Kind == lexer.TokenDotDotLT
		pat.EndVal, pat.Hi = p.parsePatternBound()
	}
	pat.Span = p.spanFrom(start)
	return pat
}

func (p *parser) parsePatternBound() (string, ast.Expr) {
	switch p.cur().Kind {
	case lexer.TokenCharLit:
		tok := p.advance()
		return tok.Text, &ast.CharLitExpr{Value: unquoteChar(tok.Text), Raw: tok.Text, Span: tok.Span}
	case lexer.TokenIdent:
		tok := p.advance()
		var bound ast.Expr = &ast.IdentExpr{Name: tok.Text, Span: tok.Span}
		if p.match(lexer.TokenDot) {
			if name, ok := p.expect(lexer.TokenIdent, "constant name"); ok {
				bound = &ast.FieldExpr{Target: bound, Field: name.Text, Span: p.spanFrom(tok.Span)}
				return tok.Text + "." + name.Text, bound
			}
		}
		return tok.Text, bound
	default:
		neg := p.at(lexer.TokenMinus)
		e := p.parseIntOrNegLit()
		raw := ""
		if u, ok := e.(*ast.UnaryExpr); ok {
			raw = u.Operand.(*ast.IntLitExpr).Raw
		} else {
			raw = e.(*ast.IntLitExpr).Raw
		}
		if neg {
			raw = "-" + raw
		}
		return raw, e
	}
}

func (p *parser) parseBitPattern() ast.Pattern {
	start := p.cur().Span
	p.advance() // consume `bits`
	p.mark(p.pos, tightBefore)
	p.expect(lexer.TokenLParen, "`(`")
	p.parenDepth++

	var segs []ast.BitSeg
	for !p.at(lexer.TokenRParen) && !p.at(lexer.TokenEOF) {
		sStart := p.cur().Span
		cur := p.cur()
		switch {
		case isBitLitHead(cur, p.peek(1)):
			var sb strings.Builder
			first := p.advance()
			sb.WriteString(first.Text)
			prevEnd := first.Span.End
			for isBitLitToken(p.cur()) && p.cur().Span.Start == prevEnd {
				p.mark(p.pos, tightBefore)
				next := p.advance()
				sb.WriteString(next.Text)
				prevEnd = next.Span.End
			}
			segs = append(segs, ast.BitSeg{
				Kind: ast.BitSegLit,
				Bits: sb.String(),
				Span: p.spanFrom(sStart),
			})
		case cur.Kind == lexer.TokenUnderscore:
			p.advance()
			typ := p.parseType()
			segs = append(segs, ast.BitSeg{
				Kind: ast.BitSegWild,
				Name: "_",
				Type: typ,
				Span: p.spanFrom(sStart),
			})
		case cur.Kind == lexer.TokenIdent:
			tok := p.advance()
			typ := p.parseType()
			segs = append(segs, ast.BitSeg{
				Kind: ast.BitSegBind,
				Name: tok.Text,
				Type: typ,
				Span: p.spanFrom(sStart),
			})
		default:
			p.errorAtCur(fmt.Sprintf("unexpected token %s inside `bits(...)` pattern", tokenDesc(cur)))
			if p.atAny(lexer.TokenFatArrow, lexer.TokenRBrace) {
				goto done
			}
			p.advance()
		}
		if !p.match(lexer.TokenComma) {
			break
		}
	}

done:
	p.expect(lexer.TokenRParen, "`)`")
	p.parenDepth--
	return &ast.BitPattern{
		Segments: segs,
		Span:     p.spanFrom(start),
	}
}

func isBitLitToken(tok lexer.Token) bool {
	switch tok.Kind {
	case lexer.TokenIntLit, lexer.TokenQuestion, lexer.TokenQuestionQuestion, lexer.TokenUnderscore:
		return true
	case lexer.TokenIdent:
		return isBitsOnlyIdent(tok.Text)
	default:
		return false
	}
}

func isBitLitHead(cur, next lexer.Token) bool {
	switch cur.Kind {
	case lexer.TokenIntLit, lexer.TokenQuestion, lexer.TokenQuestionQuestion:
		return true
	case lexer.TokenUnderscore:
		return isBitLitToken(next) && cur.Span.End == next.Span.Start
	case lexer.TokenIdent:
		if !isBitsOnlyIdent(cur.Text) {
			return false
		}
		if next.Kind == lexer.TokenComma || next.Kind == lexer.TokenRParen {
			return true
		}
		return isBitLitToken(next) && cur.Span.End == next.Span.Start
	default:
		return false
	}
}

func isBitsOnlyIdent(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] != '0' && s[i] != '1' && s[i] != '_' {
			return false
		}
	}
	return true
}

func (p *parser) parseAsmExpr() ast.Expr {
	start := p.cur().Span
	p.advance() // consume `asm`
	p.mark(p.pos, tightBefore)
	p.expect(lexer.TokenLParen, "`(`")
	p.parenDepth++

	var template string
	if tok, ok := p.expect(lexer.TokenStringLit, "asm template string literal"); ok {
		template = unquoteString(tok.Text)
	}

	var operands []ast.AsmOperand
	var options []string

	for p.match(lexer.TokenComma) {
		if p.at(lexer.TokenRParen) {
			break
		}
		oStart := p.cur().Span
		if p.at(lexer.TokenIdent) && p.cur().Text == "options" && p.peek(1).Kind == lexer.TokenLParen {
			p.advance() // consume `options`
			p.mark(p.pos, tightBefore)
			p.advance() // consume `(`
			for !p.at(lexer.TokenRParen) && !p.at(lexer.TokenEOF) {
				if optTok, ok := p.expect(lexer.TokenIdent, "asm option name"); ok {
					options = append(options, optTok.Text)
				}
				if !p.match(lexer.TokenComma) {
					break
				}
			}
			p.expect(lexer.TokenRParen, "`)`")
			continue
		}

		var dir ast.AsmDir
		if p.at(lexer.TokenIdent) {
			switch p.cur().Text {
			case "in":
				p.advance()
				dir = ast.AsmIn
			case "out":
				p.advance()
				dir = ast.AsmOut
			case "inout":
				p.advance()
				dir = ast.AsmInOut
			case "lateout":
				p.advance()
				dir = ast.AsmLateOut
			default:
				p.errorAtCur("expected `in`, `out`, `inout`, `lateout`, or `options` in `asm(...)`")
				p.synchronizeDelim(lexer.TokenComma, lexer.TokenRParen)
				continue
			}
		} else {
			p.errorAtCur("expected `in`, `out`, `inout`, `lateout`, or `options` in `asm(...)`")
			p.synchronizeDelim(lexer.TokenComma, lexer.TokenRParen)
			continue
		}

		p.mark(p.pos, tightBefore)
		p.expect(lexer.TokenLParen, "`(`")
		var constraint string
		if cTok, ok := p.expect(lexer.TokenStringLit, "register or constraint string"); ok {
			constraint = unquoteString(cTok.Text)
		}
		p.expect(lexer.TokenRParen, "`)`")
		expr := p.parseExpr(true)
		operands = append(operands, ast.AsmOperand{
			Dir:        dir,
			Constraint: constraint,
			Expr:       expr,
			Span:       p.spanFrom(oStart),
		})
	}

	p.expect(lexer.TokenRParen, "`)`")
	p.parenDepth--
	return &ast.AsmExpr{
		Template: template,
		Operands: operands,
		Options:  options,
		Span:     p.spanFrom(start),
	}
}

// --- Helpers ---

func isBuiltinTypeName(name string) bool {
	switch name {
	case "void", "bool", "usize", "isize", "f32", "f64",
		"u16le", "u16be", "u32le", "u32be", "u64le", "u64be",
		"u8x16", "u16x8", "u32x4", "u64x2",
		"i8x16", "i16x8", "i32x4", "i64x2",
		"f32x4", "f64x2",
		"Own", "List", "Map", "String", "Str", "None":
		return true
	}
	if len(name) >= 2 && (name[0] == 'u' || name[0] == 'i') {
		n, err := strconv.Atoi(name[1:])
		if err != nil {
			return false
		}
		if name[0] == 'u' {
			return n >= 1 && n <= 64
		}
		return n >= 2 && n <= 64
	}
	return false
}

func (p *parser) parseFString(tok lexer.Token) ast.Expr {
	if len(tok.Text) < 3 || tok.Text[0] != 'f' || tok.Text[1] != '"' || tok.Text[len(tok.Text)-1] != '"' {
		return &ast.FStringExpr{Span: tok.Span}
	}
	inner := tok.Text[2 : len(tok.Text)-1]
	baseOff := tok.Span.Start + 2
	var parts []ast.FStringPart
	var litBuf strings.Builder
	litStart := 0

	flushLit := func(end int) {
		if litBuf.Len() > 0 {
			parts = append(parts, ast.FStringPart{
				IsExpr: false,
				Lit:    litBuf.String(),
				Span:   span.Span{File: p.file, Start: baseOff + uint32(litStart), End: baseOff + uint32(end)},
			})
			litBuf.Reset()
		}
	}

	for i := 0; i < len(inner); {
		c := inner[i]
		if c == '\\' && i+1 < len(inner) {
			if litBuf.Len() == 0 {
				litStart = i
			}
			// Decode escape using unquoteString on the escape sequence.
			escEnd := i + 2
			if inner[i+1] == 'x' && i+4 <= len(inner) {
				escEnd = i + 4
			}
			litBuf.WriteString(unquoteString("\"" + inner[i:escEnd] + "\""))
			i = escEnd
			continue
		}
		if c == '{' {
			if i+1 < len(inner) && inner[i+1] == '{' {
				if litBuf.Len() == 0 {
					litStart = i
				}
				litBuf.WriteByte('{')
				i += 2
				continue
			}
			flushLit(i)
			exprStart := i + 1
			depth := 1
			j := exprStart
			for j < len(inner) && depth > 0 {
				ch := inner[j]
				if ch == '"' {
					j++
					for j < len(inner) && inner[j] != '"' {
						if inner[j] == '\\' && j+1 < len(inner) {
							j += 2
						} else {
							j++
						}
					}
					if j < len(inner) {
						j++
					}
					continue
				}
				if ch == '\'' {
					j++
					for j < len(inner) && inner[j] != '\'' {
						if inner[j] == '\\' && j+1 < len(inner) {
							j += 2
						} else {
							j++
						}
					}
					if j < len(inner) {
						j++
					}
					continue
				}
				if ch == '{' {
					depth++
				} else if ch == '}' {
					depth--
					if depth == 0 {
						break
					}
				}
				j++
			}
			exprEnd := j
			partSpan := span.Span{File: p.file, Start: baseOff + uint32(i), End: baseOff + uint32(exprEnd+1)}
			content := inner[exprStart:exprEnd]

			// Split top-level `expr:spec` at depth 0 (outside (), [], {}, "", '').
			colonPos := findTopLevelFmtColon(content)
			exprSrc := content
			specSrc := ""
			if colonPos >= 0 {
				exprSrc = content[:colonPos]
				specSrc = content[colonPos+1:]
			}

			trimmedExpr := strings.TrimSpace(exprSrc)
			if trimmedExpr == "" {
				p.error(partSpan, "empty interpolation expression in f-string")
				i = exprEnd + 1
				continue
			}

			// Sub-lex and sub-parse exprSrc with shifted spans.
			subOff := baseOff + uint32(exprStart)
			subLexDiags := &span.DiagBag{}
			subLex := lexer.New(p.file, exprSrc, subLexDiags)
			subToks := subLex.Tokenize()
			for k := range subToks {
				subToks[k].Span.Start += subOff
				subToks[k].Span.End += subOff
			}
			for _, d := range subLexDiags.Items {
				for k := range d.Labels {
					d.Labels[k].Span.Start += subOff
					d.Labels[k].Span.End += subOff
				}
				p.diags.Add(d)
			}
			subP := &parser{file: p.file, tokens: subToks, diags: p.diags}
			subExpr := subP.parseExpr(true)
			if !subP.at(lexer.TokenEOF) {
				subP.errorAtCur(fmt.Sprintf("unexpected token %s in f-string interpolation", tokenDesc(subP.cur())))
			}

			var spec ast.FmtSpec
			if colonPos >= 0 {
				var ok bool
				spec, ok = parseFmtSpec(specSrc)
				if !ok {
					specSpan := span.Span{
						File:  p.file,
						Start: baseOff + uint32(exprStart+colonPos+1),
						End:   baseOff + uint32(exprEnd),
					}
					p.error(specSpan, fmt.Sprintf("invalid format specifier `%s` (expected `[<|>][0][width][.prec][x|X|b]`)", specSrc))
				}
			}

			parts = append(parts, ast.FStringPart{
				IsExpr: true,
				Expr:   subExpr,
				Spec:   spec,
				Span:   partSpan,
			})
			i = exprEnd + 1
			continue
		}
		if c == '}' && i+1 < len(inner) && inner[i+1] == '}' {
			if litBuf.Len() == 0 {
				litStart = i
			}
			litBuf.WriteByte('}')
			i += 2
			continue
		}
		if litBuf.Len() == 0 {
			litStart = i
		}
		litBuf.WriteByte(c)
		i++
	}
	flushLit(len(inner))
	return &ast.FStringExpr{Parts: parts, Span: tok.Span}
}

func findTopLevelFmtColon(s string) int {
	paren, bracket, brace := 0, 0, 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '"' {
			i++
			for i < len(s) && s[i] != '"' {
				if s[i] == '\\' && i+1 < len(s) {
					i += 2
				} else {
					i++
				}
			}
			continue
		}
		if c == '\'' {
			i++
			for i < len(s) && s[i] != '\'' {
				if s[i] == '\\' && i+1 < len(s) {
					i += 2
				} else {
					i++
				}
			}
			continue
		}
		switch c {
		case '(':
			paren++
		case ')':
			if paren > 0 {
				paren--
			}
		case '[':
			bracket++
		case ']':
			if bracket > 0 {
				bracket--
			}
		case '{':
			brace++
		case '}':
			if brace > 0 {
				brace--
			}
		case ':':
			if paren == 0 && bracket == 0 && brace == 0 {
				return i
			}
		}
	}
	return -1
}

// parseFmtSpec parses `[<|>][0][width][.prec][x|X|b]`.
func parseFmtSpec(s string) (ast.FmtSpec, bool) {
	spec := ast.FmtSpec{Raw: s}
	i := 0
	if i < len(s) && (s[i] == '<' || s[i] == '>') {
		spec.Align = s[i]
		i++
	}
	if i < len(s) && s[i] == '0' {
		spec.ZeroPad = true
		i++
	}
	width := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		width = width*10 + int(s[i]-'0')
		i++
	}
	spec.Width = width
	if i < len(s) && s[i] == '.' {
		i++
		if i >= len(s) || s[i] < '0' || s[i] > '9' {
			return spec, false
		}
		prec := 0
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			prec = prec*10 + int(s[i]-'0')
			i++
		}
		spec.HasPrec = true
		spec.Prec = prec
	}
	if i < len(s) && (s[i] == 'x' || s[i] == 'X' || s[i] == 'b') {
		spec.Base = s[i]
		i++
	}
	if i != len(s) {
		return spec, false
	}
	return spec, true
}

func unquoteString(raw string) string {
	if len(raw) < 2 || raw[0] != '"' || raw[len(raw)-1] != '"' {
		return raw
	}
	inner := raw[1 : len(raw)-1]
	var b strings.Builder
	b.Grow(len(inner))
	for i := 0; i < len(inner); i++ {
		if inner[i] != '\\' || i+1 >= len(inner) {
			b.WriteByte(inner[i])
			continue
		}
		i++
		switch inner[i] {
		case 'n':
			b.WriteByte('\n')
		case 'r':
			b.WriteByte('\r')
		case 't':
			b.WriteByte('\t')
		case '\\':
			b.WriteByte('\\')
		case '"':
			b.WriteByte('"')
		case '\'':
			b.WriteByte('\'')
		case '0':
			b.WriteByte(0)
		case 'x':
			if i+2 < len(inner) {
				if v, err := strconv.ParseUint(inner[i+1:i+3], 16, 8); err == nil {
					b.WriteByte(byte(v))
					i += 2
					continue
				}
			}
			b.WriteString(`\x`)
		default:
			b.WriteByte(inner[i])
		}
	}
	return b.String()
}

func unquoteChar(raw string) rune {
	if len(raw) < 2 || raw[0] != '\'' || raw[len(raw)-1] != '\'' {
		return 0
	}
	inner := raw[1 : len(raw)-1]
	if inner == "" {
		return 0
	}
	if inner[0] != '\\' {
		r, _ := utf8.DecodeRuneInString(inner)
		return r
	}
	if len(inner) < 2 {
		return 0
	}
	switch inner[1] {
	case 'n':
		return '\n'
	case 'r':
		return '\r'
	case 't':
		return '\t'
	case '\\':
		return '\\'
	case '"':
		return '"'
	case '\'':
		return '\''
	case '0':
		return 0
	case 'x':
		if len(inner) >= 4 {
			if v, err := strconv.ParseUint(inner[2:4], 16, 8); err == nil {
				return rune(v)
			}
		}
		return 'x'
	default:
		r, _ := utf8.DecodeRuneInString(inner[1:])
		return r
	}
}
