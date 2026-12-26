// Package stdlib embeds Silica standard library modules (currently `std.gpu`).
package stdlib

import _ "embed"

//go:embed gpu/gpu.slc
var gpuSLC string

// Lookup returns the namespace alias, internal symbol prefix, and embedded
// Silica source for a standard library import path such as "std.gpu".
func Lookup(importPath string) (alias, prefix, source string, ok bool) {
	switch importPath {
	case "std.gpu":
		return "gpu", "gpu__", gpuSLC, true
	default:
		return "", "", "", false
	}
}
