package lexer

import (
	"testing"

	"silica/internal/span"
)

type wantTok struct {
	kind Kind
	text string
}

func assertTokens(t *testing.T, src string, wants []wantTok) {
	t.Helper()
	var bag span.DiagBag
	lex := New(span.FileID(1), src, &bag)
	got := lex.Tokenize()
	if bag.HasErrors() {
		t.Fatalf("unexpected diagnostics for %q: %+v", src, bag.Items)
	}
	if len(got) == 0 || got[len(got)-1].Kind != TokenEOF {
		t.Fatalf("expected TokenEOF at end of Tokenize(), got %+v", got)
	}
	gotNoEOF := got[:len(got)-1]
	if len(gotNoEOF) != len(wants) {
		t.Fatalf("token count mismatch for %q:\ngot (%d):  %+v\nwant (%d): %+v",
			src, len(gotNoEOF), gotNoEOF, len(wants), wants)
	}
	for i, w := range wants {
		if gotNoEOF[i].Kind != w.kind || gotNoEOF[i].Text != w.text {
			t.Errorf("token[%d] mismatch for %q: got (%s, %q), want (%s, %q)",
				i, src, gotNoEOF[i].Kind, gotNoEOF[i].Text, w.kind, w.text)
		}
		sp := gotNoEOF[i].Span
		if sp.File != 1 {
			t.Errorf("token[%d] file = %d, want 1", i, sp.File)
		}
		if src[sp.Start:sp.End] != gotNoEOF[i].Text {
			t.Errorf("token[%d] span [%d:%d] = %q, want %q",
				i, sp.Start, sp.End, src[sp.Start:sp.End], gotNoEOF[i].Text)
		}
	}
}

func TestKeywordsAndIdents(t *testing.T) {
	src := `package import pub struct enum bitstruct view of interface impl for fn unsafe extern as let var return become if else while match break continue in inout move mut const self true false _ _foo foo_bar _0`
	wants := []wantTok{
		{TokenPackage, "package"},
		{TokenImport, "import"},
		{TokenPub, "pub"},
		{TokenStruct, "struct"},
		{TokenEnum, "enum"},
		{TokenBitStruct, "bitstruct"},
		{TokenView, "view"},
		{TokenOf, "of"},
		{TokenInterface, "interface"},
		{TokenImpl, "impl"},
		{TokenFor, "for"},
		{TokenFn, "fn"},
		{TokenUnsafe, "unsafe"},
		{TokenExtern, "extern"},
		{TokenAs, "as"},
		{TokenLet, "let"},
		{TokenVar, "var"},
		{TokenReturn, "return"},
		{TokenBecome, "become"},
		{TokenIf, "if"},
		{TokenElse, "else"},
		{TokenWhile, "while"},
		{TokenMatch, "match"},
		{TokenBreak, "break"},
		{TokenContinue, "continue"},
		{TokenIn, "in"},
		{TokenInout, "inout"},
		{TokenMove, "move"},
		{TokenMut, "mut"},
		{TokenConst, "const"},
		{TokenSelf, "self"},
		{TokenTrue, "true"},
		{TokenFalse, "false"},
		{TokenUnderscore, "_"},
		{TokenIdent, "_foo"},
		{TokenIdent, "foo_bar"},
		{TokenIdent, "_0"},
	}
	assertTokens(t, src, wants)

	for _, w := range wants[:33] {
		if !w.kind.IsKeyword() {
			t.Errorf("%s should be keyword", w.kind)
		}
		if LookupIdent(w.text) != w.kind {
			t.Errorf("LookupIdent(%q) = %s, want %s", w.text, LookupIdent(w.text), w.kind)
		}
		if w.kind.String() != w.text {
			t.Errorf("%s.String() = %q, want %q", w.kind, w.kind.String(), w.text)
		}
	}
	if LookupIdent("u8") != TokenIdent || TokenIdent.IsKeyword() {
		t.Errorf("u8 should be TokenIdent and not keyword")
	}
}

