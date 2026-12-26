// Package self gives Stage 0 the version that the Stage 1 sources define.
package self

import (
	_ "embed"
	"regexp"
)

//go:embed version.slc
var versionSrc string

// Version is the version of Silica, such as "v1.2.3", read from version.slc.
var Version = parseVersion(versionSrc)

func parseVersion(src string) string {
	m := regexp.MustCompile(`(?m)^pub fn slc_version\(\) Str = "(v\d+\.\d+\.\d+)"$`).FindStringSubmatch(src)
	if m == nil {
		panic("self/version.slc: no version found")
	}
	return m[1]
}
