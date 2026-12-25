package lexer

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"silica/internal/span"
)

// Lexer tokenizes Silica v0.1 source code into a stream of Tokens.
type Lexer struct {
	file     span.FileID
	src      string
	pos      int
	diags    *span.DiagBag
	inBitPat bool
}

// New constructs a Lexer for src belonging to file. diags may be nil if callers
// do not need diagnostic messages recorded.
func New(file span.FileID, src string, diags *span.DiagBag) *Lexer {
	return &Lexer{
		file:  file,
		src:   src,
		diags: diags,
	}
}

// Tokenize lexes the entire input and returns all tokens, always terminated by TokenEOF.
func (l *Lexer) Tokenize() []Token {
	var tokens []Token
	for {
		tok := l.Next()
		tokens = append(tokens, tok)
		if tok.Kind == TokenEOF {
			return tokens
		}
	}
}

// Next returns the next Token from the input, or TokenEOF at end of file.
func (l *Lexer) Next() Token {
	l.skipWhitespaceAndComments()
	if l.pos >= len(l.src) {
		return Token{
			Kind: TokenEOF,
			Text: "",
			Span: l.spanAt(l.pos, l.pos),
		}
	}

	if l.inBitPat {
		if tok, ok := l.nextInBitPat(); ok {
			return tok
		}
	}

	start := l.pos
	c := l.src[l.pos]

	// Bit-pattern start: 0b[ or 0B[
	if (c == '0') && (l.hasPrefix("0b[") || l.hasPrefix("0B[")) {
		l.pos += 3
		l.inBitPat = true
		return l.makeToken(TokenBitPatStart, start)
	}

	// Standalone underscore vs identifier starting with '_'
	if c == '_' {
		if l.pos+1 >= len(l.src) || !isIdentCont(l.src[l.pos+1]) {
			l.pos++
			return l.makeToken(TokenUnderscore, start)
		}
		return l.scanIdent()
	}

	if isIdentStart(c) {
		return l.scanIdent()
	}

	if isDigit(c) {
		return l.scanNumber()
	}

	if c == '"' {
		return l.scanString()
	}

	if c == '\'' {
		return l.scanChar()
	}

	return l.scanPunct()
}

func (l *Lexer) nextInBitPat() (Token, bool) {
	start := l.pos
	c := l.src[l.pos]

	switch c {
	case ']':
		l.pos++
		l.inBitPat = false
		return l.makeToken(TokenRBracket, start), true
	case ',':
		l.pos++
		return l.makeToken(TokenComma, start), true
	case ':':
		l.pos++
		return l.makeToken(TokenColon, start), true
	case '0', '1', '?':
		for l.pos < len(l.src) && isBitPatChar(l.src[l.pos]) {
			l.pos++
		}
		return l.makeToken(TokenBitsLit, start), true
	case '_':
		// Distinguish standalone '_', BitsLit like '_01'/'_?', and Ident like '_foo'.
		end := l.pos + 1
		onlyBitPat := true
		hasBit := false
		for end < len(l.src) && (isBitPatChar(l.src[end]) || isIdentCont(l.src[end])) {
			ch := l.src[end]
			if !isBitPatChar(ch) {
				onlyBitPat = false
			}
			if ch == '0' || ch == '1' || ch == '?' {
				hasBit = true
			}
			end++
		}
		if end == start+1 {
			l.pos++
			return l.makeToken(TokenUnderscore, start), true
		}
		if onlyBitPat && hasBit {
			l.pos = end
			return l.makeToken(TokenBitsLit, start), true
		}
		return l.scanIdent(), true
	}

	if isIdentStart(c) {
		return l.scanIdent(), true
	}

	return Token{}, false
}

func (l *Lexer) skipWhitespaceAndComments() {
	for l.pos < len(l.src) {
		c := l.src[l.pos]
		switch c {
		case ' ', '\t', '\r', '\n':
			l.pos++
		case '/':
			if l.hasPrefix("//") {
				l.pos += 2
				for l.pos < len(l.src) && l.src[l.pos] != '\n' {
					l.pos++
				}
			} else if l.hasPrefix("/*") {
				l.skipBlockComment()
			} else {
				return
			}
		default:
			return
		}
	}
}

func (l *Lexer) skipBlockComment() {
	start := l.pos
	l.pos += 2
	depth := 1
	for l.pos < len(l.src) && depth > 0 {
		if l.hasPrefix("/*") {
			depth++
			l.pos += 2
		} else if l.hasPrefix("*/") {
			depth--
			l.pos += 2
		} else {
			l.pos++
		}
	}
	if depth > 0 {
		l.error(start, l.pos, "unterminated block comment")
	}
}