func TestOperatorsAndDelimiters(t *testing.T) {
	src := `+% -% *% <<% >>% +| -| +%= -%= += -= |= &= ^= + - * / % << >> & | ^ && || ! ~ == != < <= > >= ( ) { } [ ] , : ; . ..= => -> = @ _`
	wants := []wantTok{
		{TokenPlusPercent, "+%"},
		{TokenMinusPercent, "-%"},
		{TokenStarPercent, "*%"},
		{TokenShlPercent, "<<%"},
		{TokenShrPercent, ">>%"},
		{TokenPlusPipe, "+|"},
		{TokenMinusPipe, "-|"},
		{TokenPlusPercentEq, "+%="},
		{TokenMinusPercentEq, "-%="},
		{TokenPlusEq, "+="},
		{TokenMinusEq, "-="},
		{TokenPipeEq, "|="},
		{TokenAmpEq, "&="},
		{TokenCaretEq, "^="},
		{TokenPlus, "+"},
		{TokenMinus, "-"},
		{TokenStar, "*"},
		{TokenSlash, "/"},
		{TokenPercent, "%"},
		{TokenShl, "<<"},
		{TokenShr, ">>"},
		{TokenAmp, "&"},
		{TokenPipe, "|"},
		{TokenCaret, "^"},
		{TokenAndAnd, "&&"},
		{TokenOrOr, "||"},
		{TokenBang, "!"},
		{TokenTilde, "~"},
		{TokenEqEq, "=="},
		{TokenBangEq, "!="},
		{TokenLT, "<"},
		{TokenLE, "<="},
		{TokenGT, ">"},
		{TokenGE, ">="},
		{TokenLParen, "("},
		{TokenRParen, ")"},
		{TokenLBrace, "{"},
		{TokenRBrace, "}"},
		{TokenLBracket, "["},
		{TokenRBracket, "]"},
		{TokenComma, ","},
		{TokenColon, ":"},
		{TokenSemicolon, ";"},
		{TokenDot, "."},
		{TokenDotDotEq, "..="},
		{TokenFatArrow, "=>"},
		{TokenArrow, "->"},
		{TokenEq, "="},
		{TokenAt, "@"},
		{TokenUnderscore, "_"},
	}
	assertTokens(t, src, wants)
}

func TestBitPatternsAndBinaryLiterals(t *testing.T) {
	tests := []struct {
		name  string
		src   string
		wants []wantTok
	}{
		{
			name: "opcode_fields",
			src:  `0b[01, dst: u3, src: u3]`,
			wants: []wantTok{
				{TokenBitPatStart, "0b["},
				{TokenBitsLit, "01"},
				{TokenComma, ","},
				{TokenIdent, "dst"},
				{TokenColon, ":"},
				{TokenIdent, "u3"},
				{TokenComma, ","},
				{TokenIdent, "src"},
				{TokenColon, ":"},
				{TokenIdent, "u3"},
				{TokenRBracket, "]"},
			},
		},
		{
			name: "underscores_and_zeros",
			src:  `0b[00_1, cond: u2, 000]`,
			wants: []wantTok{
				{TokenBitPatStart, "0b["},
				{TokenBitsLit, "00_1"},
				{TokenComma, ","},
				{TokenIdent, "cond"},
				{TokenColon, ":"},
				{TokenIdent, "u2"},
				{TokenComma, ","},
				{TokenBitsLit, "000"},
				{TokenRBracket, "]"},
			},
		},
		{
			name: "wildcards_question_and_underscore",
			src:  `0b[10??, _: u4]`,
			wants: []wantTok{
				{TokenBitPatStart, "0b["},
				{TokenBitsLit, "10??"},
				{TokenComma, ","},
				{TokenUnderscore, "_"},
				{TokenColon, ":"},
				{TokenIdent, "u4"},
				{TokenRBracket, "]"},
			},
		},
		{
			name: "uppercase_0B_and_leading_underscore_bits_and_ident",
			src:  `0B[??, _0_1, _x: i4]`,
			wants: []wantTok{
				{TokenBitPatStart, "0B["},
				{TokenBitsLit, "??"},
				{TokenComma, ","},
				{TokenBitsLit, "_0_1"},
				{TokenComma, ","},
				{TokenIdent, "_x"},
				{TokenColon, ":"},
				{TokenIdent, "i4"},
				{TokenRBracket, "]"},
			},
		},
		{
			name: "binary_literal_before_and_after_bitpat",
			src:  `let m = 0b1010_0101; match x { 0b[01, _: u6] => 0B11_00 }`,
			wants: []wantTok{
				{TokenLet, "let"},
				{TokenIdent, "m"},
				{TokenEq, "="},
				{TokenIntLit, "0b1010_0101"},
				{TokenSemicolon, ";"},
				{TokenMatch, "match"},
				{TokenIdent, "x"},
				{TokenLBrace, "{"},
				{TokenBitPatStart, "0b["},
				{TokenBitsLit, "01"},
				{TokenComma, ","},
				{TokenUnderscore, "_"},
				{TokenColon, ":"},
				{TokenIdent, "u6"},
				{TokenRBracket, "]"},
				{TokenFatArrow, "=>"},
				{TokenIntLit, "0B11_00"},
				{TokenRBrace, "}"},
			},
		},
		{
			name: "comments_inside_bitpat",
			src:  "0b[01, /* op */ dst: u3, // tail\n 000]",
			wants: []wantTok{
				{TokenBitPatStart, "0b["},
				{TokenBitsLit, "01"},
				{TokenComma, ","},
				{TokenIdent, "dst"},
				{TokenColon, ":"},
				{TokenIdent, "u3"},
				{TokenComma, ","},
				{TokenBitsLit, "000"},
				{TokenRBracket, "]"},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assertTokens(t, tc.src, tc.wants)
		})
	}
}

