// Package format implements the canonical Silica source layout used by `slc fmt`.
//
// The formatter keeps the author's line breaks and decides everything else: indentation,
// spacing, blank lines, trailing-comment alignment, and optional semicolons. It also rewrites
// deprecated syntax to its current form. There are no options.
package format

import (
	"errors"
	"strings"
	"unicode/utf8"

	"silica/internal/lexer"
	"silica/internal/parser"
	"silica/internal/span"
)

const indentUnit = "    "

// item is one token or comment to print.
type item struct {
	text    string
	kind    lexer.Kind
	roles   parser.Role
	comment bool
	nl      int // line breaks before the item: 0, 1, or 2 (blank line)
}

func (it *item) has(r parser.Role) bool { return it.roles&r != 0 }

func (it *item) isLineComment() bool { return it.comment && strings.HasPrefix(it.text, "//") }

// Source formats src. Syntax errors are reported to diags and returned as an error; src is
// then left alone.
func Source(file span.FileID, src string, diags *span.DiagBag) (string, error) {
	var local span.DiagBag
	_, tokens, layout := parser.ParseLayout(file, src, &local)
	if local.HasErrors() {
		for _, d := range local.Items {
			if d.Severity == span.SeverityError {
				diags.Add(d)
			}
		}
		return "", errors.New("syntax errors")
	}
	items := buildItems(src, tokens, layout)
	normalizeBreaks(items)
	out := alignComments(render(items))
	if !sameTokens(items, out) {
		return "", errors.New("internal formatter error: output does not match the input; file left unchanged")
	}
	return out, nil
}

// buildItems merges tokens, comments, and the parser's rewrites into one list.
func buildItems(src string, tokens []lexer.Token, layout *parser.Layout) []item {
	var items []item
	pendingNL := 0
	prefix := ""
	var carried parser.Role
	end := 0
	for i, tok := range tokens {
		comments, nl := scanGap(src[end:tok.Span.Start])
		end = int(tok.Span.End)
		for _, c := range comments {
			c.nl = max(c.nl, pendingNL)
			pendingNL = 0
			items = append(items, c)
		}
		nl = max(nl, pendingNL)
		pendingNL = 0
		if tok.Kind == lexer.TokenEOF {
			items = append(items, item{kind: tok.Kind, nl: nl})
			break
		}
		it := item{text: tok.Text, kind: tok.Kind, roles: layout.Roles[i] | carried, nl: nl}
		carried = 0
		text, rewritten := layout.Rewrite[i]
		if rewritten && text == "" {
			pendingNL = nl
			prefix += layout.Prefix[i]
			carried = it.roles & parser.LineStart
			continue
		}
		if rewritten {
			it.text = text
			switch text {
			case "..<":
				it.kind = lexer.TokenDotDotLT
			case "else":
				it.kind = lexer.TokenElse
			default:
				it.kind = lexer.TokenIf
			}
		}
		it.text = prefix + layout.Prefix[i] + it.text + layout.Suffix[i]
		prefix = ""
		items = append(items, it)
	}
	return dropSemicolons(items)
}

// scanGap splits the text between two tokens into comments and trailing line breaks.
func scanGap(gap string) (comments []item, nl int) {
	for i := 0; i < len(gap); {
		switch {
		case gap[i] == '\n':
			nl = min(nl+1, 2)
			i++
		case strings.HasPrefix(gap[i:], "//"):
			end := strings.IndexByte(gap[i:], '\n')
			if end < 0 {
				end = len(gap) - i
			}
			comments = append(comments, item{text: strings.TrimRight(gap[i:i+end], " \t\r"), comment: true, nl: nl})
			nl = 0
			i += end
		case strings.HasPrefix(gap[i:], "/*"):
			depth, j := 0, i
			for j < len(gap) {
				if strings.HasPrefix(gap[j:], "/*") {
					depth++
					j += 2
				} else if strings.HasPrefix(gap[j:], "*/") {
					depth--
					j += 2
					if depth == 0 {
						break
					}
				} else {
					j++
				}
			}
			comments = append(comments, item{text: gap[i:j], comment: true, nl: nl})
			nl = 0
			i = j
		default:
			i++
		}
	}
	return comments, nl
}