func (l *Lexer) scanIdent() Token {
	start := l.pos
	l.pos++
	for l.pos < len(l.src) && isIdentCont(l.src[l.pos]) {
		l.pos++
	}
	text := l.src[start:l.pos]
	return Token{
		Kind: LookupIdent(text),
		Text: text,
		Span: l.spanAt(start, l.pos),
	}
}

func (l *Lexer) scanNumber() Token {
	start := l.pos

	if l.hasPrefix("0x") || l.hasPrefix("0X") {
		l.pos += 2
		hasDigit := false
		for l.pos < len(l.src) && (isHexDigit(l.src[l.pos]) || l.src[l.pos] == '_') {
			if l.src[l.pos] != '_' {
				hasDigit = true
			}
			l.pos++
		}
		if !hasDigit {
			l.error(start, l.pos, "invalid hexadecimal literal")
			return l.makeToken(TokenInvalid, start)
		}
		return l.makeToken(TokenIntLit, start)
	}

	if l.hasPrefix("0b") || l.hasPrefix("0B") {
		l.pos += 2
		hasDigit := false
		badDigit := false
		for l.pos < len(l.src) && (isDigit(l.src[l.pos]) || l.src[l.pos] == '_') {
			ch := l.src[l.pos]
			if ch == '0' || ch == '1' {
				hasDigit = true
			} else if ch != '_' {
				badDigit = true
			}
			l.pos++
		}
		if !hasDigit || badDigit {
			l.error(start, l.pos, "invalid binary literal")
			return l.makeToken(TokenInvalid, start)
		}
		return l.makeToken(TokenIntLit, start)
	}

	if l.hasPrefix("0o") || l.hasPrefix("0O") {
		l.pos += 2
		hasDigit := false
		badDigit := false
		for l.pos < len(l.src) && (isDigit(l.src[l.pos]) || l.src[l.pos] == '_') {
			ch := l.src[l.pos]
			if ch >= '0' && ch <= '7' {
				hasDigit = true
			} else if ch != '_' {
				badDigit = true
			}
			l.pos++
		}
		if !hasDigit || badDigit {
			l.error(start, l.pos, "invalid octal literal")
			return l.makeToken(TokenInvalid, start)
		}
		return l.makeToken(TokenIntLit, start)
	}

	// Decimal integer or float
	l.scanDecDigits()
	isFloat := false

	// Only treat '.' as decimal point when followed by a digit (so '1..=10' and '1.abs()' work).
	if l.pos+1 < len(l.src) && l.src[l.pos] == '.' && isDigit(l.src[l.pos+1]) {
		isFloat = true
		l.pos++
		l.scanDecDigits()
	}

	if l.pos < len(l.src) && (l.src[l.pos] == 'e' || l.src[l.pos] == 'E') {
		expPos := l.pos + 1
		if expPos < len(l.src) && (l.src[expPos] == '+' || l.src[expPos] == '-') {
			expPos++
		}
		if expPos < len(l.src) && isDigit(l.src[expPos]) {
			isFloat = true
			l.pos = expPos
			l.scanDecDigits()
		}
	}

	if isFloat {
		return l.makeToken(TokenFloatLit, start)
	}
	return l.makeToken(TokenIntLit, start)
}

func (l *Lexer) scanDecDigits() {
	for l.pos < len(l.src) && (isDigit(l.src[l.pos]) || l.src[l.pos] == '_') {
		l.pos++
	}
}

func (l *Lexer) scanString() Token {
	start := l.pos
	l.pos++ // skip opening '"'
	hasErr := false

	for l.pos < len(l.src) {
		c := l.src[l.pos]
		if c == '"' {
			l.pos++
			if hasErr {
				return l.makeToken(TokenInvalid, start)
			}
			return l.makeToken(TokenStringLit, start)
		}
		if c == '\n' || c == '\r' {
			l.error(start, l.pos, "unterminated string literal")
			return l.makeToken(TokenInvalid, start)
		}
		if c == '\\' {
			if !l.scanEscape() {
				hasErr = true
			}
			continue
		}
		_, w := utf8.DecodeRuneInString(l.src[l.pos:])
		l.pos += w
	}

	l.error(start, l.pos, "unterminated string literal")
	return l.makeToken(TokenInvalid, start)
}