func TestNumbersAndRanges(t *testing.T) {
	src := `0 123_456 0xFF_00 0Xdead_BEEF 0b1010_0101 0o77 0O12_34 1.25 1_000.5_0 1e10 2.5e-3 3.0E+2 0..=255 1.abs() t.0`
	wants := []wantTok{
		{TokenIntLit, "0"},
		{TokenIntLit, "123_456"},
		{TokenIntLit, "0xFF_00"},
		{TokenIntLit, "0Xdead_BEEF"},
		{TokenIntLit, "0b1010_0101"},
		{TokenIntLit, "0o77"},
		{TokenIntLit, "0O12_34"},
		{TokenFloatLit, "1.25"},
		{TokenFloatLit, "1_000.5_0"},
		{TokenFloatLit, "1e10"},
		{TokenFloatLit, "2.5e-3"},
		{TokenFloatLit, "3.0E+2"},
		{TokenIntLit, "0"},
		{TokenDotDotEq, "..="},
		{TokenIntLit, "255"},
		{TokenIntLit, "1"},
		{TokenDot, "."},
		{TokenIdent, "abs"},
		{TokenLParen, "("},
		{TokenRParen, ")"},
		{TokenIdent, "t"},
		{TokenDot, "."},
		{TokenIntLit, "0"},
	}
	assertTokens(t, src, wants)
}

func TestStringsCharsAndAttributes(t *testing.T) {
	src := `@export("flutter") @bitcast<u16>(x) "a\nb\tc\\d\"e\'f\0g\x7Fπ" 'a' '\n' '\t' '\\' '\'' '\0' '\x41' 'π' asm!("nop")`
	wants := []wantTok{
		{TokenAt, "@"},
		{TokenIdent, "export"},
		{TokenLParen, "("},
		{TokenStringLit, `"flutter"`},
		{TokenRParen, ")"},
		{TokenAt, "@"},
		{TokenIdent, "bitcast"},
		{TokenLT, "<"},
		{TokenIdent, "u16"},
		{TokenGT, ">"},
		{TokenLParen, "("},
		{TokenIdent, "x"},
		{TokenRParen, ")"},
		{TokenStringLit, `"a\nb\tc\\d\"e\'f\0g\x7Fπ"`},
		{TokenCharLit, `'a'`},
		{TokenCharLit, `'\n'`},
		{TokenCharLit, `'\t'`},
		{TokenCharLit, `'\\'`},
		{TokenCharLit, `'\''`},
		{TokenCharLit, `'\0'`},
		{TokenCharLit, `'\x41'`},
		{TokenCharLit, `'π'`},
		{TokenIdent, "asm"},
		{TokenBang, "!"},
		{TokenLParen, "("},
		{TokenStringLit, `"nop"`},
		{TokenRParen, ")"},
	}
	assertTokens(t, src, wants)
}

func TestComments(t *testing.T) {
	src := `
// line comment
let /* inline */ x /* outer /* inner */ outer */ = 42; // trailing`
	assertTokens(t, src, []wantTok{
		{TokenLet, "let"},
		{TokenIdent, "x"},
		{TokenEq, "="},
		{TokenIntLit, "42"},
		{TokenSemicolon, ";"},
	})
}

