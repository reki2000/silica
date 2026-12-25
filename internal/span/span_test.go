package span

import (
	"strings"
	"testing"
)

func TestSourceMapAndLineCol(t *testing.T) {
	sm := NewSourceMap()
	src1 := "line1\nline2\r\nline3"
	id1 := sm.AddFile("test1.slc", src1)

	if sm.FileName(id1) != "test1.slc" {
		t.Errorf("expected filename test1.slc, got %s", sm.FileName(id1))
	}
	if sm.FileSource(id1) != src1 {
		t.Errorf("expected source %q, got %q", src1, sm.FileSource(id1))
	}

	// Test LineCol
	// "line1\n" ends at offset 6. "line2\r\n" ends at offset 13.
	tests := []struct {
		offset     uint32
		wantLine   int
		wantCol    int
		wantText   string
	}{
		{0, 1, 1, "line1"},
		{4, 1, 5, "line1"},
		{5, 1, 6, "line1"}, // newline char itself or start of line 2
		{6, 2, 1, "line2"},
		{12, 2, 7, "line2"},
		{13, 3, 1, "line3"},
		{100, 3, 6, "line3"}, // out of range clamped
	}

	for _, tc := range tests {
		l, c := sm.LineCol(id1, tc.offset)
		if l != tc.wantLine || c != tc.wantCol {
			t.Errorf("LineCol(offset %d): got (%d, %d), want (%d, %d)", tc.offset, l, c, tc.wantLine, tc.wantCol)
		}
	}

	for line := 1; line <= 3; line++ {
		gotText := sm.LineText(id1, line)
		var wantText string
		switch line {
		case 1:
			wantText = "line1"
		case 2:
			wantText = "line2"
		case 3:
			wantText = "line3"
		}
		if gotText != wantText {
			t.Errorf("LineText(line %d): got %q, want %q", line, gotText, wantText)
		}
	}
}

func TestRenderDiagnostic(t *testing.T) {
	sm := NewSourceMap()
	src := "let x = 10;\nlet y = x + a;"
	id := sm.AddFile("main.slc", src)

	d := Diagnostic{
		Code:     "E0201",
		Severity: SeverityError,
		Message:  "undeclared identifier `a`",
		Labels: []Label{
			{
				Span:    Span{File: id, Start: 20, End: 21},
				Message: "not found in this scope",
				Primary: true,
			},
		},
		Notes: []string{"variable `a` must be declared before use"},
		Help:  "did you mean `x`?",
	}

	rendered := Render(sm, d)
	if !strings.Contains(rendered, "error[E0201]: undeclared identifier `a`") {
		t.Errorf("rendered missing header: \n%s", rendered)
	}
	if !strings.Contains(rendered, "--> main.slc:2:9") {
		t.Errorf("rendered missing file location: \n%s", rendered)
	}
	if !strings.Contains(rendered, "^") {
		t.Errorf("rendered missing caret: \n%s", rendered)
	}
	if !strings.Contains(rendered, "= note: variable `a` must be declared before use") {
		t.Errorf("rendered missing note: \n%s", rendered)
	}
	if !strings.Contains(rendered, "= help: did you mean `x`?") {
		t.Errorf("rendered missing help: \n%s", rendered)
	}
}

func TestRenderAllAndEdgeCases(t *testing.T) {
	sm := NewSourceMap()
	id := sm.AddFile("empty.slc", "")

	bag := &DiagBag{}
	bag.Add(Diagnostic{
		Code:     "E0301",
		Severity: SeverityWarning,
		Message:  "warning message",
		Labels: []Label{
			{Span: Span{File: id, Start: 0, End: 0}, Primary: true, Message: "here"},
		},
	})

	out := RenderAll(sm, bag)
	if !strings.Contains(out, "warning[E0301]: warning message") {
		t.Errorf("RenderAll failed: \n%s", out)
	}

	// Test nil bag / nil sm / empty labels
	if RenderAll(nil, nil) != "" {
		t.Errorf("expected empty string for nil bag")
	}

	dNoLabels := Diagnostic{
		Severity: SeverityNote,
		Message:  "just a note",
		Notes:    []string{"some note"},
	}
	r2 := Render(nil, dNoLabels)
	if !strings.Contains(r2, "note: just a note") {
		t.Errorf("Render without sm/labels failed: \n%s", r2)
	}
}