// dropSemicolons removes semicolons at the end of a line, where the line break already ends
// the statement. A semicolon stays if it discards a block's value or if the next line would
// otherwise continue the statement.
func dropSemicolons(items []item) []item {
	out := items[:0]
	for i, it := range items {
		if it.kind == lexer.TokenSemicolon && !it.comment && len(out) > 0 {
			next := i + 1
			broken := false
			for next < len(items) && items[next].comment {
				broken = broken || items[next].nl > 0
				next++
			}
			if next < len(items) && (broken || items[next].nl > 0 || items[next].kind == lexer.TokenEOF) {
				n := items[next]
				endsBlock := n.kind == lexer.TokenRBrace || n.has(parser.ArmStart)
				if !(endsBlock && it.has(parser.KeepSemi)) && (endsBlock || n.has(parser.LineStart) || n.kind == lexer.TokenEOF) {
					continue
				}
			}
		}
		out = append(out, it)
	}
	return out
}

// normalizeBreaks applies the few rules about line breaks that are not left to the author.
func normalizeBreaks(items []item) {
	if len(items) > 0 {
		items[0].nl = 0
	}
	type brace struct{ open, line int }
	var stack []brace
	line := 0
	for i := range items {
		it := &items[i]
		if i > 0 && !items[i-1].comment && !it.comment {
			prev := &items[i-1]
			joinElse := it.kind == lexer.TokenElse && !it.has(parser.ArmStart) && prev.kind == lexer.TokenRBrace && prev.nl > 0
			joinBrace := it.kind == lexer.TokenLBrace && !it.has(parser.LineStart)
			if joinElse || joinBrace {
				it.nl = 0
			}
		}
		if i > 0 && items[i-1].isLineComment() && it.nl == 0 {
			it.nl = 1
		}
		// No blank line directly inside braces.
		if i > 0 && items[i-1].kind == lexer.TokenLBrace && !items[i-1].comment {
			it.nl = min(it.nl, 1)
		}
		if it.comment {
			if it.nl > 0 {
				line++
			}
			line += strings.Count(it.text, "\n")
			continue
		}
		switch it.kind {
		case lexer.TokenLBrace:
			if it.nl > 0 {
				line++
			}
			stack = append(stack, brace{i, line})
			continue
		case lexer.TokenRBrace:
			it.nl = min(it.nl, 1)
			if len(stack) > 0 {
				b := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				if it.nl == 0 && b.line != line && !items[b.open].has(parser.StructLit) {
					it.nl = 1
				}
				if it.nl > 0 && !items[b.open].has(parser.StructLit) && items[b.open+1].nl == 0 && !items[b.open+1].comment {
					items[b.open+1].nl = 1
				}
			}
		}
		if it.nl > 0 {
			line++
		}
	}
}

// bracket is an open bracket during rendering.
type bracket struct {
	base   int  // indentation of the line holding the bracket
	stmts  bool // contents are statements or members, so other lines are continuations
	isArms bool // contents are `case` arms, which align with the bracket's line
}

// outLine is one printed line; trailing is a comment after code.
type outLine struct {
	indent   int
	code     string
	trailing string
}

func render(items []item) []outLine {
	var lines []outLine
	var stack []bracket
	var cur strings.Builder
	indent := 0
	header := 0 // indentation of the line where the current block header began
	trailing := ""
	started := false
	flush := func() {
		if started {
			lines = append(lines, outLine{indent, cur.String(), trailing})
		}
		cur.Reset()
		trailing = ""
		started = false
	}
	var prev *item
	for i := range items {
		it := &items[i]
		if it.kind == lexer.TokenEOF && !it.comment {
			break
		}
		if it.nl > 0 || prev == nil {
			flush()
			if it.nl > 1 {
				lines = append(lines, outLine{})
			}
			indent = lineIndent(items, i, stack)
			started = true
		} else if it.isLineComment() {
			trailing = it.text
			prev = it
			continue
		} else if spaceBetween(prev, it) {
			cur.WriteByte(' ')
		}
		cur.WriteString(it.text)
		if !it.comment {
			if it.has(parser.LineStart) {
				header = indent
			}
			switch it.kind {
			case lexer.TokenIf, lexer.TokenElse, lexer.TokenFor, lexer.TokenUnsafe:
				header = indent
			case lexer.TokenLBrace:
				if it.has(parser.StructLit) {
					stack = append(stack, bracket{base: indent})
				} else {
					stack = append(stack, bracket{base: header, stmts: true, isArms: it.has(parser.ArmsOpen)})
				}
			case lexer.TokenLParen, lexer.TokenLBracket:
				stack = append(stack, bracket{base: indent})
			case lexer.TokenRBrace, lexer.TokenRParen, lexer.TokenRBracket:
				if len(stack) > 0 {
					stack = stack[:len(stack)-1]
				}
			}
		}
		prev = it
	}
	flush()
	return lines
}