func TestFunctionSignatureAndMatchArrow(t *testing.T) {
	src := `fn step(inout self) -> u32 { return 1 +% 2; }`
	assertTokens(t, src, []wantTok{
		{TokenFn, "fn"},
		{TokenIdent, "step"},
		{TokenLParen, "("},
		{TokenInout, "inout"},
		{TokenSelf, "self"},
		{TokenRParen, ")"},
		{TokenArrow, "->"},
		{TokenIdent, "u32"},
		{TokenLBrace, "{"},
		{TokenReturn, "return"},
		{TokenIntLit, "1"},
		{TokenPlusPercent, "+%"},
		{TokenIntLit, "2"},
		{TokenSemicolon, ";"},
		{TokenRBrace, "}"},
	})
}

func TestErrorRecoveryAndDiagnostics(t *testing.T) {
	tests := []struct {
		name      string
		src       string
		wantKinds []Kind
		wantErrs  int
	}{
		{
			name:      "unexpected_chars",
			src:       "let $ x ? = 1;",
			wantKinds: []Kind{TokenLet, TokenInvalid, TokenIdent, TokenInvalid, TokenEq, TokenIntLit, TokenSemicolon},
			wantErrs:  2,
		},
		{
			name:      "unterminated_string_newline_recovery",
			src:       "\"hello\nlet x = 1;",
			wantKinds: []Kind{TokenInvalid, TokenLet, TokenIdent, TokenEq, TokenIntLit, TokenSemicolon},
			wantErrs:  1,
		},
		{
			name:      "unterminated_string_eof",
			src:       `let s = "abc`,
			wantKinds: []Kind{TokenLet, TokenIdent, TokenEq, TokenInvalid},
			wantErrs:  1,
		},
		{
			name:      "invalid_string_escapes",
			src:       `"bad\q\x1z" 5`,
			wantKinds: []Kind{TokenInvalid, TokenIntLit},
			wantErrs:  2,
		},
		{
			name:      "char_errors",
			src:       `'' 'ab' 'z`,
			wantKinds: []Kind{TokenInvalid, TokenInvalid, TokenInvalid},
			wantErrs:  3,
		},
		{
			name:      "unterminated_nested_block_comment",
			src:       `let x = 1; /* outer /* inner */`,
			wantKinds: []Kind{TokenLet, TokenIdent, TokenEq, TokenIntLit, TokenSemicolon},
			wantErrs:  1,
		},
		{
			name:      "invalid_radix_literals",
			src:       `0x 0b 0b102 0o 0o78`,
			wantKinds: []Kind{TokenInvalid, TokenInvalid, TokenInvalid, TokenInvalid, TokenInvalid},
			wantErrs:  5,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var bag span.DiagBag
			got := New(span.FileID(2), tc.src, &bag).Tokenize()
			if got[len(got)-1].Kind != TokenEOF {
				t.Fatalf("missing TokenEOF")
			}
			gotNoEOF := got[:len(got)-1]
			if len(gotNoEOF) != len(tc.wantKinds) {
				t.Fatalf("got %d tokens (%+v), want %d (%+v)",
					len(gotNoEOF), gotNoEOF, len(tc.wantKinds), tc.wantKinds)
			}
			for i, k := range tc.wantKinds {
				if gotNoEOF[i].Kind != k {
					t.Errorf("token[%d] = %s, want %s", i, gotNoEOF[i].Kind, k)
				}
			}
			if bag.ErrorCount() != tc.wantErrs {
				t.Fatalf("error count = %d, want %d; diags = %+v", bag.ErrorCount(), tc.wantErrs, bag.Items)
			}
			for _, d := range bag.Items {
				if d.Code != "E0101" {
					t.Errorf("diag code = %q, want E0101", d.Code)
				}
			}
		})
	}
}

func TestNilDiagBagAndRepeatedEOF(t *testing.T) {
	lex := New(0, "let $ = 1", nil)
	tok1 := lex.Next()
	tok2 := lex.Next()
	tok3 := lex.Next()
	tok4 := lex.Next()
	eof1 := lex.Next()
	eof2 := lex.Next()

	if tok1.Kind != TokenLet || tok2.Kind != TokenInvalid || tok3.Kind != TokenEq || tok4.Kind != TokenIntLit {
		t.Fatalf("unexpected tokens: %+v %+v %+v %+v", tok1, tok2, tok3, tok4)
	}
	if eof1.Kind != TokenEOF || eof2.Kind != TokenEOF {
		t.Fatalf("expected repeated TokenEOF, got %+v %+v", eof1, eof2)
	}
	if eof1.Span.Start != 9 || eof1.Span.End != 9 {
		t.Fatalf("unexpected EOF span: %+v", eof1.Span)
	}
}
