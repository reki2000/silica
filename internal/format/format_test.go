package format

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"silica/internal/span"
)

func format(t *testing.T, src string) string {
	t.Helper()
	sm := span.NewSourceMap()
	diags := &span.DiagBag{}
	out, err := Source(sm.AddFile("t.slc", src), src, diags)
	if err != nil {
		t.Fatalf("format failed:\n%s", span.RenderAll(sm, diags))
	}
	return out
}

func TestFormat(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"spacing", "package  a\nfn f( a u32,b u32 )u32{a+b*-1}\n",
			"package a\nfn f(a u32, b u32) u32 { a + b * -1 }\n"},
		{"indent", "package a\nfn f() {\nif x {\n  g()\n      }\n}\n",
			"package a\nfn f() {\n    if x {\n        g()\n    }\n}\n"},
		{"arms align with if", "package a\nfn f() {\n  if x {\n    case 1: g()\n    else: h()\n  }\n}\n",
			"package a\nfn f() {\n    if x {\n    case 1: g()\n    else: h()\n    }\n}\n"},
		{"comments", "package a\n// top\nfn f() { // open\n// in\nlet x = 1 // one\nlet yy = 22   // two\n}\n",
			"package a\n// top\nfn f() { // open\n    // in\n    let x = 1   // one\n    let yy = 22 // two\n}\n"},
		{"blank lines", "package a\n\n\n\nfn f() {\n\n\n    g()\n\n}\n\n\n",
			"package a\n\nfn f() {\n    g()\n}\n"},
		{"trailing semicolon", "package a\nfn f() {\n    let x = 1;\n    g();\n    { h(); }\n}\n",
			"package a\nfn f() {\n    let x = 1\n    g()\n    { h(); }\n}\n"},
		{"continuation", "package a\nfn f() {\n    let x = a\n    + b\n}\n",
			"package a\nfn f() {\n    let x = a\n        + b\n}\n"},
		{"switch and default", "package a\nfn f() {\n    switch x {\n    case 1: g()\n    default: h()\n    }\n}\n",
			"package a\nfn f() {\n    if x {\n    case 1: g()\n    else: h()\n    }\n}\n"},
		{"while", "package a\nfn f() {\n    while true { g() }\n    while x { g() }\n}\n",
			"package a\nfn f() {\n    for { g() }\n    for x { g() }\n}\n"},
		{"optional", "package a\nfn f(a ?u32, b []?u32, c List[?u32]) ?u32 { none }\n",
			"package a\nfn f(a u32 | None, b [](u32 | None), c List[u32 | None]) u32 | None { none }\n"},
		{"slice", "package a\nfn f() { g(x[1:2], x[:2], x[1:], x[:]) }\n",
			"package a\nfn f() { g(x[1..<2], x[..<2], x[1..<], x[..<]) }\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := format(t, tc.in)
			if got != tc.want {
				t.Fatalf("got:\n%s\nwant:\n%s", got, tc.want)
			}
			if again := format(t, got); again != got {
				t.Fatalf("not idempotent:\n%s", again)
			}
		})
	}
}

// Every Silica file in the repository is kept formatted.
func TestRepositoryIsFormatted(t *testing.T) {
	root := filepath.Join("..", "..")
	n := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && path != root && strings.HasPrefix(d.Name(), ".") {
			return filepath.SkipDir
		}
		if !strings.HasSuffix(path, ".slc") {
			return nil
		}
		n++
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if format(t, string(src)) != string(src) {
			t.Errorf("%s is not formatted; run `slc fmt %s`", path, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if n == 0 {
		t.Fatal("found no .slc files")
	}
}

func TestPaths(t *testing.T) {
	dir := t.TempDir()
	write := func(name, src string) string {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	const clean, dirty, broken = "package a\n", "package   a\n", "package a\nfn f( {   }\n"
	write("clean.slc", clean)
	bad := write("sub/dirty.slc", dirty)
	brk := write("broken.slc", broken)
	hidden := write(".hidden/dirty.slc", dirty)
	other := write("notes.txt", dirty)

	var stderr strings.Builder
	changed, err := Paths([]string{dir}, &stderr)
	if err == nil || !strings.Contains(stderr.String(), "E0101") {
		t.Errorf("broken file not reported: err=%v stderr=%q", err, stderr.String())
	}
	if len(changed) != 1 || changed[0] != bad {
		t.Errorf("changed = %v, want [%s]", changed, bad)
	}
	for path, want := range map[string]string{bad: clean, brk: broken, hidden: dirty, other: dirty} {
		if got, _ := os.ReadFile(path); string(got) != want {
			t.Errorf("%s = %q, want %q", path, got, want)
		}
	}
}
