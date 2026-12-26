package format

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"silica/internal/span"
)

// Paths formats the given files, and every `.slc` file below the given directories, in place.
// It returns the files it changed. A file with syntax errors is reported to stderr and left
// unchanged; the remaining files are still formatted.
func Paths(paths []string, stderr io.Writer) (changed []string, err error) {
	files, err := collect(paths)
	if err != nil {
		return nil, err
	}
	failed := 0
	for _, path := range files {
		ok, err := formatFile(path, stderr)
		if err != nil {
			fmt.Fprintf(stderr, "%s: %v\n", path, err)
			failed++
		} else if ok {
			changed = append(changed, path)
		}
	}
	if failed > 0 {
		return changed, fmt.Errorf("%d file(s) not formatted", failed)
	}
	return changed, nil
}

func collect(paths []string) ([]string, error) {
	var files []string
	for _, root := range paths {
		info, err := os.Stat(root)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			files = append(files, root)
			continue
		}
		n := len(files)
		err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() && path != root && strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			if d.Type().IsRegular() && strings.HasSuffix(path, ".slc") {
				files = append(files, path)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		if len(files) == n {
			return nil, errors.New("no .slc files in " + root)
		}
	}
	return files, nil
}

func formatFile(path string, stderr io.Writer) (changed bool, err error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	sm := span.NewSourceMap()
	id := sm.AddFile(path, string(src))
	var diags span.DiagBag
	out, err := Source(id, string(src), &diags)
	if err != nil {
		fmt.Fprint(stderr, span.RenderAll(sm, &diags))
		return false, err
	}
	if out == string(src) {
		return false, nil
	}
	info, err := os.Stat(path)
	if err != nil {
		return false, err
	}
	return true, os.WriteFile(path, []byte(out), info.Mode().Perm())
}