func (l *Lexer) scanChar() Token {
	start := l.pos
	l.pos++ // skip opening '\''

	if l.pos >= len(l.src) || l.src[l.pos] == '\n' || l.src[l.pos] == '\r' {
		l.error(start, l.pos, "unterminated character literal")
		return l.makeToken(TokenInvalid, start)
	}

	if l.src[l.pos] == '\'' {
		l.pos++
		l.error(start, l.pos, "empty character literal")
		return l.makeToken(TokenInvalid, start)
	}

	valid := true
	if l.src[l.pos] == '\\' {
		valid = l.scanEscape()
	} else {
		_, w := utf8.DecodeRuneInString(l.src[l.pos:])
		l.pos += w
	}

	if l.pos < len(l.src) && l.src[l.pos] == '\'' {
		l.pos++
		if !valid {
			return l.makeToken(TokenInvalid, start)
		}
		return l.makeToken(TokenCharLit, start)
	}

	for l.pos < len(l.src) && l.src[l.pos] != '\'' && l.src[l.pos] != '\n' && l.src[l.pos] != '\r' {
		if l.src[l.pos] == '\\' && l.pos+1 < len(l.src) && l.src[l.pos+1] != '\n' && l.src[l.pos+1] != '\r' {
			l.pos += 2
			continue
		}
		_, w := utf8.DecodeRuneInString(l.src[l.pos:])
		l.pos += w
	}
	if l.pos < len(l.src) && l.src[l.pos] == '\'' {
		l.pos++
		l.error(start, l.pos, "character literal may only contain one character")
		return l.makeToken(TokenInvalid, start)
	}

	l.error(start, l.pos, "unterminated character literal")
	return l.makeToken(TokenInvalid, start)
}

func (l *Lexer) scanEscape() bool {
	escStart := l.pos
	l.pos++ // skip '\\'
	if l.pos >= len(l.src) || l.src[l.pos] == '\n' || l.src[l.pos] == '\r' {
		return false
	}

	switch l.src[l.pos] {
	case 'n', 'r', 't', '\\', '"', '\'', '0':
		l.pos++
		return true
	case 'x':
		l.pos++
		if l.pos+2 <= len(l.src) && isHexDigit(l.src[l.pos]) && isHexDigit(l.src[l.pos+1]) {
			l.pos += 2
			return true
		}
		l.error(escStart, l.pos, "invalid \\xNN escape sequence")
		return false
	default:
		_, w := utf8.DecodeRuneInString(l.src[l.pos:])
		l.pos += w
		l.error(escStart, l.pos, fmt.Sprintf("unknown escape sequence %q", l.src[escStart:l.pos]))
		return false
	}
}

