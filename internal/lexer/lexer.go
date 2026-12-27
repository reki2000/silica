package lexer

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"silica/internal/span"
)

// Lexer tokenizes Silica source code into a stream of Tokens.
type Lexer struct {
	file  span.FileID
	src   string
	pos   int
	diags *span.DiagBag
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
	afterNL := l.skipWhitespaceAndComments()
	if l.pos >= len(l.src) {
		return Token{
			Kind:    TokenEOF,
			Text:    "",
			Span:    l.spanAt(l.pos, l.pos),
			AfterNL: afterNL,
		}
	}

	start := l.pos
	c := l.src[l.pos]

	var tok Token
	switch {
	case c == '_':
		// Standalone underscore vs identifier starting with '_'
		if l.pos+1 >= len(l.src) || !isIdentCont(l.src[l.pos+1]) {
			l.pos++
			tok = l.makeToken(TokenUnderscore, start)
		} else {
			tok = l.scanIdent()
		}
	case isIdentStart(c):
		tok = l.scanIdent()
	case isDigit(c):
		tok = l.scanNumber()
	case c == '"':
		tok = l.scanString()
	case c == '\'':
		tok = l.scanChar()
	default:
		tok = l.scanPunct()
	}

	tok.AfterNL = afterNL
	return tok
}

func (l *Lexer) skipWhitespaceAndComments() bool {
	afterNL := false
	for l.pos < len(l.src) {
		c := l.src[l.pos]
		switch c {
		case ' ', '\t', '\r':
			l.pos++
		case '\n':
			afterNL = true
			l.pos++
		case '/':
			if l.hasPrefix("//") {
				l.pos += 2
				for l.pos < len(l.src) && l.src[l.pos] != '\n' {
					l.pos++
				}
			} else if l.hasPrefix("/*") {
				if l.skipBlockComment() {
					afterNL = true
				}
			} else {
				return afterNL
			}
		default:
			return afterNL
		}
	}
	return afterNL
}

func (l *Lexer) skipBlockComment() bool {
	start := l.pos
	l.pos += 2
	depth := 1
	hasNL := false
	for l.pos < len(l.src) && depth > 0 {
		if l.hasPrefix("/*") {
			depth++
			l.pos += 2
		} else if l.hasPrefix("*/") {
			depth--
			l.pos += 2
		} else {
			if l.src[l.pos] == '\n' {
				hasNL = true
			}
			l.pos++
		}
	}
	if depth > 0 {
		l.error(start, l.pos, "unterminated block comment")
	}
	return hasNL
}

func (l *Lexer) scanIdent() Token {
	start := l.pos
	l.pos++
	for l.pos < len(l.src) && isIdentCont(l.src[l.pos]) {
		l.pos++
	}
	text := l.src[start:l.pos]
	if text == "f" && l.pos < len(l.src) && l.src[l.pos] == '"' {
		return l.scanFString(start)
	}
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

	// Decimal integer (including leading-zero raw segments like 01, 000, 00_1) or float.
	l.scanDecDigits()
	isFloat := false

	// Only treat '.' as decimal point when followed by a digit (so '1..=10', '1..<10', '1..10', '1.abs()' work).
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

func (l *Lexer) scanFString(start int) Token {
	l.pos++ // skip opening '"'
	hasErr := false
	braceDepth := 0

	for l.pos < len(l.src) {
		c := l.src[l.pos]
		if braceDepth == 0 {
			if c == '"' {
				l.pos++
				if hasErr {
					return l.makeToken(TokenInvalid, start)
				}
				return l.makeToken(TokenFStringLit, start)
			}
			if c == '\n' || c == '\r' {
				l.error(start, l.pos, "unterminated f-string literal")
				return l.makeToken(TokenInvalid, start)
			}
			if c == '\\' {
				if !l.scanEscape() {
					hasErr = true
				}
				continue
			}
			if c == '{' {
				if l.pos+1 < len(l.src) && l.src[l.pos+1] == '{' {
					l.pos += 2
					continue
				}
				braceDepth = 1
				l.pos++
				continue
			}
			if c == '}' {
				if l.pos+1 < len(l.src) && l.src[l.pos+1] == '}' {
					l.pos += 2
					continue
				}
				l.error(l.pos, l.pos+1, "unmatched `}` in f-string literal (use `}}` for a literal `}`)")
				hasErr = true
				l.pos++
				continue
			}
			_, w := utf8.DecodeRuneInString(l.src[l.pos:])
			l.pos += w
		} else {
			if c == '\n' || c == '\r' {
				l.error(start, l.pos, "unterminated interpolation in f-string literal")
				return l.makeToken(TokenInvalid, start)
			}
			if c == '"' {
				l.pos++
				for l.pos < len(l.src) && l.src[l.pos] != '"' && l.src[l.pos] != '\n' && l.src[l.pos] != '\r' {
					if l.src[l.pos] == '\\' && l.pos+1 < len(l.src) {
						l.pos += 2
					} else {
						l.pos++
					}
				}
				if l.pos < len(l.src) && l.src[l.pos] == '"' {
					l.pos++
				}
				continue
			}
			if c == '\'' {
				l.pos++
				for l.pos < len(l.src) && l.src[l.pos] != '\'' && l.src[l.pos] != '\n' && l.src[l.pos] != '\r' {
					if l.src[l.pos] == '\\' && l.pos+1 < len(l.src) {
						l.pos += 2
					} else {
						l.pos++
					}
				}
				if l.pos < len(l.src) && l.src[l.pos] == '\'' {
					l.pos++
				}
				continue
			}
			if c == '{' {
				braceDepth++
				l.pos++
				continue
			}
			if c == '}' {
				braceDepth--
				l.pos++
				continue
			}
			_, w := utf8.DecodeRuneInString(l.src[l.pos:])
			l.pos += w
		}
	}

	l.error(start, l.pos, "unterminated f-string literal")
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
	case '?':
		if l.hasPrefix("??") {
			l.pos += 2
			return l.makeToken(TokenQuestionQuestion, start)
		}
		l.pos++
		return l.makeToken(TokenQuestion, start)
	case '.':
		switch {
		case l.hasPrefix("..="):
			l.pos += 3
			return l.makeToken(TokenDotDotEq, start)
		case l.hasPrefix("..<"):
			l.pos += 3
			return l.makeToken(TokenDotDotLT, start)
		case l.hasPrefix(".."):
			l.pos += 2
			return l.makeToken(TokenDotDot, start)
		default:
			l.pos++
			return l.makeToken(TokenDot, start)
		}
	case '=':
		if l.hasPrefix("==") {
			l.pos += 2
			return l.makeToken(TokenEqEq, start)
		}
		if l.hasPrefix("=>") {
			l.pos += 2
			return l.makeToken(TokenFatArrow, start)
		}
		l.pos++
		return l.makeToken(TokenEq, start)
	case '+':
		if l.hasPrefix("+=") {
			l.pos += 2
			return l.makeToken(TokenPlusEq, start)
		}
		l.pos++
		return l.makeToken(TokenPlus, start)
	case '-':
		switch {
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
		case l.hasPrefix("<<="):
			l.pos += 3
			return l.makeToken(TokenShlEq, start)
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
		case l.hasPrefix(">>="):
			l.pos += 3
			return l.makeToken(TokenShrEq, start)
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
