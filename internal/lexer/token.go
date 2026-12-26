package lexer

import (
	"fmt"

	"silica/internal/span"
)

// Kind identifies the lexical category of a Token.
type Kind uint16

const (
	TokenInvalid Kind = iota
	TokenEOF

	// Identifiers and literals
	TokenIdent
	TokenIntLit
	TokenFloatLit
	TokenStringLit
	TokenFStringLit
	TokenCharLit

	// Keywords
	TokenPackage
	TokenImport
	TokenPub
	TokenStruct
	TokenEnum
	TokenBitStruct
	TokenInterface
	TokenImpl
	TokenFor
	TokenFn
	TokenUnsafe
	TokenExtern
	TokenLet
	TokenVar
	TokenReturn
	TokenBecome
	TokenIf
	TokenElse
	TokenWhile
	TokenSwitch
	TokenCase
	TokenBreak
	TokenContinue
	TokenDefer
	TokenMove
	TokenMut
	TokenConst
	TokenSelf
	TokenTrue
	TokenFalse
	TokenNone

	// Delimiters and special punctuation
	TokenLParen           // (
	TokenRParen           // )
	TokenLBrace           // {
	TokenRBrace           // }
	TokenLBracket         // [
	TokenRBracket         // ]
	TokenComma            // ,
	TokenColon            // :
	TokenSemicolon        // ;
	TokenDot              // .
	TokenDotDot           // ..
	TokenDotDotLT         // ..<
	TokenDotDotEq         // ..=
	TokenArrow            // ->
	TokenAt               // @
	TokenUnderscore       // _
	TokenQuestion         // ?
	TokenQuestionQuestion // ??

	// Assignment and compound assignment operators
	TokenEq      // =
	TokenPlusEq  // +=
	TokenMinusEq // -=
	TokenPipeEq  // |=
	TokenAmpEq   // &=
	TokenCaretEq // ^=
	TokenShlEq   // <<=
	TokenShrEq   // >>=

	// Arithmetic, bitwise, logical, and comparison operators
	TokenPlus    // +
	TokenMinus   // -
	TokenStar    // *
	TokenSlash   // /
	TokenPercent // %
	TokenShl     // <<
	TokenShr     // >>
	TokenAmp     // &
	TokenPipe    // |
	TokenCaret   // ^
	TokenAndAnd  // &&
	TokenOrOr    // ||
	TokenBang    // !
	TokenTilde   // ~
	TokenEqEq    // ==
	TokenBangEq  // !=
	TokenLT      // <
	TokenLE      // <=
	TokenGT      // >
	TokenGE      // >=
)

// Token represents a single lexical unit produced by the Lexer.
// For TokenAt, Text is "@", and any following attribute name is emitted
// as a separate TokenIdent.
type Token struct {
	Kind    Kind
	Text    string
	Span    span.Span
	AfterNL bool // true if whitespace or comments since the previous token contained at least one '\n'
}

var kindNames = [...]string{
	TokenInvalid:          "Invalid",
	TokenEOF:              "EOF",
	TokenIdent:            "Ident",
	TokenIntLit:           "IntLit",
	TokenFloatLit:         "FloatLit",
	TokenStringLit:        "StringLit",
	TokenFStringLit:       "FStringLit",
	TokenCharLit:          "CharLit",
	TokenPackage:          "package",
	TokenImport:           "import",
	TokenPub:              "pub",
	TokenStruct:           "struct",
	TokenEnum:             "enum",
	TokenBitStruct:        "bitstruct",
	TokenInterface:        "interface",
	TokenImpl:             "impl",
	TokenFor:              "for",
	TokenFn:               "fn",
	TokenUnsafe:           "unsafe",
	TokenExtern:           "extern",
	TokenLet:              "let",
	TokenVar:              "var",
	TokenReturn:           "return",
	TokenBecome:           "become",
	TokenIf:               "if",
	TokenElse:             "else",
	TokenWhile:            "while",
	TokenSwitch:           "switch",
	TokenCase:             "case",
	TokenBreak:            "break",
	TokenContinue:         "continue",
	TokenDefer:            "defer",
	TokenMove:             "move",
	TokenMut:              "mut",
	TokenConst:            "const",
	TokenSelf:             "self",
	TokenTrue:             "true",
	TokenFalse:            "false",
	TokenNone:             "none",
	TokenLParen:           "(",
	TokenRParen:           ")",
	TokenLBrace:           "{",
	TokenRBrace:           "}",
	TokenLBracket:         "[",
	TokenRBracket:         "]",
	TokenComma:            ",",
	TokenColon:            ":",
	TokenSemicolon:        ";",
	TokenDot:              ".",
	TokenDotDot:           "..",
	TokenDotDotLT:         "..<",
	TokenDotDotEq:         "..=",
	TokenArrow:            "->",
	TokenAt:               "@",
	TokenUnderscore:       "_",
	TokenQuestion:         "?",
	TokenQuestionQuestion: "??",
	TokenEq:               "=",
	TokenPlusEq:           "+=",
	TokenMinusEq:          "-=",
	TokenPipeEq:           "|=",
	TokenAmpEq:            "&=",
	TokenCaretEq:          "^=",
	TokenShlEq:            "<<=",
	TokenShrEq:            ">>=",
	TokenPlus:             "+",
	TokenMinus:            "-",
	TokenStar:             "*",
	TokenSlash:            "/",
	TokenPercent:          "%",
	TokenShl:              "<<",
	TokenShr:              ">>",
	TokenAmp:              "&",
	TokenPipe:             "|",
	TokenCaret:            "^",
	TokenAndAnd:           "&&",
	TokenOrOr:             "||",
	TokenBang:             "!",
	TokenTilde:            "~",
	TokenEqEq:             "==",
	TokenBangEq:           "!=",
	TokenLT:               "<",
	TokenLE:               "<=",
	TokenGT:               ">",
	TokenGE:               ">=",
}

// String returns a human-readable representation of k.
func (k Kind) String() string {
	if int(k) < len(kindNames) && kindNames[k] != "" {
		return kindNames[k]
	}
	return fmt.Sprintf("Kind(%d)", k)
}

// IsKeyword reports whether k is a reserved Silica keyword.
func (k Kind) IsKeyword() bool {
	return k >= TokenPackage && k <= TokenNone
}

var keywords = map[string]Kind{
	"package":   TokenPackage,
	"import":    TokenImport,
	"pub":       TokenPub,
	"struct":    TokenStruct,
	"enum":      TokenEnum,
	"bitstruct": TokenBitStruct,
	"interface": TokenInterface,
	"impl":      TokenImpl,
	"for":       TokenFor,
	"fn":        TokenFn,
	"unsafe":    TokenUnsafe,
	"extern":    TokenExtern,
	"let":       TokenLet,
	"var":       TokenVar,
	"return":    TokenReturn,
	"become":    TokenBecome,
	"if":        TokenIf,
	"else":      TokenElse,
	"while":     TokenWhile,
	"switch":    TokenSwitch,
	"case":      TokenCase,
	"break":     TokenBreak,
	"continue":  TokenContinue,
	"defer":     TokenDefer,
	"move":      TokenMove,
	"mut":       TokenMut,
	"const":     TokenConst,
	"self":      TokenSelf,
	"true":      TokenTrue,
	"false":     TokenFalse,
	"none":      TokenNone,
}

// LookupIdent returns the keyword Kind for s if it is a keyword, or TokenIdent otherwise.
func LookupIdent(s string) Kind {
	if k, ok := keywords[s]; ok {
		return k
	}
	return TokenIdent
}
