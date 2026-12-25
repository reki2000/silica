package span

import (
	"fmt"
	"strings"
)

// Render renders a single Diagnostic in Rust/Silica multi-span diagnostic style.
func Render(sm *SourceMap, d Diagnostic) string {
	var sb strings.Builder

	sevStr := d.Severity.String()
	if d.Code != "" {
		fmt.Fprintf(&sb, "%s[%s]: %s\n", sevStr, d.Code, d.Message)
	} else {
		fmt.Fprintf(&sb, "%s: %s\n", sevStr, d.Message)
	}

	if len(d.Labels) == 0 {
		// Render notes and help even if no labels
		renderNotesAndHelp(&sb, d)
		return sb.String()
	}

	// Find primary file & location for the pointer header (--> file:line:col)
	// Usually first primary label, or first label if no primary.
	var primaryLabel *Label
	for i := range d.Labels {
		if d.Labels[i].Primary {
			primaryLabel = &d.Labels[i]
			break
		}
	}
	if primaryLabel == nil && len(d.Labels) > 0 {
		primaryLabel = &d.Labels[0]
	}

	if sm != nil && primaryLabel != nil {
		fileName := sm.FileName(primaryLabel.Span.File)
		line, col := sm.LineCol(primaryLabel.Span.File, primaryLabel.Span.Start)
		fmt.Fprintf(&sb, "  --> %s:%d:%d\n", fileName, line, col)
	} else {
		sb.WriteString("  --> <unknown>:1:1\n")
	}

	// Empty line gutter
	gutterWidth := 3 // e.g. "  | "
	sb.WriteString(strings.Repeat(" ", gutterWidth) + "|\n")

	// Group labels by file and line to render source lines cleanly
	type LineRef struct {
		file   FileID
		line   int
		labels []Label
	}

	// Gather lines referenced by labels
	lineMap := make(map[string]*LineRef)
	var lineRefs []*LineRef

	for _, l := range d.Labels {
		if sm == nil {
			continue
		}
		startLine, _ := sm.LineCol(l.Span.File, l.Span.Start)
		key := fmt.Sprintf("%d:%d", l.Span.File, startLine)
		ref, exists := lineMap[key]
		if !exists {
			ref = &LineRef{
				file:   l.Span.File,
				line:   startLine,
				labels: nil,
			}
			lineMap[key] = ref
			lineRefs = append(lineRefs, ref)
		}
		ref.labels = append(ref.labels, l)
	}

	// Render each line ref
	for _, ref := range lineRefs {
		lineText := sm.LineText(ref.file, ref.line)
		lineNumStr := fmt.Sprintf("%d", ref.line)
		padding := ""
		if len(lineNumStr) < 3 {
			padding = strings.Repeat(" ", 3-len(lineNumStr))
		}
		fmt.Fprintf(&sb, "%s%s | %s\n", padding, lineNumStr, lineText)

		// Build underline string for this line
		maxLen := len([]rune(lineText))
		if maxLen == 0 {
			maxLen = 1
		}
		underlines := make([]rune, maxLen+10)
		for i := range underlines {
			underlines[i] = ' '
		}

		// Track inline label messages to print below
		type InlineMsg struct {
			col int
			msg string
		}
		var inlineMsgs []InlineMsg

		for _, lbl := range ref.labels {
			startLine, startCol := sm.LineCol(lbl.Span.File, lbl.Span.Start)
			endLine, endCol := sm.LineCol(lbl.Span.File, lbl.Span.End)

			if startLine != ref.line {
				startCol = 1
			}
			if endLine != ref.line {
				endCol = len([]rune(lineText)) + 1
			}
			if lbl.Span.Start == lbl.Span.End {
				if endCol < startCol {
					endCol = startCol
				}
			}

			char := '-'
			if lbl.Primary {
				char = '^'
			}

			cStart := startCol - 1
			if cStart < 0 {
				cStart = 0
			}
			cEnd := endCol - 1
			if cEnd <= cStart {
				cEnd = cStart + 1
			}
			if cEnd > len(underlines) {
				cEnd = len(underlines)
			}

			for c := cStart; c < cEnd; c++ {
				if c < len(underlines) {
					underlines[c] = char
				}
			}

			if lbl.Message != "" {
				inlineMsgs = append(inlineMsgs, InlineMsg{col: startCol, msg: lbl.Message})
			}
		}

		// Trim trailing spaces from underlines
		uStr := strings.TrimRight(string(underlines), " ")
		if uStr != "" {
			fmt.Fprintf(&sb, "    | %s\n", uStr)
		}

		// Print inline messages if any
		for _, im := range inlineMsgs {
			spaces := strings.Repeat(" ", im.col-1)
			fmt.Fprintf(&sb, "    | %s= %s\n", spaces, im.msg)
		}
	}

	renderNotesAndHelp(&sb, d)
	return sb.String()
}

func renderNotesAndHelp(sb *strings.Builder, d Diagnostic) {
	for _, note := range d.Notes {
		fmt.Fprintf(sb, "  = note: %s\n", note)
	}
	if d.Help != "" {
		fmt.Fprintf(sb, "  = help: %s\n", d.Help)
	}
}

// RenderAll renders all diagnostics in a DiagBag.
func RenderAll(sm *SourceMap, bag *DiagBag) string {
	if bag == nil || len(bag.Items) == 0 {
		return ""
	}
	var sb strings.Builder
	for i, d := range bag.Items {
		if i > 0 {
			sb.WriteString("\n")
		}
		sb.WriteString(Render(sm, d))
	}
	return sb.String()
}
