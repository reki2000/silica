package driver

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestImportErrors checks what a package can see of the others.
func TestImportErrors(t *testing.T) {
	const lib = "package lib\nconst HID u32 = 1\npub const N u32 = 2\nfn hid() u32 = 1\npub struct S { a u32 }\n"
	for _, tc := range []struct {
		name, want string
		files      map[string]string
	}{
		{"missing", "cannot find the package `x.y`", map[string]string{"main/m.slc": "package main\nimport x.y\n"}},
		{"private constant", "`HID` of package `lib` is not `pub`", map[string]string{"main/m.slc": "package main\nimport lib\nfn f() u32 = lib.HID\n"}},
		{"private function", "`hid` of package `lib` is not `pub`", map[string]string{"main/m.slc": "package main\nimport lib\nfn f() u32 = lib.hid()\n"}},
		{"unknown name", "package `lib` has no `X`", map[string]string{"main/m.slc": "package main\nimport lib\nfn f(x lib.X) {}\n"}},
		{"names in messages", "expected `lib.S`, got `S`", map[string]string{"main/m.slc": "package main\nimport lib\nstruct S { a u32 }\nfn f(s lib.S) {}\nfn g(s S) { f(s) }\n"}},
		{"import of another file", "unknown type `lib.S`", map[string]string{"main/m.slc": "package main\nimport lib\n", "main/n.slc": "package main\nfn f(s lib.S) {}\n"}},
		{"circle", "`a` imports itself", map[string]string{"main/m.slc": "package main\nimport a\n", "a/a.slc": "package a\nimport b\n", "b/b.slc": "package b\nimport a\n"}},
		{"import of the program", "`main` is the one that is compiled", map[string]string{"main/m.slc": "package main\nimport a\n", "a/a.slc": "package a\nimport main\n"}},
		{"same last name", "`lib` and `x.lib` have the same name", map[string]string{"main/m.slc": "package main\nimport lib\nimport x.lib\n", "x/lib/l.slc": "package lib\n"}},
		{"name of the program", "undefined name `f`; another package declares it", map[string]string{"main/m.slc": "package main\nimport a\nfn f() u32 = 1\n", "a/a.slc": "package a\nfn g() u32 = f()\n"}},
		{"function of the program as a method", "has no field or 0-arg method `f`", map[string]string{"main/m.slc": "package main\nimport a\nfn f(n u32) u32 = n\n", "a/a.slc": "package a\nfn g(n u32) u32 = n.f\n"}},
		{"local double underscore not rewritten", "undefined identifier `lib__missing`", map[string]string{"main/m.slc": "package main\nimport lib\nfn f() u32 = lib__missing\n"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			tc.files["lib/lib.slc"] = lib
			for name, src := range tc.files {
				path := filepath.Join(dir, name)
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			_, err := CheckFile(filepath.Join(dir, "main"))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("want %q, got %v", tc.want, err)
			}
		})
	}
}

// TestPackagePrefixNoCollision verifies that local names containing `alias__` do not collide
// with imported package declarations.
func TestPackagePrefixNoCollision(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"a/a.slc":      "package a\npub fn foo() u32 = 1\n",
		"main/app.slc": "package main\nimport a\nfn a__foo() u32 = 2\nfn main() { (a.foo() * 10 + a__foo()).u64.assert_eq(12) }\n",
	}
	for name, src := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := CheckFile(filepath.Join(dir, "main")); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}