func (l *Lexer) scanPunct() Token {
	start := l.pos
	switch l.src[l.pos] {
	case '(':
		l.pos++
		return l.makeToken(TokenLParen, start)
	case ')':
		l.pos++
		return l.makeToken(TokenRParen, start)
	case '{':
		l.pos++
		return l.makeToken(TokenLBrace, start)
	case '}':
		l.pos++
		return l.makeToken(TokenRBrace, start)
	case '[':
		l.pos++
		return l.makeToken(TokenLBracket, start)
	case ']':
		l.pos++
		return l.makeToken(TokenRBracket, start)
	case ',':
		l.pos++
		return l.makeToken(TokenComma, start)
	case ':':
		l.pos++
		return l.makeToken(TokenColon, start)
	case ';':
		l.pos++
		return l.makeToken(TokenSemicolon, start)
	case '@':
		l.pos++
		return l.makeToken(TokenAt, start)
	case '~':
		l.pos++
		return l.makeToken(TokenTilde, start)
	case '.':
		if l.hasPrefix("..=") {
			l.pos += 3
			return l.makeToken(TokenDotDotEq, start)
		}
		l.pos++
		return l.makeToken(TokenDot, start)
	case '=':
		if l.hasPrefix("=>") {
			l.pos += 2
			return l.makeToken(TokenFatArrow, start)
		}
		if l.hasPrefix("==") {
			l.pos += 2
			return l.makeToken(TokenEqEq, start)
		}
		l.pos++
		return l.makeToken(TokenEq, start)
	case '+':
		switch {
		case l.hasPrefix("+%="):
			l.pos += 3
			return l.makeToken(TokenPlusPercentEq, start)
		case l.hasPrefix("+%"):
			l.pos += 2
			return l.makeToken(TokenPlusPercent, start)
		case l.hasPrefix("+|"):
			l.pos += 2
			return l.makeToken(TokenPlusPipe, start)
		case l.hasPrefix("+="):
			l.pos += 2
			return l.makeToken(TokenPlusEq, start)
		default:
			l.pos++
			return l.makeToken(TokenPlus, start)
		}
	case '-':
		switch {
		case l.hasPrefix("-%="):
			l.pos += 3
			return l.makeToken(TokenMinusPercentEq, start)
		case l.hasPrefix("-%"):
			l.pos += 2
			return l.makeToken(TokenMinusPercent, start)
		case l.hasPrefix("-|"):
			l.pos += 2
			return l.makeToken(TokenMinusPipe, start)
		case l.hasPrefix("-="):
			l.pos += 2
			return l.makeToken(TokenMinusEq, start)
		case l.hasPrefix("->"):
			l.pos += 2
			return l.makeToken(TokenArrow, start)
		default:
			l.pos++
			return l.makeToken(TokenMinus, start)
		}
	case '*':
		if l.hasPrefix("*%") {
			l.pos += 2
			return l.makeToken(TokenStarPercent, start)
		}
		l.pos++
		return l.makeToken(TokenStar, start)
	case '/':
		l.pos++
		return l.makeToken(TokenSlash, start)
	case '%':
		l.pos++
		return l.makeToken(TokenPercent, start)
	case '<':
		switch {
		case l.hasPrefix("<<%"):
			l.pos += 3
			return l.makeToken(TokenShlPercent, start)
		case l.hasPrefix("<<"):
			l.pos += 2
			return l.makeToken(TokenShl, start)
		case l.hasPrefix("<="):
			l.pos += 2
			return l.makeToken(TokenLE, start)
		default:
			l.pos++
			return l.makeToken(TokenLT, start)
		}
	case '>':
		switch {
		case l.hasPrefix(">>%"):
			l.pos += 3
			return l.makeToken(TokenShrPercent, start)
		case l.hasPrefix(">>"):
			l.pos += 2
			return l.makeToken(TokenShr, start)
		case l.hasPrefix(">="):
			l.pos += 2
			return l.makeToken(TokenGE, start)
		default:
			l.pos++
			return l.makeToken(TokenGT, start)
		}
	case '&':
		switch {
		case l.hasPrefix("&&"):
			l.pos += 2
			return l.makeToken(TokenAndAnd, start)
		case l.hasPrefix("&="):
			l.pos += 2
			return l.makeToken(TokenAmpEq, start)
		default:
			l.pos++
			return l.makeToken(TokenAmp, start)
		}
	case '|':
		switch {
		case l.hasPrefix("||"):
			l.pos += 2
			return l.makeToken(TokenOrOr, start)
		case l.hasPrefix("|="):
			l.pos += 2
			return l.makeToken(TokenPipeEq, start)
		default:
			l.pos++
			return l.makeToken(TokenPipe, start)
		}
	case '^':
		if l.hasPrefix("^=") {
			l.pos += 2
			return l.makeToken(TokenCaretEq, start)
		}
		l.pos++
		return l.makeToken(TokenCaret, start)
	case '!':
		if l.hasPrefix("!=") {
			l.pos += 2
			return l.makeToken(TokenBangEq, start)
		}
		l.pos++
		return l.makeToken(TokenBang, start)
	default:
		r, w := utf8.DecodeRuneInString(l.src[l.pos:])
		l.pos += w
		l.error(start, l.pos, fmt.Sprintf("unexpected character %q", r))
		return l.makeToken(TokenInvalid, start)
	}
}

func (l *Lexer) hasPrefix(p string) bool {
	return strings.HasPrefix(l.src[l.pos:], p)
}

func (l *Lexer) spanAt(start, end int) span.Span {
	return span.Span{
		File:  l.file,
		Start: uint32(start),
		End:   uint32(end),
	}
}

func (l *Lexer) makeToken(kind Kind, start int) Token {
	return Token{
		Kind: kind,
		Text: l.src[start:l.pos],
		Span: l.spanAt(start, l.pos),
	}
}

func (l *Lexer) error(start, end int, msg string) {
	if l.diags != nil {
		l.diags.Errorf("E0101", l.spanAt(start, end), msg)
	}
}

func isIdentStart(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
}

func isIdentCont(c byte) bool {
	return isIdentStart(c) || isDigit(c)
}

func isDigit(c byte) bool {
	return c >= '0' && c <= '9'
}

func isHexDigit(c byte) bool {
	return isDigit(c) || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

func isBitPatChar(c byte) bool {
	return c == '0' || c == '1' || c == '?' || c == '_'
}
