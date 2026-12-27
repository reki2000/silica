// Package stdlib embeds Silica standard library modules (`std.gpu` and `std.thread`).
package stdlib

import _ "embed"

//go:embed gpu/gpu.slc
var gpuSLC string

//go:embed thread/thread.slc
var threadSLC string

// Lookup returns the namespace alias, internal symbol prefix, and embedded
// Silica source for a standard library import path such as "std.gpu".
func Lookup(importPath string) (alias, prefix, source string, ok bool) {
	switch importPath {
	case "std.gpu":
		return "gpu", "gpu__", gpuSLC, true
	case "std.thread":
		return "thread", "thread__", threadSLC, true
	default:
		return "", "", "", false
	}
}