// lineIndent computes the indentation of a line starting at items[i].
func lineIndent(items []item, i int, stack []bracket) int {
	it := &items[i]
	// A comment is indented like the code it precedes.
	commentOnly := it.comment
	for j := i; it.comment; j++ {
		it = &items[j]
	}
	starts := it.has(parser.LineStart) || commentOnly || (it.kind == lexer.TokenElse && items[i-1].kind == lexer.TokenRBrace)
	if len(stack) == 0 {
		if starts || it.kind == lexer.TokenEOF {
			return 0
		}
		return 1
	}
	top := stack[len(stack)-1]
	switch it.kind {
	case lexer.TokenRBrace, lexer.TokenRParen, lexer.TokenRBracket:
		if !commentOnly {
			return top.base
		}
	}
	if top.isArms && it.has(parser.ArmStart) {
		return top.base
	}
	if top.stmts && !starts {
		return top.base + 2
	}
	return top.base + 1
}

// spaceBetween decides whether two items on one line are separated by a space.
func spaceBetween(a, b *item) bool {
	if a.comment || b.comment {
		return true
	}
	if a.has(parser.TightAfter) || b.has(parser.TightBefore) {
		return false
	}
	switch a.kind {
	case lexer.TokenLParen, lexer.TokenLBracket, lexer.TokenDot, lexer.TokenArrow, lexer.TokenDotDotLT, lexer.TokenDotDotEq:
		return false
	case lexer.TokenLBrace:
		return !a.has(parser.StructLit) && b.kind != lexer.TokenRBrace
	}
	if b.has(parser.SpaceBefore) {
		return true
	}
	switch b.kind {
	case lexer.TokenRParen, lexer.TokenRBracket, lexer.TokenComma, lexer.TokenSemicolon, lexer.TokenColon,
		lexer.TokenDot, lexer.TokenArrow, lexer.TokenDotDotLT, lexer.TokenDotDotEq:
		return false
	case lexer.TokenLBrace:
		return !b.has(parser.StructLit)
	case lexer.TokenRBrace:
		// Struct literals are written `P{x: 1}`, blocks `{ x }`.
		return !b.has(parser.TightBefore)
	}
	return true
}

// alignComments lines up trailing comments of consecutive lines and joins the result.
func alignComments(lines []outLine) string {
	var sb strings.Builder
	for i := 0; i < len(lines); {
		j := i
		width := 0
		for j < len(lines) && lines[j].trailing != "" && lines[j].indent == lines[i].indent {
			width = max(width, utf8.RuneCountInString(lines[j].code))
			j++
		}
		if j == i {
			j++
		}
		for _, l := range lines[i:j] {
			if l.code != "" {
				sb.WriteString(strings.Repeat(indentUnit, l.indent))
				sb.WriteString(l.code)
			}
			if l.trailing != "" {
				sb.WriteString(strings.Repeat(" ", width-utf8.RuneCountInString(l.code)+1))
				sb.WriteString(l.trailing)
			}
			sb.WriteByte('\n')
		}
		i = j
	}
	return sb.String()
}

// sameTokens is a safety net: the output must lex to exactly the tokens that were printed.
func sameTokens(items []item, out string) bool {
	var want []lexer.Token
	for i := range items {
		if !items[i].comment && items[i].kind != lexer.TokenEOF {
			toks := lexer.New(0, items[i].text, nil).Tokenize()
			want = append(want, toks[:len(toks)-1]...)
		}
	}
	got := lexer.New(0, out, nil).Tokenize()
	got = got[:len(got)-1]
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i].Kind != want[i].Kind || got[i].Text != want[i].Text {
			return false
		}
	}
	return true
}
