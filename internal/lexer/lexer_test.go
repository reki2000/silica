package lexer

import (
	"testing"

	"silica/internal/span"
)

type wantTok struct {
	kind    Kind
	text    string
	afterNL *bool
}

func nl(b bool) *bool { return &b }

func assertTokens(t *testing.T, src string, wants []wantTok) []Token {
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
		if w.afterNL != nil && gotNoEOF[i].AfterNL != *w.afterNL {
			t.Errorf("token[%d] (%s %q) AfterNL = %v, want %v",
				i, gotNoEOF[i].Kind, gotNoEOF[i].Text, gotNoEOF[i].AfterNL, *w.afterNL)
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
	return got
}

func TestKeywordsAndIdents(t *testing.T) {
	src := `package import pub struct enum bitstruct view of interface impl for fn unsafe extern as let var return become if else while switch case default break continue move mut const self true false none in some match inout _ _foo foo_bar _0`
	wants := []wantTok{
		{kind: TokenPackage, text: "package"},
		{kind: TokenImport, text: "import"},
		{kind: TokenPub, text: "pub"},
		{kind: TokenStruct, text: "struct"},
		{kind: TokenEnum, text: "enum"},
		{kind: TokenBitStruct, text: "bitstruct"},
		{kind: TokenView, text: "view"},
		{kind: TokenOf, text: "of"},
		{kind: TokenInterface, text: "interface"},
		{kind: TokenImpl, text: "impl"},
		{kind: TokenFor, text: "for"},
		{kind: TokenFn, text: "fn"},
		{kind: TokenUnsafe, text: "unsafe"},
		{kind: TokenExtern, text: "extern"},
		{kind: TokenAs, text: "as"},
		{kind: TokenLet, text: "let"},
		{kind: TokenVar, text: "var"},
		{kind: TokenReturn, text: "return"},
		{kind: TokenBecome, text: "become"},
		{kind: TokenIf, text: "if"},
		{kind: TokenElse, text: "else"},
		{kind: TokenWhile, text: "while"},
		{kind: TokenSwitch, text: "switch"},
		{kind: TokenCase, text: "case"},
		{kind: TokenDefault, text: "default"},
		{kind: TokenBreak, text: "break"},
		{kind: TokenContinue, text: "continue"},
		{kind: TokenMove, text: "move"},
		{kind: TokenMut, text: "mut"},
		{kind: TokenConst, text: "const"},
		{kind: TokenSelf, text: "self"},
		{kind: TokenTrue, text: "true"},
		{kind: TokenFalse, text: "false"},
		{kind: TokenNone, text: "none"},
		{kind: TokenIdent, text: "in"},
		{kind: TokenIdent, text: "some"},
		{kind: TokenIdent, text: "match"},
		{kind: TokenIdent, text: "inout"},
		{kind: TokenUnderscore, text: "_"},
		{kind: TokenIdent, text: "_foo"},
		{kind: TokenIdent, text: "foo_bar"},
		{kind: TokenIdent, text: "_0"},
	}
	assertTokens(t, src, wants)

	for _, w := range wants[:34] {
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
	for _, id := range []string{"in", "some", "match", "inout", "u8", "asm", "bits"} {
		if LookupIdent(id) != TokenIdent {
			t.Errorf("LookupIdent(%q) = %s, want TokenIdent", id, LookupIdent(id))
		}
	}
	for _, k := range []Kind{TokenInvalid, TokenEOF, TokenIdent, TokenIntLit, TokenLParen, TokenDotDotLT, TokenQuestionQuestion, TokenGE} {
		if k.IsKeyword() {
			t.Errorf("%s should not be keyword", k)
		}
	}
}

func TestOperatorsAndDelimiters(t *testing.T) {
	src := `+= -= |= &= ^= + - * / % << >> & | ^ && || ! ~ == != < <= > >= ( ) { } [ ] , : ; . .. ..< ..= -> = @ _ ? ??`
	wants := []wantTok{
		{kind: TokenPlusEq, text: "+="},
		{kind: TokenMinusEq, text: "-="},
		{kind: TokenPipeEq, text: "|="},
		{kind: TokenAmpEq, text: "&="},
		{kind: TokenCaretEq, text: "^="},
		{kind: TokenPlus, text: "+"},
		{kind: TokenMinus, text: "-"},
		{kind: TokenStar, text: "*"},
		{kind: TokenSlash, text: "/"},
		{kind: TokenPercent, text: "%"},
		{kind: TokenShl, text: "<<"},
		{kind: TokenShr, text: ">>"},
		{kind: TokenAmp, text: "&"},
		{kind: TokenPipe, text: "|"},
		{kind: TokenCaret, text: "^"},
		{kind: TokenAndAnd, text: "&&"},
		{kind: TokenOrOr, text: "||"},
		{kind: TokenBang, text: "!"},
		{kind: TokenTilde, text: "~"},
		{kind: TokenEqEq, text: "=="},
		{kind: TokenBangEq, text: "!="},
		{kind: TokenLT, text: "<"},
		{kind: TokenLE, text: "<="},
		{kind: TokenGT, text: ">"},
		{kind: TokenGE, text: ">="},
		{kind: TokenLParen, text: "("},
		{kind: TokenRParen, text: ")"},
		{kind: TokenLBrace, text: "{"},
		{kind: TokenRBrace, text: "}"},
		{kind: TokenLBracket, text: "["},
		{kind: TokenRBracket, text: "]"},
		{kind: TokenComma, text: ","},
		{kind: TokenColon, text: ":"},
		{kind: TokenSemicolon, text: ";"},
		{kind: TokenDot, text: "."},
		{kind: TokenDotDot, text: ".."},
		{kind: TokenDotDotLT, text: "..<"},
		{kind: TokenDotDotEq, text: "..="},
		{kind: TokenArrow, text: "->"},
		{kind: TokenEq, text: "="},
		{kind: TokenAt, text: "@"},
		{kind: TokenUnderscore, text: "_"},
		{kind: TokenQuestion, text: "?"},
		{kind: TokenQuestionQuestion, text: "??"},
	}
	assertTokens(t, src, wants)
}

func TestLongestMatchDisambiguation(t *testing.T) {
	// Ensure removed v0.1 multi-char operators split cleanly and longest match works for dots/questions.
	src := `... ??? => +% -% *% <<% >>% +| -|`
	wants := []wantTok{
		{kind: TokenDotDot, text: ".."},
		{kind: TokenDot, text: "."},
		{kind: TokenQuestionQuestion, text: "??"},
		{kind: TokenQuestion, text: "?"},
		{kind: TokenEq, text: "="},
		{kind: TokenGT, text: ">"},
		{kind: TokenPlus, text: "+"},
		{kind: TokenPercent, text: "%"},
		{kind: TokenMinus, text: "-"},
		{kind: TokenPercent, text: "%"},
		{kind: TokenStar, text: "*"},
		{kind: TokenPercent, text: "%"},
		{kind: TokenShl, text: "<<"},
		{kind: TokenPercent, text: "%"},
		{kind: TokenShr, text: ">>"},
		{kind: TokenPercent, text: "%"},
		{kind: TokenPlus, text: "+"},
		{kind: TokenPipe, text: "|"},
		{kind: TokenMinus, text: "-"},
		{kind: TokenPipe, text: "|"},
	}
	assertTokens(t, src, wants)
}

func TestBitsPatternsAndContiguousSpans(t *testing.T) {
	t.Run("bits_01_question_question_contiguous", func(t *testing.T) {
		got := assertTokens(t, `bits(01??)`, []wantTok{
			{kind: TokenIdent, text: "bits"},
			{kind: TokenLParen, text: "("},
			{kind: TokenIntLit, text: "01"},
			{kind: TokenQuestionQuestion, text: "??"},
			{kind: TokenRParen, text: ")"},
		})
		if got[2].Span.End != got[3].Span.Start {
			t.Fatalf("expected contiguous span between %q and %q: prev.End=%d cur.Start=%d",
				got[2].Text, got[3].Text, got[2].Span.End, got[3].Span.Start)
		}
		if got[3].AfterNL {
			t.Fatalf("expected AfterNL=false on contiguous ??")
		}
	})

	t.Run("bits_mixed_segments_and_contiguous_variants", func(t *testing.T) {
		got := assertTokens(t, `bits(10???, 00_1, 10_000, 000, 01?_0, _?01, dst u3, _ u4)`, []wantTok{
			{kind: TokenIdent, text: "bits"},
			{kind: TokenLParen, text: "("},
			{kind: TokenIntLit, text: "10"},
			{kind: TokenQuestionQuestion, text: "??"},
			{kind: TokenQuestion, text: "?"},
			{kind: TokenComma, text: ","},
			{kind: TokenIntLit, text: "00_1"},
			{kind: TokenComma, text: ","},
			{kind: TokenIntLit, text: "10_000"},
			{kind: TokenComma, text: ","},
			{kind: TokenIntLit, text: "000"},
			{kind: TokenComma, text: ","},
			{kind: TokenIntLit, text: "01"},
			{kind: TokenQuestion, text: "?"},
			{kind: TokenIdent, text: "_0"},
			{kind: TokenComma, text: ","},
			{kind: TokenUnderscore, text: "_"},
			{kind: TokenQuestion, text: "?"},
			{kind: TokenIntLit, text: "01"},
			{kind: TokenComma, text: ","},
			{kind: TokenIdent, text: "dst"},
			{kind: TokenIdent, text: "u3"},
			{kind: TokenComma, text: ","},
			{kind: TokenUnderscore, text: "_"},
			{kind: TokenIdent, text: "u4"},
			{kind: TokenRParen, text: ")"},
		})

		// Check contiguous groups: 10 + ?? + ?
		if got[2].Span.End != got[3].Span.Start || got[3].Span.End != got[4].Span.Start {
			t.Errorf("10??? spans not contiguous: %+v %+v %+v", got[2].Span, got[3].Span, got[4].Span)
		}
		// 01 + ? + _0
		if got[12].Span.End != got[13].Span.Start || got[13].Span.End != got[14].Span.Start {
			t.Errorf("01?_0 spans not contiguous: %+v %+v %+v", got[12].Span, got[13].Span, got[14].Span)
		}
		// _ + ? + 01
		if got[16].Span.End != got[17].Span.Start || got[17].Span.End != got[18].Span.Start {
			t.Errorf("_?01 spans not contiguous: %+v %+v %+v", got[16].Span, got[17].Span, got[18].Span)
		}
	})

	t.Run("bits_whitespace_breaks_contiguity", func(t *testing.T) {
		got := assertTokens(t, `bits(01 ??)`, []wantTok{
			{kind: TokenIdent, text: "bits"},
			{kind: TokenLParen, text: "("},
			{kind: TokenIntLit, text: "01"},
			{kind: TokenQuestionQuestion, text: "??"},
			{kind: TokenRParen, text: ")"},
		})
		if got[2].Span.End == got[3].Span.Start {
			t.Fatalf("expected non-contiguous span across whitespace: %+v %+v", got[2].Span, got[3].Span)
		}
	})
}

func TestNumbersAndRanges(t *testing.T) {
	src := `0 01 000 00_1 10_000 123_456 0xFF_00 0Xdead_BEEF 0b1010_0101 0B11_00 0o77 0O12_34 1.25 1_000.5_0 1e10 2.5e-3 3.0E+2 0..=255 0..<10 a..b 1.abs() t.0`
	wants := []wantTok{
		{kind: TokenIntLit, text: "0"},
		{kind: TokenIntLit, text: "01"},
		{kind: TokenIntLit, text: "000"},
		{kind: TokenIntLit, text: "00_1"},
		{kind: TokenIntLit, text: "10_000"},
		{kind: TokenIntLit, text: "123_456"},
		{kind: TokenIntLit, text: "0xFF_00"},
		{kind: TokenIntLit, text: "0Xdead_BEEF"},
		{kind: TokenIntLit, text: "0b1010_0101"},
		{kind: TokenIntLit, text: "0B11_00"},
		{kind: TokenIntLit, text: "0o77"},
		{kind: TokenIntLit, text: "0O12_34"},
		{kind: TokenFloatLit, text: "1.25"},
		{kind: TokenFloatLit, text: "1_000.5_0"},
		{kind: TokenFloatLit, text: "1e10"},
		{kind: TokenFloatLit, text: "2.5e-3"},
		{kind: TokenFloatLit, text: "3.0E+2"},
		{kind: TokenIntLit, text: "0"},
		{kind: TokenDotDotEq, text: "..="},
		{kind: TokenIntLit, text: "255"},
		{kind: TokenIntLit, text: "0"},
		{kind: TokenDotDotLT, text: "..<"},
		{kind: TokenIntLit, text: "10"},
		{kind: TokenIdent, text: "a"},
		{kind: TokenDotDot, text: ".."},
		{kind: TokenIdent, text: "b"},
		{kind: TokenIntLit, text: "1"},
		{kind: TokenDot, text: "."},
		{kind: TokenIdent, text: "abs"},
		{kind: TokenLParen, text: "("},
		{kind: TokenRParen, text: ")"},
		{kind: TokenIdent, text: "t"},
		{kind: TokenDot, text: "."},
		{kind: TokenIntLit, text: "0"},
	}
	assertTokens(t, src, wants)
}

func TestV02AndV03Constructs(t *testing.T) {
	src := `const MAX u32 = 100
for i in 0..<MAX {
	let v ?u32 = some(i)
	let x = v ?? none
	obj..field = ptr->val
}`
	wants := []wantTok{
		{kind: TokenConst, text: "const", afterNL: nl(false)},
		{kind: TokenIdent, text: "MAX", afterNL: nl(false)},
		{kind: TokenIdent, text: "u32", afterNL: nl(false)},
		{kind: TokenEq, text: "=", afterNL: nl(false)},
		{kind: TokenIntLit, text: "100", afterNL: nl(false)},
		{kind: TokenFor, text: "for", afterNL: nl(true)},
		{kind: TokenIdent, text: "i", afterNL: nl(false)},
		{kind: TokenIdent, text: "in", afterNL: nl(false)},
		{kind: TokenIntLit, text: "0", afterNL: nl(false)},
		{kind: TokenDotDotLT, text: "..<", afterNL: nl(false)},
		{kind: TokenIdent, text: "MAX", afterNL: nl(false)},
		{kind: TokenLBrace, text: "{", afterNL: nl(false)},
		{kind: TokenLet, text: "let", afterNL: nl(true)},
		{kind: TokenIdent, text: "v", afterNL: nl(false)},
		{kind: TokenQuestion, text: "?", afterNL: nl(false)},
		{kind: TokenIdent, text: "u32", afterNL: nl(false)},
		{kind: TokenEq, text: "=", afterNL: nl(false)},
		{kind: TokenIdent, text: "some", afterNL: nl(false)},
		{kind: TokenLParen, text: "(", afterNL: nl(false)},
		{kind: TokenIdent, text: "i", afterNL: nl(false)},
		{kind: TokenRParen, text: ")", afterNL: nl(false)},
		{kind: TokenLet, text: "let", afterNL: nl(true)},
		{kind: TokenIdent, text: "x", afterNL: nl(false)},
		{kind: TokenEq, text: "=", afterNL: nl(false)},
		{kind: TokenIdent, text: "v", afterNL: nl(false)},
		{kind: TokenQuestionQuestion, text: "??", afterNL: nl(false)},
		{kind: TokenNone, text: "none", afterNL: nl(false)},
		{kind: TokenIdent, text: "obj", afterNL: nl(true)},
		{kind: TokenDotDot, text: "..", afterNL: nl(false)},
		{kind: TokenIdent, text: "field", afterNL: nl(false)},
		{kind: TokenEq, text: "=", afterNL: nl(false)},
		{kind: TokenIdent, text: "ptr", afterNL: nl(false)},
		{kind: TokenArrow, text: "->", afterNL: nl(false)},
		{kind: TokenIdent, text: "val", afterNL: nl(false)},
		{kind: TokenRBrace, text: "}", afterNL: nl(true)},
	}
	assertTokens(t, src, wants)
}

func TestAfterNL(t *testing.T) {
	tests := []struct {
		name      string
		src       string
		wants     []wantTok
		eofAfterNL bool
	}{
		{
			name: "bare_lf",
			src:  "a\nb",
			wants: []wantTok{
				{kind: TokenIdent, text: "a", afterNL: nl(false)},
				{kind: TokenIdent, text: "b", afterNL: nl(true)},
			},
			eofAfterNL: false,
		},
		{
			name: "crlf",
			src:  "a\r\nb",
			wants: []wantTok{
				{kind: TokenIdent, text: "a", afterNL: nl(false)},
				{kind: TokenIdent, text: "b", afterNL: nl(true)},
			},
			eofAfterNL: false,
		},
		{
			name: "line_comment_lf_and_crlf",
			src:  "a // c1\nb // c2\r\nc",
			wants: []wantTok{
				{kind: TokenIdent, text: "a", afterNL: nl(false)},
				{kind: TokenIdent, text: "b", afterNL: nl(true)},
				{kind: TokenIdent, text: "c", afterNL: nl(true)},
			},
			eofAfterNL: false,
		},
		{
			name: "block_comment_inline_vs_nested_multiline",
			src:  "a /* inline */ b /* outer /* inner\n */ outer */ c",
			wants: []wantTok{
				{kind: TokenIdent, text: "a", afterNL: nl(false)},
				{kind: TokenIdent, text: "b", afterNL: nl(false)},
				{kind: TokenIdent, text: "c", afterNL: nl(true)},
			},
			eofAfterNL: false,
		},
		{
			name: "leading_newlines_and_comments_before_token_0",
			src:  "\n// lead\n/* nested\n*/ a",
			wants: []wantTok{
				{kind: TokenIdent, text: "a", afterNL: nl(true)},
			},
			eofAfterNL: false,
		},
		{
			name: "trailing_newline_sets_eof_afterNL",
			src:  "a\n",
			wants: []wantTok{
				{kind: TokenIdent, text: "a", afterNL: nl(false)},
			},
			eofAfterNL: true,
		},
		{
			name: "trailing_line_comment_with_newline_sets_eof_afterNL",
			src:  "a // tail\n",
			wants: []wantTok{
				{kind: TokenIdent, text: "a", afterNL: nl(false)},
			},
			eofAfterNL: true,
		},
		{
			name: "trailing_line_comment_without_newline_keeps_eof_false",
			src:  "a // tail",
			wants: []wantTok{
				{kind: TokenIdent, text: "a", afterNL: nl(false)},
			},
			eofAfterNL: false,
		},
		{
			name:       "empty_input_eof_false",
			src:        "",
			wants:      nil,
			eofAfterNL: false,
		},
		{
			name:       "only_newline_eof_true",
			src:        "\n",
			wants:      nil,
			eofAfterNL: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := assertTokens(t, tc.src, tc.wants)
			eof := got[len(got)-1]
			if eof.AfterNL != tc.eofAfterNL {
				t.Errorf("TokenEOF.AfterNL = %v, want %v", eof.AfterNL, tc.eofAfterNL)
			}
		})
	}
}

func TestStringsCharsAndAttributes(t *testing.T) {
	src := `@export("flutter") @repr(c) "a\nb\tc\\d\"e\'f\0g\x7Fπ" 'a' '\n' '\t' '\\' '\'' '\0' '\x41' 'π' asm("nop")`
	wants := []wantTok{
		{kind: TokenAt, text: "@"},
		{kind: TokenIdent, text: "export"},
		{kind: TokenLParen, text: "("},
		{kind: TokenStringLit, text: `"flutter"`},
		{kind: TokenRParen, text: ")"},
		{kind: TokenAt, text: "@"},
		{kind: TokenIdent, text: "repr"},
		{kind: TokenLParen, text: "("},
		{kind: TokenIdent, text: "c"},
		{kind: TokenRParen, text: ")"},
		{kind: TokenStringLit, text: `"a\nb\tc\\d\"e\'f\0g\x7Fπ"`},
		{kind: TokenCharLit, text: `'a'`},
		{kind: TokenCharLit, text: `'\n'`},
		{kind: TokenCharLit, text: `'\t'`},
		{kind: TokenCharLit, text: `'\\'`},
		{kind: TokenCharLit, text: `'\''`},
		{kind: TokenCharLit, text: `'\0'`},
		{kind: TokenCharLit, text: `'\x41'`},
		{kind: TokenCharLit, text: `'π'`},
		{kind: TokenIdent, text: "asm"},
		{kind: TokenLParen, text: "("},
		{kind: TokenStringLit, text: `"nop"`},
		{kind: TokenRParen, text: ")"},
	}
	assertTokens(t, src, wants)
}

func TestComments(t *testing.T) {
	src := `
// line comment
let /* inline */ x /* outer /* inner */ outer */ = 42; // trailing`
	got := assertTokens(t, src, []wantTok{
		{kind: TokenLet, text: "let", afterNL: nl(true)},
		{kind: TokenIdent, text: "x", afterNL: nl(false)},
		{kind: TokenEq, text: "=", afterNL: nl(false)},
		{kind: TokenIntLit, text: "42", afterNL: nl(false)},
		{kind: TokenSemicolon, text: ";", afterNL: nl(false)},
	})
	if got[len(got)-1].AfterNL {
		t.Errorf("expected EOF AfterNL=false for trailing comment without newline")
	}
}

func TestFunctionSignature(t *testing.T) {
	src := `fn step(mut self) u32 { return 1 + 2; }`
	assertTokens(t, src, []wantTok{
		{kind: TokenFn, text: "fn"},
		{kind: TokenIdent, text: "step"},
		{kind: TokenLParen, text: "("},
		{kind: TokenMut, text: "mut"},
		{kind: TokenSelf, text: "self"},
		{kind: TokenRParen, text: ")"},
		{kind: TokenIdent, text: "u32"},
		{kind: TokenLBrace, text: "{"},
		{kind: TokenReturn, text: "return"},
		{kind: TokenIntLit, text: "1"},
		{kind: TokenPlus, text: "+"},
		{kind: TokenIntLit, text: "2"},
		{kind: TokenSemicolon, text: ";"},
		{kind: TokenRBrace, text: "}"},
	})
}

func TestErrorRecoveryAndDiagnostics(t *testing.T) {
	tests := []struct {
		name       string
		src        string
		wantKinds  []Kind
		wantAfter  []bool
		eofAfterNL bool
		wantErrs   int
	}{
		{
			name:       "unexpected_chars",
			src:        "let $ x\n# = 1;",
			wantKinds:  []Kind{TokenLet, TokenInvalid, TokenIdent, TokenInvalid, TokenEq, TokenIntLit, TokenSemicolon},
			wantAfter:  []bool{false, false, false, true, false, false, false},
			eofAfterNL: false,
			wantErrs:   2,
		},
		{
			name:       "unterminated_string_newline_recovery",
			src:        "\"hello\nlet x = 1;",
			wantKinds:  []Kind{TokenInvalid, TokenLet, TokenIdent, TokenEq, TokenIntLit, TokenSemicolon},
			wantAfter:  []bool{false, true, false, false, false, false},
			eofAfterNL: false,
			wantErrs:   1,
		},
		{
			name:       "unterminated_string_eof",
			src:        `let s = "abc`,
			wantKinds:  []Kind{TokenLet, TokenIdent, TokenEq, TokenInvalid},
			wantAfter:  []bool{false, false, false, false},
			eofAfterNL: false,
			wantErrs:   1,
		},
		{
			name:       "invalid_string_escapes",
			src:        `"bad\q\x1z" 5`,
			wantKinds:  []Kind{TokenInvalid, TokenIntLit},
			wantAfter:  []bool{false, false},
			eofAfterNL: false,
			wantErrs:   2,
		},
		{
			name:       "char_errors",
			src:        `'' 'ab' 'z`,
			wantKinds:  []Kind{TokenInvalid, TokenInvalid, TokenInvalid},
			wantAfter:  []bool{false, false, false},
			eofAfterNL: false,
			wantErrs:   3,
		},
		{
			name:       "unterminated_nested_block_comment",
			src:        "let x = 1; /* outer /* inner\n*/",
			wantKinds:  []Kind{TokenLet, TokenIdent, TokenEq, TokenIntLit, TokenSemicolon},
			wantAfter:  []bool{false, false, false, false, false},
			eofAfterNL: true,
			wantErrs:   1,
		},
		{
			name:       "invalid_radix_literals",
			src:        `0x 0b 0b_ 0b102 0o 0o78`,
			wantKinds:  []Kind{TokenInvalid, TokenInvalid, TokenInvalid, TokenInvalid, TokenInvalid, TokenInvalid},
			wantAfter:  []bool{false, false, false, false, false, false},
			eofAfterNL: false,
			wantErrs:   6,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var bag span.DiagBag
			got := New(span.FileID(2), tc.src, &bag).Tokenize()
			if got[len(got)-1].Kind != TokenEOF {
				t.Fatalf("missing TokenEOF")
			}
			if got[len(got)-1].AfterNL != tc.eofAfterNL {
				t.Errorf("TokenEOF.AfterNL = %v, want %v", got[len(got)-1].AfterNL, tc.eofAfterNL)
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
				if gotNoEOF[i].AfterNL != tc.wantAfter[i] {
					t.Errorf("token[%d].AfterNL = %v, want %v", i, gotNoEOF[i].AfterNL, tc.wantAfter[i])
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
	lex := New(0, "let $ = 1\n", nil)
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
	if !eof1.AfterNL || eof2.AfterNL {
		t.Fatalf("unexpected EOF AfterNL: eof1=%v eof2=%v", eof1.AfterNL, eof2.AfterNL)
	}
	if eof1.Span.Start != 10 || eof1.Span.End != 10 {
		t.Fatalf("unexpected EOF span: %+v", eof1.Span)
	}
}

func TestShiftAssignTokens(t *testing.T) {
	bTrue := true
	assertTokens(t, "x <<= 2\ny >>= 3", []wantTok{
		{kind: TokenIdent, text: "x"},
		{kind: TokenShlEq, text: "<<="},
		{kind: TokenIntLit, text: "2"},
		{kind: TokenIdent, text: "y", afterNL: &bTrue},
		{kind: TokenShrEq, text: ">>="},
		{kind: TokenIntLit, text: "3"},
	})
}
