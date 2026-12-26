package span

// FileID uniquely identifies a source file in a SourceMap.
type FileID uint32

// Span represents a half-open byte range [Start, End) in a source file.
type Span struct {
	File  FileID
	Start uint32
	End   uint32
}

// Severity classifies a compiler diagnostic.
type Severity uint8

const (
	SeverityError Severity = iota
	SeverityWarning
	SeverityNote
)

// String returns the lowercase label for a severity level.
func (s Severity) String() string {
	switch s {
	case SeverityError:
		return "error"
	case SeverityWarning:
		return "warning"
	case SeverityNote:
		return "note"
	default:
		return "error"
	}
}

// Label attaches a message to a source span inside a Diagnostic.
type Label struct {
	Span    Span
	Message string
	Primary bool
}

// Diagnostic represents a structured compiler error, warning, or note.
type Diagnostic struct {
	Code     string
	Severity Severity
	Message  string
	Labels   []Label
	Notes    []string
	Help     string
}

// DiagBag accumulates diagnostics across compilation phases.
type DiagBag struct {
	Items []Diagnostic
}

// Add appends a diagnostic to the bag.
func (b *DiagBag) Add(d Diagnostic) {
	b.Items = append(b.Items, d)
}

// HasErrors reports whether at least one error diagnostic was recorded.
func (b *DiagBag) HasErrors() bool {
	for _, d := range b.Items {
		if d.Severity == SeverityError {
			return true
		}
	}
	return false
}

// ErrorCount returns the total number of error diagnostics in the bag.
func (b *DiagBag) ErrorCount() int {
	n := 0
	for _, d := range b.Items {
		if d.Severity == SeverityError {
			n++
		}
	}
	return n
}

// Errorf is a convenience helper to add a single-span error diagnostic.
func (b *DiagBag) Errorf(code string, sp Span, msg string) {
	b.Add(Diagnostic{
		Code:     code,
		Severity: SeverityError,
		Message:  msg,
		Labels:   []Label{{Span: sp, Primary: true}},
	})
}

// Warnf is a convenience helper to add a single-span warning diagnostic.
func (b *DiagBag) Warnf(code string, sp Span, msg string) {
	b.Add(Diagnostic{
		Code:     code,
		Severity: SeverityWarning,
		Message:  msg,
		Labels:   []Label{{Span: sp, Primary: true}},
	})
}
