package hir

import (
	"strings"
	"testing"
)

const syntaxPrelude = `package a
enum C { A, B(u32) }
error E1 { Bad }
const LIM u32 = 3
const BIG u32 = 300
struct S { n u32, l List[u32] }
impl S {
    fn get(self) u32 = self.n
    fn inc(mut self) { self.n += 1 }
    fn take(move self) u32 = self.n
}
struct Arr[N usize] { d [N]u8 }
impl Arr[N] { fn cap(self) usize = N }
fn zero() u32 = 0
fn id[T](x T) T = x
fn size[N usize]() usize = N
fn load() u32 | E1 = 1
fn maybe() u32 | None = 1
`

// Each function is checked on its own after syntaxPrelude; want is "" or part of a diagnostic.
func TestCurrentSyntaxRules(t *testing.T) {
	cases := []struct{ name, src, code, want string }{
		{"discard value", "fn f(a u32) { a + 1; }", "E0412", "no effect"},
		{"discard literal", "fn f() { 1; }", "E0412", ""},
		{"discard field", "fn f(s S) { s.n; }", "E0412", ""},
		{"line starting with minus", "fn f(a u32) u32 {\n let x = a\n - 3\n x }", "E0412", "starting with `-`"},
		{"discard error", "fn f() { load(); }", "E0412", ""},
		{"discard error on purpose", "fn f() { let _ = load() }", "", ""},
		{"discard error by propagating", "fn f() u32 | E1 { load()?\n 1 }", "", ""},
		{"discard option", "fn f() { maybe(); }", "", ""},
		{"continue with plus", "fn f(a u32) u32 {\n let x = a\n + 3\n x }", "", ""},

		{"read method without parens", "fn f(s S) u32 = s.get", "", ""},
		{"mut method without parens", "fn f(mut s S) { s.inc }", "E0201", "()"},
		{"pop without parens", "fn f(mut s S) { let _ = s.l.pop }", "E0201", "()"},
		{"free function without parens", "fn f() u32 = zero", "E0201", "()"},

		{"cascade statement", "fn f(mut s S) { s..inc()..n = 2 }", "", ""},
		{"cascade on lvalue in expression", "fn f(mut s S) { let x = s..inc() }", "E0201", ""},
		{"cascade on new value", "fn f() { let x = S{n: 1, l: List[u32].new}..inc() }", "", ""},

		{"case constant", "fn f(x u32) u32 = if x { case LIM: 1\n case 4..<9: 2\n else: 3 }", "", ""},
		{"case char", "fn f(x u8) u32 = if x { case 'a'..='z': 1\n else: 3 }", "", ""},
		{"case empty range", "fn f(x u32) u32 = if x { case 4..<4: 1\n else: 3 }", "E0", ""},
		{"case constant out of range", "fn f(x u8) u32 = if x { case BIG: 1\n else: 3 }", "E0", ""},
		{"case unknown name", "fn f(x u32) u32 = if x { case NOPE: 1\n else: 3 }", "E0201", ""},

		{"shorthand", "fn f(c C) C = if c { case .A: .B(1)\n case .B(n): .A }", "", ""},
		{"shorthand compare", "fn f(c C) bool = c == .A", "", ""},
		{"shorthand without type", "fn f() { let x = .A }", "E0201", "`.A`"},
		{"shorthand unknown", "fn f() C = .Z", "E0201", "Z"},

		{"explicit type argument", "fn f() u64 = id[u64](1)", "", ""},
		{"too many type arguments", "fn f() u64 = id[u64, u32](1)", "E0201", ""},
		{"constant argument", "fn f() usize = size[4]()", "", ""},
		{"constant argument from const expression", "fn f() usize = size[4 * 2]()", "", ""},
		{"negative constant argument", "fn f() usize = size[-1]()", "E0201", "does not fit"},
		{"runtime constant argument", "fn f(n usize) usize = size[n]()", "E0201", ""},
		{"constant generic struct", "fn f(a Arr[4]) usize = a.cap", "", ""},
		{"index with upper-case name", "fn f(T [4]u32, I usize) u64 = T[I].u64", "", ""},

		{"is not", "fn f() u32 { let x = load()\n if x is not E1 { return x }\n 0 }", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, diags := checkSource(t, "t.slc", syntaxPrelude+tc.src+"\n")
			var all strings.Builder
			hit := false
			for _, d := range diags.Items {
				all.WriteString(d.Code + ": " + d.Message + "\n")
				hit = hit || strings.HasPrefix(d.Code, tc.code) && strings.Contains(d.Message, tc.want)
			}
			if tc.code == "" && len(diags.Items) > 0 || tc.code != "" && !hit {
				t.Errorf("want %q %q, got:\n%s", tc.code, tc.want, all.String())
			}
		})
	}
}
