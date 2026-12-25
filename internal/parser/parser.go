// Package parser implements the recursive-descent and Pratt parser for Silica v0.1.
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
	lex := lexer.New(file, src, diags)
	tokens := lex.Tokenize()
	p := &parser{
		file:       file,
		tokens:     tokens,
		diags:      diags,
		lastErrPos: -1,
	}
	return p.parseFile()
}

type parser struct {
	file          span.FileID
	tokens        []lexer.Token
	pos           int
	diags         *span.DiagBag
	lastErrPos    int
	pendingGT     int
	pendingGTSpan span.Span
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
	case lexer.TokenIntLit, lexer.TokenFloatLit, lexer.TokenStringLit, lexer.TokenCharLit, lexer.TokenBitsLit:
		return fmt.Sprintf("%s %q", tok.Kind.String(), tok.Text)
	default:
		return fmt.Sprintf("%q", tok.Kind.String())
	}
}

// --- File, Imports, Attributes, Top-Level Declarations ---

func (p *parser) parseFile() *ast.File {
	start := p.cur().Span
	file := &ast.File{}

	if p.match(lexer.TokenPackage) {
		if nameTok, ok := p.expect(lexer.TokenIdent, "package name"); ok {
			file.Package = nameTok.Text
		}
		file.PackageSpan = p.spanFrom(start)
		// Allow an optional stray semicolon if someone wrote one, without requiring it.
		p.match(lexer.TokenSemicolon)
	} else {
		p.errorAtCur("expected `package` declaration at start of file")
	}

	for p.at(lexer.TokenImport) {
		file.Imports = append(file.Imports, p.parseImport())
	}

	for !p.at(lexer.TokenEOF) {
		before := p.pos
		decl := p.parseTopDecl()
		if decl != nil {
			file.Decls = append(file.Decls, decl)
		}
		if p.pos == before {
			// Ensure forward progress on unexpected tokens.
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
		path = append(path, seg.Text)
	}
	for p.match(lexer.TokenDot) {
		if seg, ok := p.expect(lexer.TokenIdent, "import path identifier"); ok {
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
	if p.match(lexer.TokenLParen) {
		for !p.at(lexer.TokenRParen) && !p.at(lexer.TokenEOF) {
			args = append(args, p.parseExpr(true))
			if !p.match(lexer.TokenComma) {
				break
			}
		}
		p.expect(lexer.TokenRParen, "`)`")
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
	pub := p.match(lexer.TokenPub)

	switch p.cur().Kind {
	case lexer.TokenStruct:
		return p.parseStructDecl(start, attrs, pub)
	case lexer.TokenEnum:
		return p.parseEnumDecl(start, attrs, pub)
	case lexer.TokenBitStruct:
		return p.parseBitStructDecl(start, attrs, pub)
	case lexer.TokenView:
		return p.parseViewDecl(start, attrs, pub)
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
	p.pendingGT = 0
	if !p.at(lexer.TokenEOF) {
		p.advance()
	}
	for !p.at(lexer.TokenEOF) {
		if isTopDeclStart(p.cur().Kind) {
			return
		}
		p.advance()
	}
}

func isTopDeclStart(k lexer.Kind) bool {
	switch k {
	case lexer.TokenAt, lexer.TokenPub, lexer.TokenStruct, lexer.TokenEnum,
		lexer.TokenBitStruct, lexer.TokenView, lexer.TokenInterface,
		lexer.TokenImpl, lexer.TokenFn, lexer.TokenUnsafe, lexer.TokenExtern:
		return true
	default:
		return false
	}
}

func (p *parser) parseStructDecl(start span.Span, attrs []ast.Attr, pub bool) *ast.StructDecl {
	p.advance() // consume `struct`
	var name string
	if tok, ok := p.expect(lexer.TokenIdent, "struct name"); ok {
		name = tok.Text
	}
	var typeParams []ast.TypeParam
	if p.at(lexer.TokenLT) {
		typeParams = p.parseTypeParams()
	}
	p.expect(lexer.TokenLBrace, "`{`")

	var fields []ast.FieldDecl
	for !p.at(lexer.TokenRBrace) && !p.at(lexer.TokenEOF) {
		fStart := p.cur().Span
		var fName string
		tok, ok := p.expect(lexer.TokenIdent, "field name")
		if !ok {
			p.synchronizeDelim(lexer.TokenComma, lexer.TokenRBrace)
			p.match(lexer.TokenComma)
			continue
		}
		fName = tok.Text
		if _, ok := p.expect(lexer.TokenColon, "`:`"); !ok {
			p.synchronizeDelim(lexer.TokenComma, lexer.TokenRBrace)
			p.match(lexer.TokenComma)
			continue
		}
		fType := p.parseType()
		fields = append(fields, ast.FieldDecl{
			Name: fName,
			Type: fType,
			Span: p.spanFrom(fStart),
		})
		if !p.match(lexer.TokenComma) {
			break
		}
	}
	p.expect(lexer.TokenRBrace, "`}`")

	return &ast.StructDecl{
		Attrs:      attrs,
		Pub:        pub,
		Name:       name,
		TypeParams: typeParams,
		Fields:     fields,
		Span:       p.spanFrom(start),
	}
}

func (p *parser) parseEnumDecl(start span.Span, attrs []ast.Attr, pub bool) *ast.EnumDecl {
	p.advance() // consume `enum`
	var name string
	if tok, ok := p.expect(lexer.TokenIdent, "enum name"); ok {
		name = tok.Text
	}
	p.expect(lexer.TokenLBrace, "`{`")

	var variants []ast.EnumVariant
	for !p.at(lexer.TokenRBrace) && !p.at(lexer.TokenEOF) {
		vStart := p.cur().Span
		tok, ok := p.expect(lexer.TokenIdent, "enum variant name")
		if !ok {
			p.synchronizeDelim(lexer.TokenComma, lexer.TokenRBrace)
			p.match(lexer.TokenComma)
			continue
		}
		var val ast.Expr
		hasVal := false
		if p.match(lexer.TokenEq) {
			hasVal = true
			val = p.parseIntOrNegLit()
		}
		variants = append(variants, ast.EnumVariant{
			Name:     tok.Text,
			Value:    val,
			HasValue: hasVal,
			Span:     p.spanFrom(vStart),
		})
		if !p.match(lexer.TokenComma) {
			break
		}
	}
	p.expect(lexer.TokenRBrace, "`}`")

	return &ast.EnumDecl{
		Attrs:    attrs,
		Pub:      pub,
		Name:     name,
		Variants: variants,
		Span:     p.spanFrom(start),
	}
}

func (p *parser) parseIntOrNegLit() ast.Expr {
	start := p.cur().Span
	if p.match(lexer.TokenMinus) {
		lit, _ := p.expect(lexer.TokenIntLit, "integer literal")
		return &ast.UnaryExpr{
			Op:      ast.UnaryNeg,
			Operand: &ast.IntLitExpr{Raw: lit.Text, Span: lit.Span},
			Span:    p.spanFrom(start),
		}
	}
	lit, _ := p.expect(lexer.TokenIntLit, "integer literal")
	return &ast.IntLitExpr{Raw: lit.Text, Span: lit.Span}
}

func (p *parser) parseBitStructDecl(start span.Span, attrs []ast.Attr, pub bool) *ast.BitStructDecl {
	p.advance() // consume `bitstruct`
	var name string
	if tok, ok := p.expect(lexer.TokenIdent, "bitstruct name"); ok {
		name = tok.Text
	}
	p.expect(lexer.TokenColon, "`:`")
	underlying := p.parseType()
	p.expect(lexer.TokenLBrace, "`{`")

	var fields []ast.BitField
	for !p.at(lexer.TokenRBrace) && !p.at(lexer.TokenEOF) {
		fStart := p.cur().Span
		var fName string
		if p.match(lexer.TokenUnderscore) {
			fName = "_"
		} else if tok, ok := p.expect(lexer.TokenIdent, "bitfield name or `_`"); ok {
			fName = tok.Text
		} else {
			p.synchronizeDelim(lexer.TokenComma, lexer.TokenRBrace)
			p.match(lexer.TokenComma)
			continue
		}

		if _, ok := p.expect(lexer.TokenColon, "`:`"); !ok {
			p.synchronizeDelim(lexer.TokenComma, lexer.TokenRBrace)
			p.match(lexer.TokenComma)
			continue
		}
		fType := p.parseType()
		p.expect(lexer.TokenLBracket, "`[`")
		var msb, lsb string
		if tok, ok := p.expect(lexer.TokenIntLit, "bit index"); ok {
			msb = tok.Text
		}
		hasRange := false
		if p.match(lexer.TokenColon) {
			hasRange = true
			if tok, ok := p.expect(lexer.TokenIntLit, "LSB bit index"); ok {
				lsb = tok.Text
			}
		}
		p.expect(lexer.TokenRBracket, "`]`")

		var fixedVal string
		hasFixed := false
		if p.match(lexer.TokenEq) {
			hasFixed = true
			if tok, ok := p.expect(lexer.TokenIntLit, "fixed bitfield value"); ok {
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
		if !p.match(lexer.TokenComma) {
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
		name = tok.Text
	}
	p.expect(lexer.TokenOf, "`of`")
	if tok, ok := p.expect(lexer.TokenIdent, "target struct name"); ok {
		target = tok.Text
	}
	p.expect(lexer.TokenLBrace, "`{`")

	var fields []ast.ViewField
	for !p.at(lexer.TokenRBrace) && !p.at(lexer.TokenEOF) {
		fStart := p.cur().Span
		var mode ast.ParamMode
		if p.match(lexer.TokenIn) {
			mode = ast.ModeIn
		} else if p.match(lexer.TokenInout) {
			mode = ast.ModeInout
		} else {
			p.errorAtCur("expected `in` or `inout` in view field")
			p.synchronizeDelim(lexer.TokenComma, lexer.TokenRBrace)
			p.match(lexer.TokenComma)
			continue
		}

		var fName string
		if tok, ok := p.expect(lexer.TokenIdent, "view field name"); ok {
			fName = tok.Text
		}
		var subView string
		if p.match(lexer.TokenAs) {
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
		if !p.match(lexer.TokenComma) {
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
		name = tok.Text
	}
	p.expect(lexer.TokenLBrace, "`{`")

	var methods []ast.FnSig
	for !p.at(lexer.TokenRBrace) && !p.at(lexer.TokenEOF) {
		if !p.at(lexer.TokenFn) {
			p.errorAtCur("expected `fn` signature inside interface")
			p.synchronizeDelim(lexer.TokenSemicolon, lexer.TokenRBrace)
			p.match(lexer.TokenSemicolon)
			continue
		}
		methods = append(methods, p.parseFnSig())
		p.expect(lexer.TokenSemicolon, "`;`")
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
	var ifaceName, targetName string
	if tok, ok := p.expect(lexer.TokenIdent, "type or interface name"); ok {
		if p.match(lexer.TokenFor) {
			ifaceName = tok.Text
			if tTok, ok2 := p.expect(lexer.TokenIdent, "target type name"); ok2 {
				targetName = tTok.Text
			}
		} else {
			targetName = tok.Text
		}
	}
	p.expect(lexer.TokenLBrace, "`{`")

	var methods []*ast.FnDecl
	for !p.at(lexer.TokenRBrace) && !p.at(lexer.TokenEOF) {
		mStart := p.cur().Span
		mAttrs := p.parseAttrs()
		mPub := p.match(lexer.TokenPub)
		if !p.at(lexer.TokenFn) && !p.at(lexer.TokenUnsafe) {
			p.errorAtCur("expected `fn` declaration inside `impl` block")
			p.synchronizeDelim(lexer.TokenRBrace, lexer.TokenRBrace)
			break
		}
		if p.at(lexer.TokenUnsafe) && p.peek(1).Kind != lexer.TokenFn {
			p.errorAtCur("expected `fn` after `unsafe`")
			p.synchronizeDelim(lexer.TokenRBrace, lexer.TokenRBrace)
			break
		}
		methods = append(methods, p.parseFnDecl(mStart, mAttrs, mPub))
	}
	p.expect(lexer.TokenRBrace, "`}`")

	return &ast.ImplDecl{
		Attrs:         attrs,
		Pub:           pub,
		InterfaceName: ifaceName,
		TargetName:    targetName,
		Methods:       methods,
		Span:          p.spanFrom(start),
	}
}

func (p *parser) parseExternBlock(start span.Span, attrs []ast.Attr, pub bool) *ast.ExternBlock {
	p.advance() // consume `extern`
	var abi string
	if tok, ok := p.expect(lexer.TokenStringLit, "ABI string literal"); ok {
		abi = unquoteString(tok.Text)
	}
	p.expect(lexer.TokenLBrace, "`{`")

	var sigs []ast.FnSig
	for !p.at(lexer.TokenRBrace) && !p.at(lexer.TokenEOF) {
		if !p.at(lexer.TokenFn) {
			p.errorAtCur("expected `fn` signature inside `extern` block")
			p.synchronizeDelim(lexer.TokenSemicolon, lexer.TokenRBrace)
			p.match(lexer.TokenSemicolon)
			continue
		}
		sigs = append(sigs, p.parseFnSig())
		p.expect(lexer.TokenSemicolon, "`;`")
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

func (p *parser) parseFnSig() ast.FnSig {
	start := p.cur().Span
	p.advance() // consume `fn`
	var name string
	if tok, ok := p.expect(lexer.TokenIdent, "function name"); ok {
		name = tok.Text
	}
	var typeParams []ast.TypeParam
	if p.at(lexer.TokenLT) {
		typeParams = p.parseTypeParams()
	}
	params := p.parseParamList()
	var retType ast.TypeExpr
	if p.match(lexer.TokenArrow) {
		retType = p.parseType()
	}
	return ast.FnSig{
		Name:       name,
		TypeParams: typeParams,
		Params:     params,
		ReturnType: retType,
		Span:       p.spanFrom(start),
	}
}

func (p *parser) parseFnDecl(start span.Span, attrs []ast.Attr, pub bool) *ast.FnDecl {
	isUnsafe := p.match(lexer.TokenUnsafe)
	p.expect(lexer.TokenFn, "`fn`")
	var name string
	if tok, ok := p.expect(lexer.TokenIdent, "function name"); ok {
		name = tok.Text
	}
	var typeParams []ast.TypeParam
	if p.at(lexer.TokenLT) {
		typeParams = p.parseTypeParams()
	}
	params := p.parseParamList()
	var retType ast.TypeExpr
	if p.match(lexer.TokenArrow) {
		retType = p.parseType()
	}
	var body *ast.BlockExpr
	if p.at(lexer.TokenLBrace) {
		body = p.parseBlock()
	} else {
		p.errorAtCur("expected function body `{ ... }`")
	}
	return &ast.FnDecl{
		Attrs:      attrs,
		Pub:        pub,
		Unsafe:     isUnsafe,
		Name:       name,
		TypeParams: typeParams,
		Params:     params,
		ReturnType: retType,
		Body:       body,
		Span:       p.spanFrom(start),
	}
}

func (p *parser) parseTypeParams() []ast.TypeParam {
	p.expect(lexer.TokenLT, "`<`")
	var params []ast.TypeParam
	for !p.isGT() && !p.at(lexer.TokenEOF) {
		tStart := p.cur().Span
		tok, ok := p.expect(lexer.TokenIdent, "type parameter name")
		if !ok {
			p.synchronizeDelim(lexer.TokenComma, lexer.TokenGT)
			p.match(lexer.TokenComma)
			continue
		}
		var bound string
		if p.match(lexer.TokenColon) {
			if bTok, ok2 := p.expect(lexer.TokenIdent, "type parameter bound"); ok2 {
				bound = bTok.Text
			}
		}
		params = append(params, ast.TypeParam{
			Name:  tok.Text,
			Bound: bound,
			Span:  p.spanFrom(tStart),
		})
		if p.pendingGT > 0 || !p.match(lexer.TokenComma) {
			break
		}
	}
	p.expectGT("`>`")
	return params
}

func (p *parser) parseParamList() []ast.Param {
	p.expect(lexer.TokenLParen, "`(`")
	var params []ast.Param
	for !p.at(lexer.TokenRParen) && !p.at(lexer.TokenEOF) {
		pStart := p.cur().Span
		if p.match(lexer.TokenSelf) {
			mode := ast.ModeIn
			hasExplicit := false
			var typ ast.TypeExpr
			if p.match(lexer.TokenColon) {
				mode, hasExplicit = p.parseParamMode()
				if !hasExplicit {
					p.errorAtCur("expected `in`, `inout`, or `move` after `self:`")
				}
				typ = p.parseType()
			}
			params = append(params, ast.Param{
				Name:            "self",
				Mode:            mode,
				Type:            typ,
				IsSelf:          true,
				HasExplicitMode: hasExplicit,
				Span:            p.spanFrom(pStart),
			})
		} else {
			tok, ok := p.expect(lexer.TokenIdent, "parameter name")
			if !ok {
				p.synchronizeDelim(lexer.TokenComma, lexer.TokenRParen)
				p.match(lexer.TokenComma)
				continue
			}
			p.expect(lexer.TokenColon, "`:`")
			mode, hasExplicit := p.parseParamMode()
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
	return params
}

func (p *parser) parseParamMode() (ast.ParamMode, bool) {
	switch p.cur().Kind {
	case lexer.TokenIn:
		p.advance()
		return ast.ModeIn, true
	case lexer.TokenInout:
		p.advance()
		return ast.ModeInout, true
	case lexer.TokenMove:
		p.advance()
		return ast.ModeMove, true
	default:
		return ast.ModeIn, false
	}
}

// --- Type Parsing ---

func (p *parser) parseType() ast.TypeExpr {
	start := p.cur().Span
	switch p.cur().Kind {
	case lexer.TokenMut:
		p.advance()
		p.expect(lexer.TokenLBracket, "`[`")
		p.expect(lexer.TokenRBracket, "`]`")
		elem := p.parseType()
		return &ast.SliceType{
			Mutable: true,
			Elem:    elem,
			Span:    p.spanFrom(start),
		}
	case lexer.TokenLBracket:
		p.advance()
		if p.match(lexer.TokenRBracket) {
			elem := p.parseType()
			return &ast.SliceType{
				Mutable: false,
				Elem:    elem,
				Span:    p.spanFrom(start),
			}
		}
		elem := p.parseType()
		p.expect(lexer.TokenSemicolon, "`;`")
		var lenStr string
		if tok, ok := p.expect(lexer.TokenIntLit, "array length integer literal"); ok {
			lenStr = tok.Text
		}
		p.expect(lexer.TokenRBracket, "`]`")
		return &ast.ArrayType{
			Elem: elem,
			Len:  lenStr,
			Span: p.spanFrom(start),
		}
	case lexer.TokenStar:
		p.advance()
		mutable := false
		if p.match(lexer.TokenConst) {
			mutable = false
		} else if p.match(lexer.TokenMut) {
			mutable = true
		} else {
			p.errorAtCur("expected `const` or `mut` after `*` in pointer type")
		}
		elem := p.parseType()
		return &ast.PtrType{
			Mutable: mutable,
			Elem:    elem,
			Span:    p.spanFrom(start),
		}
	case lexer.TokenLParen:
		p.advance()
		var elems []ast.TypeExpr
		for !p.at(lexer.TokenRParen) && !p.at(lexer.TokenEOF) {
			elems = append(elems, p.parseType())
			if !p.match(lexer.TokenComma) {
				break
			}
		}
		p.expect(lexer.TokenRParen, "`)`")
		return &ast.TupleType{
			Elems: elems,
			Span:  p.spanFrom(start),
		}
	case lexer.TokenIdent:
		tok := p.advance()
		var typeArgs []ast.TypeArg
		if p.at(lexer.TokenLT) {
			typeArgs = p.parseTypeArgs()
		}
		return &ast.NamedType{
			Name:     tok.Text,
			TypeArgs: typeArgs,
			Span:     p.spanFrom(start),
		}
	default:
		p.errorAtCur(fmt.Sprintf("expected type, found %s", tokenDesc(p.cur())))
		return &ast.NamedType{Name: "<error>", Span: start}
	}
}

func (p *parser) parseTypeArgs() []ast.TypeArg {
	p.expect(lexer.TokenLT, "`<`")
	var args []ast.TypeArg
	for !p.isGT() && !p.at(lexer.TokenEOF) {
		aStart := p.cur().Span
		if p.at(lexer.TokenIntLit) {
			tok := p.advance()
			args = append(args, ast.TypeArg{
				IntLit: tok.Text,
				IsInt:  true,
				Span:   tok.Span,
			})
		} else {
			typ := p.parseType()
			args = append(args, ast.TypeArg{
				Type:  typ,
				IsInt: false,
				Span:  p.spanFrom(aStart),
			})
		}
		if p.pendingGT > 0 || !p.match(lexer.TokenComma) {
			break
		}
	}
	p.expectGT("`>`")
	return args
}

func (p *parser) isGT() bool {
	return p.pendingGT > 0 || p.at(lexer.TokenGT) || p.at(lexer.TokenShr)
}

func (p *parser) expectGT(what string) (span.Span, bool) {
	if p.pendingGT > 0 {
		p.pendingGT--
		return p.pendingGTSpan, true
	}
	if p.at(lexer.TokenGT) {
		return p.advance().Span, true
	}
	if p.at(lexer.TokenShr) {
		tok := p.advance()
		p.pendingGT++
		firstHalf := span.Span{File: tok.Span.File, Start: tok.Span.Start, End: tok.Span.Start + 1}
		p.pendingGTSpan = span.Span{File: tok.Span.File, Start: tok.Span.Start + 1, End: tok.Span.End}
		return firstHalf, true
	}
	p.errorAtCur(fmt.Sprintf("expected %s, found %s", what, tokenDesc(p.cur())))
	return p.cur().Span, false
}

// looksLikeTypeArgs performs speculative lookahead starting at the current `<`
// to disambiguate `foo<T>(...)` / `vec<u8, 16>.splat(...)` from `a < b && c > d`.
// If requireParen is true, the closing `>` must be followed by `(`.
// Otherwise, it may be followed by `(` or `.`.
func (p *parser) looksLikeTypeArgs(requireParen bool) bool {
	idx := p.pos
	pending := p.pendingGT
	if !p.scanTypeArgsAt(&idx, &pending) {
		return false
	}
	if pending != 0 {
		return false
	}
	if idx >= len(p.tokens) {
		return false
	}
	next := p.tokens[idx].Kind
	if requireParen {
		return next == lexer.TokenLParen
	}
	return next == lexer.TokenLParen || next == lexer.TokenDot
}

func (p *parser) scanTypeArgsAt(idx *int, pending *int) bool {
	if *idx >= len(p.tokens) || p.tokens[*idx].Kind != lexer.TokenLT {
		return false
	}
	*idx++

	if !p.scanTypeArgAt(idx, pending) {
		return false
	}
	for *pending == 0 && *idx < len(p.tokens) && p.tokens[*idx].Kind == lexer.TokenComma {
		*idx++
		if !p.scanTypeArgAt(idx, pending) {
			return false
		}
	}
	return p.scanClosingGTAt(idx, pending)
}

func (p *parser) scanTypeArgAt(idx *int, pending *int) bool {
	if *idx >= len(p.tokens) {
		return false
	}
	if p.tokens[*idx].Kind == lexer.TokenIntLit {
		*idx++
		return true
	}
	return p.scanTypeAt(idx, pending)
}

func (p *parser) scanTypeAt(idx *int, pending *int) bool {
	if *idx >= len(p.tokens) {
		return false
	}
	switch p.tokens[*idx].Kind {
	case lexer.TokenMut:
		*idx++
		if *idx >= len(p.tokens) || p.tokens[*idx].Kind != lexer.TokenLBracket {
			return false
		}
		*idx++
		if *idx >= len(p.tokens) || p.tokens[*idx].Kind != lexer.TokenRBracket {
			return false
		}
		*idx++
		return p.scanTypeAt(idx, pending)
	case lexer.TokenLBracket:
		*idx++
		if *idx < len(p.tokens) && p.tokens[*idx].Kind == lexer.TokenRBracket {
			*idx++
			return p.scanTypeAt(idx, pending)
		}
		if !p.scanTypeAt(idx, pending) {
			return false
		}
		if *idx >= len(p.tokens) || p.tokens[*idx].Kind != lexer.TokenSemicolon {
			return false
		}
		*idx++
		if *idx >= len(p.tokens) || p.tokens[*idx].Kind != lexer.TokenIntLit {
			return false
		}
		*idx++
		if *idx >= len(p.tokens) || p.tokens[*idx].Kind != lexer.TokenRBracket {
			return false
		}
		*idx++
		return true
	case lexer.TokenStar:
		*idx++
		if *idx >= len(p.tokens) || (p.tokens[*idx].Kind != lexer.TokenConst && p.tokens[*idx].Kind != lexer.TokenMut) {
			return false
		}
		*idx++
		return p.scanTypeAt(idx, pending)
	case lexer.TokenLParen:
		*idx++
		if *idx < len(p.tokens) && p.tokens[*idx].Kind == lexer.TokenRParen {
			*idx++
			return true
		}
		if !p.scanTypeAt(idx, pending) {
			return false
		}
		for *pending == 0 && *idx < len(p.tokens) && p.tokens[*idx].Kind == lexer.TokenComma {
			*idx++
			if *idx < len(p.tokens) && p.tokens[*idx].Kind == lexer.TokenRParen {
				break
			}
			if !p.scanTypeAt(idx, pending) {
				return false
			}
		}
		if *idx >= len(p.tokens) || p.tokens[*idx].Kind != lexer.TokenRParen {
			return false
		}
		*idx++
		return true
	case lexer.TokenIdent:
		*idx++
		if *idx < len(p.tokens) && p.tokens[*idx].Kind == lexer.TokenLT {
			return p.scanTypeArgsAt(idx, pending)
		}
		return true
	default:
		return false
	}
}

func (p *parser) scanClosingGTAt(idx *int, pending *int) bool {
	if *pending > 0 {
		*pending--
		return true
	}
	if *idx >= len(p.tokens) {
		return false
	}
	switch p.tokens[*idx].Kind {
	case lexer.TokenGT:
		*idx++
		return true
	case lexer.TokenShr:
		*idx++
		*pending++
		return true
	default:
		return false
	}
}

// --- Blocks and Statements ---

func (p *parser) parseBlock() *ast.BlockExpr {
	start := p.cur().Span
	p.expect(lexer.TokenLBrace, "`{`")

	var stmts []ast.Stmt
	var tailExpr ast.Expr

	for !p.at(lexer.TokenRBrace) && !p.at(lexer.TokenEOF) {
		before := p.pos
		switch p.cur().Kind {
		case lexer.TokenLet:
			stmts = append(stmts, p.parseLetStmt())
		case lexer.TokenVar:
			stmts = append(stmts, p.parseVarStmt())
		case lexer.TokenReturn:
			stmts = append(stmts, p.parseReturnStmt())
		case lexer.TokenBecome:
			stmts = append(stmts, p.parseBecomeStmt())
		case lexer.TokenBreak:
			stmts = append(stmts, p.parseBreakStmt())
		case lexer.TokenContinue:
			stmts = append(stmts, p.parseContinueStmt())
		case lexer.TokenWhile:
			stmts = append(stmts, p.parseWhileStmt())
		case lexer.TokenSemicolon:
			// Ignore stray semicolons cleanly.
			p.advance()
		default:
			stmt, tail := p.parseAssignOrExprStmt()
			if tail != nil {
				tailExpr = tail
				goto done
			}
			if stmt != nil {
				stmts = append(stmts, stmt)
			}
		}
		if p.pos == before {
			p.advance()
		}
	}

done:
	p.expect(lexer.TokenRBrace, "`}`")
	return &ast.BlockExpr{
		Stmts:    stmts,
		TailExpr: tailExpr,
		Span:     p.spanFrom(start),
	}
}

func (p *parser) parseLetStmt() ast.Stmt {
	start := p.cur().Span
	p.advance() // consume `let`
	var name string
	if tok, ok := p.expect(lexer.TokenIdent, "variable name"); ok {
		name = tok.Text
	}
	var typ ast.TypeExpr
	if p.match(lexer.TokenColon) {
		typ = p.parseType()
	}
	p.expect(lexer.TokenEq, "`=`")
	init := p.parseExpr(true)
	if !p.match(lexer.TokenSemicolon) {
		p.errorAtCur("expected `;` after `let` statement")
		p.synchronizeStmt()
	}
	return &ast.LetStmt{
		Name: name,
		Type: typ,
		Init: init,
		Span: p.spanFrom(start),
	}
}

func (p *parser) parseVarStmt() ast.Stmt {
	start := p.cur().Span
	p.advance() // consume `var`
	var name string
	if tok, ok := p.expect(lexer.TokenIdent, "variable name"); ok {
		name = tok.Text
	}
	var typ ast.TypeExpr
	if p.match(lexer.TokenColon) {
		typ = p.parseType()
	}
	p.expect(lexer.TokenEq, "`=`")
	init := p.parseExpr(true)
	if !p.match(lexer.TokenSemicolon) {
		p.errorAtCur("expected `;` after `var` statement")
		p.synchronizeStmt()
	}
	return &ast.VarStmt{
		Name: name,
		Type: typ,
		Init: init,
		Span: p.spanFrom(start),
	}
}

func (p *parser) parseReturnStmt() ast.Stmt {
	start := p.cur().Span
	p.advance() // consume `return`
	var val ast.Expr
	if !p.at(lexer.TokenSemicolon) && !p.at(lexer.TokenRBrace) && !p.at(lexer.TokenEOF) {
		val = p.parseExpr(true)
	}
	if !p.match(lexer.TokenSemicolon) {
		p.errorAtCur("expected `;` after `return` statement")
		p.synchronizeStmt()
	}
	return &ast.ReturnStmt{
		Value: val,
		Span:  p.spanFrom(start),
	}
}

func (p *parser) parseBecomeStmt() ast.Stmt {
	start := p.cur().Span
	p.advance() // consume `become`
	call := p.parseExpr(true)
	switch call.(type) {
	case *ast.CallExpr, *ast.MethodCallExpr, *ast.TypeAssocCallExpr:
	default:
		p.error(call.NodeSpan(), "expected call expression after `become`")
	}
	if !p.match(lexer.TokenSemicolon) {
		p.errorAtCur("expected `;` after `become` statement")
		p.synchronizeStmt()
	}
	return &ast.BecomeStmt{
		Call: call,
		Span: p.spanFrom(start),
	}
}

func (p *parser) parseBreakStmt() ast.Stmt {
	start := p.cur().Span
	p.advance() // consume `break`
	if !p.match(lexer.TokenSemicolon) {
		p.errorAtCur("expected `;` after `break`")
		p.synchronizeStmt()
	}
	return &ast.BreakStmt{Span: p.spanFrom(start)}
}

func (p *parser) parseContinueStmt() ast.Stmt {
	start := p.cur().Span
	p.advance() // consume `continue`
	if !p.match(lexer.TokenSemicolon) {
		p.errorAtCur("expected `;` after `continue`")
		p.synchronizeStmt()
	}
	return &ast.ContinueStmt{Span: p.spanFrom(start)}
}

func (p *parser) parseWhileStmt() ast.Stmt {
	start := p.cur().Span
	p.advance() // consume `while`
	cond := p.parseExpr(false)
	var body *ast.BlockExpr
	if p.at(lexer.TokenLBrace) {
		body = p.parseBlock()
	} else {
		p.errorAtCur("expected `{` for `while` body")
	}
	return &ast.WhileStmt{
		Cond: cond,
		Body: body,
		Span: p.spanFrom(start),
	}
}

func (p *parser) parseAssignOrExprStmt() (ast.Stmt, ast.Expr) {
	start := p.cur().Span
	lhs := p.parseExpr(true)

	if op, ok := parseAssignOp(p.cur().Kind); ok {
		p.advance()
		rhs := p.parseExpr(true)
		if !p.match(lexer.TokenSemicolon) {
			p.errorAtCur("expected `;` after assignment statement")
			p.synchronizeStmt()
		}
		return &ast.AssignStmt{
			LHS:  lhs,
			Op:   op,
			RHS:  rhs,
			Span: p.spanFrom(start),
		}, nil
	}

	if p.match(lexer.TokenSemicolon) {
		return &ast.ExprStmt{
			Expr: lhs,
			Span: p.spanFrom(start),
		}, nil
	}

	if p.at(lexer.TokenRBrace) {
		return nil, lhs
	}

	if isBlockEndingExpr(lhs) {
		return &ast.ExprStmt{
			Expr: lhs,
			Span: lhs.NodeSpan(),
		}, nil
	}

	p.errorAtCur(fmt.Sprintf("expected `;` or `}` after expression, found %s", tokenDesc(p.cur())))
	p.synchronizeStmt()
	return &ast.ExprStmt{
		Expr: lhs,
		Span: p.spanFrom(start),
	}, nil
}

func parseAssignOp(k lexer.Kind) (ast.AssignOp, bool) {
	switch k {
	case lexer.TokenEq:
		return ast.AssignEq, true
	case lexer.TokenPlusPercentEq:
		return ast.AssignPlusPercentEq, true
	case lexer.TokenMinusPercentEq:
		return ast.AssignMinusPercentEq, true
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
	default:
		return 0, false
	}
}

func isBlockEndingExpr(e ast.Expr) bool {
	switch e.(type) {
	case *ast.IfExpr, *ast.MatchExpr, *ast.UnsafeExpr, *ast.BlockExpr:
		return true
	default:
		return false
	}
}

func (p *parser) synchronizeStmt() {
	p.pendingGT = 0
	for !p.at(lexer.TokenEOF) {
		switch p.cur().Kind {
		case lexer.TokenSemicolon:
			p.advance()
			return
		case lexer.TokenRBrace, lexer.TokenLet, lexer.TokenVar, lexer.TokenReturn,
			lexer.TokenBecome, lexer.TokenBreak, lexer.TokenContinue, lexer.TokenWhile:
			return
		}
		if isTopDeclStart(p.cur().Kind) {
			return
		}
		p.advance()
	}
}

func (p *parser) synchronizeDelim(comma, closeKind lexer.Kind) {
	p.pendingGT = 0
	for !p.at(lexer.TokenEOF) {
		if p.at(comma) || p.at(closeKind) {
			return
		}
		if isTopDeclStart(p.cur().Kind) {
			return
		}
		p.advance()
	}
}

// --- Pratt Expression Parser ---

func (p *parser) parseExpr(allowStructLit bool) ast.Expr {
	return p.parseBinary(1, allowStructLit)
}

func (p *parser) parseBinary(minPrec int, allowStructLit bool) ast.Expr {
	left := p.parseUnary(allowStructLit)

	for {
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
	case lexer.TokenShlPercent:
		return ast.BinShlWrap, 7, true
	case lexer.TokenShrPercent:
		return ast.BinShrWrap, 7, true
	case lexer.TokenPlus:
		return ast.BinAdd, 8, true
	case lexer.TokenMinus:
		return ast.BinSub, 8, true
	case lexer.TokenPlusPercent:
		return ast.BinAddWrap, 8, true
	case lexer.TokenMinusPercent:
		return ast.BinSubWrap, 8, true
	case lexer.TokenPlusPipe:
		return ast.BinAddSat, 8, true
	case lexer.TokenMinusPipe:
		return ast.BinSubSat, 8, true
	case lexer.TokenStar:
		return ast.BinMul, 9, true
	case lexer.TokenSlash:
		return ast.BinDiv, 9, true
	case lexer.TokenPercent:
		return ast.BinMod, 9, true
	case lexer.TokenStarPercent:
		return ast.BinMulWrap, 9, true
	default:
		return 0, 0, false
	}
}

func (p *parser) parseUnary(allowStructLit bool) ast.Expr {
	start := p.cur().Span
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
	default:
		return p.parsePostfix(allowStructLit)
	}
}

func (p *parser) parsePostfix(allowStructLit bool) ast.Expr {
	expr := p.parsePrimary(allowStructLit)
	for {
		switch p.cur().Kind {
		case lexer.TokenLParen:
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
			p.advance()
			memberTok, ok := p.expect(lexer.TokenIdent, "field or method name")
			if !ok {
				return expr
			}
			var typeArgs []ast.TypeArg
			hasTypeArgs := false
			if p.at(lexer.TokenLT) && p.looksLikeTypeArgs(true) {
				hasTypeArgs = true
				typeArgs = p.parseTypeArgs()
			}
			if hasTypeArgs || p.at(lexer.TokenLParen) {
				args := p.parseCallArgs()
				expr = &ast.MethodCallExpr{
					Receiver: expr,
					Method:   memberTok.Text,
					TypeArgs: typeArgs,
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
		case lexer.TokenLBracket:
			p.advance()
			first := p.parseExpr(true)
			if p.match(lexer.TokenColon) {
				second := p.parseExpr(true)
				p.expect(lexer.TokenRBracket, "`]`")
				expr = &ast.SliceExpr{
					Target: expr,
					Hi:     first,
					Lo:     second,
					Span: span.Span{
						File:  p.file,
						Start: expr.NodeSpan().Start,
						End:   p.prev().Span.End,
					},
				}
			} else {
				p.expect(lexer.TokenRBracket, "`]`")
				expr = &ast.IndexExpr{
					Target: expr,
					Index:  first,
					Span: span.Span{
						File:  p.file,
						Start: expr.NodeSpan().Start,
						End:   p.prev().Span.End,
					},
				}
			}
		default:
			return expr
		}
	}
}

func (p *parser) parsePrimary(allowStructLit bool) ast.Expr {
	start := p.cur().Span
	switch p.cur().Kind {
	case lexer.TokenIntLit:
		tok := p.advance()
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
	case lexer.TokenSelf:
		tok := p.advance()
		return &ast.SelfExpr{Span: tok.Span}
	case lexer.TokenLParen:
		p.advance()
		inner := p.parseExpr(true)
		p.expect(lexer.TokenRParen, "`)`")
		return inner
	case lexer.TokenLBracket:
		return p.parseArrayLit()
	case lexer.TokenLBrace:
		return p.parseBlock()
	case lexer.TokenIf:
		return p.parseIfExpr()
	case lexer.TokenMatch:
		return p.parseMatchExpr()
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
	case lexer.TokenAt:
		return p.parseBuiltinExpr()
	case lexer.TokenIdent:
		// Check `asm!(...)`.
		if p.cur().Text == "asm" && p.peek(1).Kind == lexer.TokenBang && p.peek(2).Kind == lexer.TokenLParen {
			return p.parseAsmExpr()
		}

		tok := p.advance()

		// Check `Ident<TypeArgs>.method(...)` or `Ident<TypeArgs>(...)`.
		if p.at(lexer.TokenLT) && p.looksLikeTypeArgs(false) {
			typeArgs := p.parseTypeArgs()
			typeSpan := p.spanFrom(start)
			if p.match(lexer.TokenDot) {
				methodTok, _ := p.expect(lexer.TokenIdent, "associated method name")
				var mTypeArgs []ast.TypeArg
				if p.at(lexer.TokenLT) && p.looksLikeTypeArgs(true) {
					mTypeArgs = p.parseTypeArgs()
				}
				args := p.parseCallArgs()
				return &ast.TypeAssocCallExpr{
					Type: &ast.NamedType{
						Name:     tok.Text,
						TypeArgs: typeArgs,
						Span:     typeSpan,
					},
					Method:   methodTok.Text,
					TypeArgs: mTypeArgs,
					Args:     args,
					Span:     p.spanFrom(start),
				}
			}
			args := p.parseCallArgs()
			return &ast.CallExpr{
				Callee:   &ast.IdentExpr{Name: tok.Text, Span: tok.Span},
				TypeArgs: typeArgs,
				Args:     args,
				Span:     p.spanFrom(start),
			}
		}

		// Check `u16be.from(v)` / `vec.foo(...)` (builtin type name followed by `.method(...)`).
		if isBuiltinTypeName(tok.Text) && p.at(lexer.TokenDot) && p.peek(1).Kind == lexer.TokenIdent &&
			(p.peek(2).Kind == lexer.TokenLParen || p.peek(2).Kind == lexer.TokenLT) {
			// Verify if peek(2) is `<` that it actually looks like type args followed by `(`.
			isAssoc := p.peek(2).Kind == lexer.TokenLParen
			if !isAssoc && p.peek(2).Kind == lexer.TokenLT {
				saved := p.pos
				p.pos += 2
				isAssoc = p.looksLikeTypeArgs(true)
				p.pos = saved
			}
			if isAssoc {
				p.advance() // consume `.`
				methodTok := p.advance()
				var mTypeArgs []ast.TypeArg
				if p.at(lexer.TokenLT) && p.looksLikeTypeArgs(true) {
					mTypeArgs = p.parseTypeArgs()
				}
				args := p.parseCallArgs()
				return &ast.TypeAssocCallExpr{
					Type:     &ast.NamedType{Name: tok.Text, Span: tok.Span},
					Method:   methodTok.Text,
					TypeArgs: mTypeArgs,
					Args:     args,
					Span:     p.spanFrom(start),
				}
			}
		}

		// Check `Ident { field: val, ... }`.
		if allowStructLit && p.at(lexer.TokenLBrace) {
			return p.parseStructLit(tok)
		}

		return &ast.IdentExpr{Name: tok.Text, Span: tok.Span}
	default:
		p.errorAtCur(fmt.Sprintf("expected expression, found %s", tokenDesc(p.cur())))
		switch p.cur().Kind {
		case lexer.TokenSemicolon, lexer.TokenRBrace, lexer.TokenRParen,
			lexer.TokenRBracket, lexer.TokenComma, lexer.TokenColon,
			lexer.TokenFatArrow, lexer.TokenEOF:
		default:
			p.advance()
		}
		return &ast.IdentExpr{Name: "<error>", Span: start}
	}
}

func (p *parser) parseCallArgs() []ast.CallArg {
	p.expect(lexer.TokenLParen, "`(`")
	var args []ast.CallArg
	for !p.at(lexer.TokenRParen) && !p.at(lexer.TokenEOF) {
		aStart := p.cur().Span
		mode := ast.ModeIn
		if p.match(lexer.TokenInout) {
			mode = ast.ModeInout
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
	return args
}

func (p *parser) parseArrayLit() ast.Expr {
	start := p.cur().Span
	p.advance() // consume `[`
	var elems []ast.Expr
	for !p.at(lexer.TokenRBracket) && !p.at(lexer.TokenEOF) {
		elems = append(elems, p.parseExpr(true))
		if !p.match(lexer.TokenComma) {
			break
		}
	}
	p.expect(lexer.TokenRBracket, "`]`")
	return &ast.ArrayLitExpr{
		Elems: elems,
		Span:  p.spanFrom(start),
	}
}

func (p *parser) parseStructLit(nameTok lexer.Token) ast.Expr {
	p.advance() // consume `{`
	var fields []ast.StructLitField
	for !p.at(lexer.TokenRBrace) && !p.at(lexer.TokenEOF) {
		fStart := p.cur().Span
		fTok, ok := p.expect(lexer.TokenIdent, "struct field name")
		if !ok {
			p.synchronizeDelim(lexer.TokenComma, lexer.TokenRBrace)
			p.match(lexer.TokenComma)
			continue
		}
		p.expect(lexer.TokenColon, "`:`")
		val := p.parseExpr(true)
		fields = append(fields, ast.StructLitField{
			Name:  fTok.Text,
			Value: val,
			Span:  p.spanFrom(fStart),
		})
		if !p.match(lexer.TokenComma) {
			break
		}
	}
	p.expect(lexer.TokenRBrace, "`}`")
	return &ast.StructLitExpr{
		Name:   nameTok.Text,
		Fields: fields,
		Span:   p.spanFrom(nameTok.Span),
	}
}

func (p *parser) parseIfExpr() ast.Expr {
	start := p.cur().Span
	p.advance() // consume `if`
	cond := p.parseExpr(false)
	var thenBlock *ast.BlockExpr
	if p.at(lexer.TokenLBrace) {
		thenBlock = p.parseBlock()
	} else {
		p.errorAtCur("expected `{` after `if` condition")
	}
	var elseExpr ast.Expr
	if p.match(lexer.TokenElse) {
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

func (p *parser) parseMatchExpr() ast.Expr {
	start := p.cur().Span
	p.advance() // consume `match`
	scrutinee := p.parseExpr(false)
	p.expect(lexer.TokenLBrace, "`{`")

	var arms []ast.MatchArm
	for !p.at(lexer.TokenRBrace) && !p.at(lexer.TokenEOF) {
		aStart := p.cur().Span
		pat := p.parsePattern()
		if _, ok := p.expect(lexer.TokenFatArrow, "`=>`"); !ok {
			p.synchronizeDelim(lexer.TokenComma, lexer.TokenRBrace)
			p.match(lexer.TokenComma)
			continue
		}
		var body ast.Expr
		if p.at(lexer.TokenLBrace) {
			body = p.parseBlock()
		} else {
			body = p.parseExpr(true)
		}
		arms = append(arms, ast.MatchArm{
			Pattern: pat,
			Body:    body,
			Span:    p.spanFrom(aStart),
		})
		if p.match(lexer.TokenComma) {
			continue
		}
		if p.at(lexer.TokenRBrace) {
			break
		}
		if !isBlockEndingExpr(body) {
			p.errorAtCur("expected `,` or `}` after match arm")
			p.synchronizeDelim(lexer.TokenComma, lexer.TokenRBrace)
			p.match(lexer.TokenComma)
		}
	}
	p.expect(lexer.TokenRBrace, "`}`")
	return &ast.MatchExpr{
		Scrutinee: scrutinee,
		Arms:      arms,
		Span:      p.spanFrom(start),
	}
}

func (p *parser) parsePattern() ast.Pattern {
	start := p.cur().Span
	switch p.cur().Kind {
	case lexer.TokenBitPatStart:
		return p.parseBitPattern()
	case lexer.TokenElse:
		p.advance()
		return &ast.WildcardPattern{IsElse: true, Span: start}
	case lexer.TokenUnderscore:
		p.advance()
		return &ast.WildcardPattern{IsElse: false, Span: start}
	case lexer.TokenIntLit, lexer.TokenMinus:
		val := p.parsePatternIntLit()
		if p.match(lexer.TokenDotDotEq) {
			endVal := p.parsePatternIntLit()
			return &ast.IntPattern{
				Val:      val,
				HasRange: true,
				EndVal:   endVal,
				Span:     p.spanFrom(start),
			}
		}
		return &ast.IntPattern{
			Val:      val,
			HasRange: false,
			Span:     p.spanFrom(start),
		}
	case lexer.TokenIdent:
		enumTok := p.advance()
		p.expect(lexer.TokenDot, "`.`")
		var varName string
		if varTok, ok := p.expect(lexer.TokenIdent, "enum variant name"); ok {
			varName = varTok.Text
		}
		return &ast.EnumPattern{
			EnumName:    enumTok.Text,
			VariantName: varName,
			Span:        p.spanFrom(start),
		}
	default:
		p.errorAtCur(fmt.Sprintf("expected match pattern, found %s", tokenDesc(p.cur())))
		p.advance()
		return &ast.WildcardPattern{IsElse: false, Span: start}
	}
}

func (p *parser) parsePatternIntLit() string {
	neg := p.match(lexer.TokenMinus)
	tok, ok := p.expect(lexer.TokenIntLit, "integer literal")
	if !ok {
		return "0"
	}
	if neg {
		return "-" + tok.Text
	}
	return tok.Text
}

func (p *parser) parseBitPattern() ast.Pattern {
	start := p.cur().Span
	p.advance() // consume `0b[`

	var segs []ast.BitSeg
	for !p.at(lexer.TokenRBracket) && !p.at(lexer.TokenEOF) {
		sStart := p.cur().Span
		switch p.cur().Kind {
		case lexer.TokenBitsLit:
			tok := p.advance()
			segs = append(segs, ast.BitSeg{
				Kind: ast.BitSegLit,
				Bits: tok.Text,
				Span: tok.Span,
			})
		case lexer.TokenUnderscore:
			p.advance()
			p.expect(lexer.TokenColon, "`:`")
			typ := p.parseType()
			segs = append(segs, ast.BitSeg{
				Kind: ast.BitSegWild,
				Name: "_",
				Type: typ,
				Span: p.spanFrom(sStart),
			})
		case lexer.TokenIdent:
			tok := p.advance()
			p.expect(lexer.TokenColon, "`:`")
			typ := p.parseType()
			segs = append(segs, ast.BitSeg{
				Kind: ast.BitSegBind,
				Name: tok.Text,
				Type: typ,
				Span: p.spanFrom(sStart),
			})
		default:
			p.errorAtCur(fmt.Sprintf("unexpected token %s inside `0b[...]` bit pattern", tokenDesc(p.cur())))
			if p.at(lexer.TokenFatArrow) || p.at(lexer.TokenRBrace) {
				goto done
			}
			p.advance()
		}
		if !p.match(lexer.TokenComma) {
			break
		}
	}

done:
	p.expect(lexer.TokenRBracket, "`]`")
	return &ast.BitPattern{
		Segments: segs,
		Span:     p.spanFrom(start),
	}
}

func (p *parser) parseBuiltinExpr() ast.Expr {
	start := p.cur().Span
	p.advance() // consume `@`
	var name string
	if tok, ok := p.expect(lexer.TokenIdent, "builtin name"); ok {
		name = tok.Text
	}
	var typeArgs []ast.TypeArg
	if p.at(lexer.TokenLT) && p.looksLikeTypeArgs(true) {
		typeArgs = p.parseTypeArgs()
	}
	args := p.parseCallArgs()
	return &ast.BuiltinExpr{
		Name:     name,
		TypeArgs: typeArgs,
		Args:     args,
		Span:     p.spanFrom(start),
	}
}

func (p *parser) parseAsmExpr() ast.Expr {
	start := p.cur().Span
	p.advance() // consume `asm`
	p.advance() // consume `!`
	p.expect(lexer.TokenLParen, "`(`")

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
		switch {
		case p.match(lexer.TokenIn):
			dir = ast.AsmIn
		case p.match(lexer.TokenInout):
			dir = ast.AsmInOut
		case p.at(lexer.TokenIdent) && p.cur().Text == "out":
			p.advance()
			dir = ast.AsmOut
		case p.at(lexer.TokenIdent) && p.cur().Text == "lateout":
			p.advance()
			dir = ast.AsmLateOut
		default:
			p.errorAtCur("expected `in`, `out`, `inout`, `lateout`, or `options` in `asm!`")
			p.synchronizeDelim(lexer.TokenComma, lexer.TokenRParen)
			continue
		}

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
		"vec", "Own":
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
