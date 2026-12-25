package span

import (
	"sort"
	"strings"
)

// FileInfo stores precomputed line start offsets for a source file.
type FileInfo struct {
	Name       string
	Source     string
	LineStarts []uint32 // Byte offsets of the start of each line (0-indexed)
}

// SourceMap manages registered source files and provides line/column and text lookup.
type SourceMap struct {
	files []FileInfo
}

// NewSourceMap creates a new empty SourceMap.
func NewSourceMap() *SourceMap {
	return &SourceMap{
		files: make([]FileInfo, 0),
	}
}

// AddFile registers a new source file on the SourceMap.
// FileID starts at 1 (0 is reserved for invalid/unknown files).
func (sm *SourceMap) AddFile(name, src string) FileID {
	var starts []uint32
	starts = append(starts, 0)
	for i := 0; i < len(src); i++ {
		if src[i] == '\n' {
			starts = append(starts, uint32(i+1))
		}
	}
	sm.files = append(sm.files, FileInfo{
		Name:       name,
		Source:     src,
		LineStarts: starts,
	})
	return FileID(len(sm.files))
}

// FileName returns the name of the file registered with the given FileID.
func (sm *SourceMap) FileName(id FileID) string {
	idx := int(id) - 1
	if idx < 0 || idx >= len(sm.files) {
		return "<unknown>"
	}
	return sm.files[idx].Name
}

// FileSource returns the source string of the file registered with the given FileID.
func (sm *SourceMap) FileSource(id FileID) string {
	idx := int(id) - 1
	if idx < 0 || idx >= len(sm.files) {
		return ""
	}
	return sm.files[idx].Source
}

// LineCol computes 1-indexed (line, col) for a byte offset in the given file.
// Clamps safely out-of-range offsets.
func (sm *SourceMap) LineCol(id FileID, offset uint32) (line, col int) {
	idx := int(id) - 1
	if idx < 0 || idx >= len(sm.files) {
		return 1, 1
	}
	f := sm.files[idx]
	if len(f.Source) == 0 {
		return 1, 1
	}
	if offset > uint32(len(f.Source)) {
		offset = uint32(len(f.Source))
	}

	// Binary search for the line
	starts := f.LineStarts
	l := sort.Search(len(starts), func(i int) bool {
		return starts[i] > offset
	}) - 1

	if l < 0 {
		l = 0
	}
	line = l + 1
	lineStart := starts[l]

	col = 1
	if offset > lineStart && int(lineStart) < len(f.Source) && int(offset) <= len(f.Source) {
		sub := f.Source[lineStart:offset]
		col += len([]rune(sub))
	}
	return line, col
}

// LineText returns the 1-indexed line text without trailing \r\n or \n.
func (sm *SourceMap) LineText(id FileID, line int) string {
	idx := int(id) - 1
	if idx < 0 || idx >= len(sm.files) {
		return ""
	}
	f := sm.files[idx]
	if line < 1 || line > len(f.LineStarts) {
		return ""
	}

	start := f.LineStarts[line-1]
	var end uint32
	if line < len(f.LineStarts) {
		end = f.LineStarts[line]
	} else {
		end = uint32(len(f.Source))
	}

	text := f.Source[start:end]
	text = strings.TrimSuffix(text, "\n")
	text = strings.TrimSuffix(text, "\r")
	return text
}
