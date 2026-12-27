package tests

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	syntaxFullOut = "21 11 49 5 0 41 10 24 1 7 1231 123 66 7 2 4 6 5"
	syntaxCoreOut = "10 11 12 13 14 15 1 2 3 4 2 3 9 2 1 77 4 0 122 2 26 0"
)

func runSLC(t *testing.T, bin string, args ...string) string {
	t.Helper()
	cmd := exec.Command(bin, args...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s %v: %v\n%s", filepath.Base(bin), args, err, stderr.String())
	}
	return strings.Join(strings.Fields(string(out)), " ")
}

// optionalOut is the output of run/optional.slc.
const optionalOut = "4 none none 10 20 none 2 none 5 none 1 0 3 none 3 none 7 none 4 5 0 0 4 none other 12 2 104 green none 1 3 label 9 1 known"

// TestRunSyntax runs programs that use the current syntax. syntax_core.slc uses only what the
// self-hosted compiler implements, so both compilers must run it with the same result.
func TestRunSyntax(t *testing.T) {
	slc := buildSlc(t)
	full, core := filepath.Join("run", "syntax_full.slc"), filepath.Join("run", "syntax_core.slc")
	optional := filepath.Join("run", "optional.slc")
	for _, args := range [][]string{{"run", full}, {"run", "--debug", full}} {
		if got := runSLC(t, slc, args...); got != syntaxFullOut {
			t.Errorf("%v = %q, want %q", args, got, syntaxFullOut)
		}
	}
	if got := runSLC(t, slc, "run", optional); got != optionalOut {
		t.Errorf("optional.slc with slc printed:\n%s", got)
	}
	if got := runSLC(t, slc, "run", core); got != syntaxCoreOut {
		t.Errorf("stage 0 = %q, want %q", got, syntaxCoreOut)
	}
	slc1 := filepath.Join(t.TempDir(), "slc1")
	runSLC(t, slc, "build", filepath.Join("..", "self"), "-o", slc1)
	if got := runSLC(t, slc1, "run", optional); got != optionalOut {
		t.Errorf("optional.slc with slc1 printed:\n%s", got)
	}
	if got := runSLC(t, slc1, "run", core); got != syntaxCoreOut {
		t.Errorf("stage 1 = %q, want %q", got, syntaxCoreOut)
	}
}

// functionPointersOut is the output of run/function_pointers.slc.
const functionPointersOut = "3 5 42 24 9 12 2 11 4 4 8 6 hello 42 36 11 same"

// TestFunctionPointers builds calls through function pointers with each C compiler.
func TestFunctionPointers(t *testing.T) {
	slc := buildSlc(t)
	src := filepath.Join("run", "function_pointers.slc")
	checkArrays(t, slc, src)
	for _, opt := range []string{"-O2", "--debug"} {
		if got := runSLC(t, slc, "run", opt, src); got != functionPointersOut {
			t.Errorf("%s = %q, want %q", opt, got, functionPointersOut)
		}
	}
}

// TestBorrowingV06 runs the v0.6 borrowing extensions (NLL, split_at_mut/swap_at,
// endian reinterpret views, single-self borrow returns, partial move & refill,
// @linear resources, second-class closures, and thread.scope) in both -O2 and --debug.
func TestBorrowingV06(t *testing.T) {
	slc := buildSlc(t)
	for _, file := range []string{"borrowing_v06.slc", "thread_scope.slc", "v06_issues.slc"} {
		src := filepath.Join("run", file)
		for _, opt := range []string{"-O2", "--debug"} {
			t.Run(file+"/"+opt, func(t *testing.T) {
				runSLC(t, slc, "run", opt, src)
			})
		}
	}
}

// TestPackages builds a program of three packages that use the same names.
func TestPackages(t *testing.T) {
	slc := buildSlc(t)
	src := filepath.Join("run", "packages", "app")
	for _, opt := range []string{"-O2", "--debug"} {
		if got, want := runSLC(t, slc, "run", opt, src), "9 11 30 green 7 14 25 18 6 5 2 300 1 2 3 1 5 7"; got != want {
			t.Errorf("%s = %q, want %q", opt, got, want)
		}
	}
}

// TestCopy runs the explicit copies of plain data with both compilers, and checks the
// lengths and the bounds that are only known at run time.
func TestCopy(t *testing.T) {
	slc := buildSlc(t)
	slc1 := filepath.Join(t.TempDir(), "slc1")
	runSLC(t, slc, "build", filepath.Join("..", "self"), "-o", slc1)
	for _, bin := range []string{slc, slc1} {
		for _, opt := range []string{"-O2", "--debug"} {
			runSLC(t, bin, "run", opt, filepath.Join("run", "copy.slc"))
		}
		for name, body := range map[string]string{
			"copy_from":    "let b = a.clone\n    a[0..<n].copy_from(b[0..<4])",
			"bounds check": "a.copy_within(0, 6, n)",
			"E0201":        "let b [4]u32 = [0, 0, 0, 0]\n    a.copy_from(b)",
		} {
			src := filepath.Join(t.TempDir(), "fail.slc")
			text := "package main\n\npub fn main() {\n    var a [8]u32\n    let n = a[0].usize + 3\n    n.u64.assert_eq(3)\n    " + body + "\n}\n"
			if err := os.WriteFile(src, []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
			if out, err := exec.Command(bin, "run", src).CombinedOutput(); err == nil || !strings.Contains(string(out), name) {
				t.Errorf("%s: %q: want a %q failure, got:\n%s", filepath.Base(bin), body, name, out)
			}
		}
	}
}

// TestArrays runs arrays as arguments, results, elements, payloads, values of flow expressions and cascades,
// and owners of memory, and the order of evaluation, with both compilers. The debug mode has the sanitizers, and
// GCC accepts less C than Clang.
func TestArrays(t *testing.T) {
	slc := buildSlc(t)
	slc1 := filepath.Join(t.TempDir(), "slc1")
	runSLC(t, slc, "build", filepath.Join("..", "self"), "-o", slc1)
	for _, src := range []string{"arrays.slc", "array_values.slc", "cascade.slc", "evaluation_order.slc", "loop_exits.slc"} {
		for _, bin := range []string{slc, slc1} {
			checkArrays(t, bin, filepath.Join("run", src))
		}
	}
}

func checkArrays(t *testing.T, bin, src string) {
	for _, opt := range []string{"-O2", "--debug"} {
		runSLC(t, bin, "run", opt, src)
	}
	cFile := filepath.Join(t.TempDir(), "arrays.c")
	runSLC(t, bin, "build", "--emit-c", "--portable-c", src, "-o", cFile)
	if gcc, err := exec.LookPath("gcc"); err == nil {
		exe := filepath.Join(filepath.Dir(cFile), "arrays")
		if out, err := exec.Command(gcc, "-std=gnu11", cFile, "-lm", "-pthread", "-o", exe).CombinedOutput(); err != nil {
			t.Fatalf("%s: gcc: %v\n%s", filepath.Base(bin), err, out)
		}
		if out, err := exec.Command(exe).CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", filepath.Base(bin), err, out)
		}
	}
}

// TestTemporaryParts checks that both compilers reject a part or a slice of a temporary
// value that is gone, or that nothing drops, after the read.
func TestTemporaryParts(t *testing.T) {
	slc := buildSlc(t)
	slc1 := filepath.Join(t.TempDir(), "slc1")
	runSLC(t, slc, "build", filepath.Join("..", "self"), "-o", slc1)
	const decls = `package main

struct S {
    name String
    n u32
    a [2]String
}

fn arr() [2]String = ["x".to_string, "yz".to_string]
fn mk() S = S{name: "abc".to_string, n: 5, a: arr()}
fn plain() [3]u32 = [1, 2, 3]
fn tup() (String, u32) = ("abc".to_string, 4)
fn list() List[u32] = List[u32].new

pub fn main() {
    `
	for _, body := range []string{
		"arr()[1].len.u64.assert_eq(2)",
		"mk().name.len.u64.assert_eq(3)",
		"mk().n.u64.assert_eq(5)",
		"mk().a[1].len.u64.assert_eq(2)",
		"tup().1.u64.assert_eq(4)",
		"let s = plain()[0..<2]\n    s[1].u64.assert_eq(2)",
		"let s = list().as_slice\n    s.len.u64.assert_eq(0)",
	} {
		src := filepath.Join(t.TempDir(), "temp.slc")
		if err := os.WriteFile(src, []byte(decls+body+"\n}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		for _, bin := range []string{slc, slc1} {
			out, err := exec.Command(bin, "check", src).CombinedOutput()
			if err == nil || !strings.Contains(string(out), "temporary") {
				t.Errorf("%s: %q was accepted:\n%s", filepath.Base(bin), body, out)
			}
		}
	}
}

// TestSelfParserMakesProgress checks that a separator where a member is expected does not
// stall the parser of the self-hosted compiler.
func TestSelfParserMakesProgress(t *testing.T) {
	slc1 := filepath.Join(t.TempDir(), "slc1")
	runSLC(t, buildSlc(t), "build", filepath.Join("..", "self"), "-o", slc1)
	for _, body := range []string{
		"extern \"C\" {\n    fn a(), fn b()\n}",
		"interface I {\n    fn a(), fn b()\n}",
		"fn f() {\n    let s = S{; a: 1}\n}",
		"extern fn a(v i32) i32\nextern fn b(x u32, y u32) u32",
		"extern \"C\" fn a(x u32, y u32) u32",
	} {
		src := filepath.Join(t.TempDir(), "bad.slc")
		if err := os.WriteFile(src, []byte("package main\n"+body+"\npub fn main() {}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		out, err := exec.CommandContext(ctx, slc1, "check", src).CombinedOutput()
		if ctx.Err() != nil {
			t.Errorf("%q: the parser stalled", body)
		} else if err == nil || !strings.Contains(string(out), "error[") {
			t.Errorf("%q was accepted:\n%s", body, out)
		}
		cancel()
	}
}

// TestMainExitCode checks that the result of `main` is the exit code, also after drops.
func TestMainExitCode(t *testing.T) {
	slc := buildSlc(t)
	slc1 := filepath.Join(t.TempDir(), "slc1")
	runSLC(t, slc, "build", filepath.Join("..", "self"), "-o", slc1)
	cases := []struct {
		name, main string
		code       int
	}{
		{"value", "fn main() i32 { 3 }", 3},
		{"zero", "fn main() i32 { 0 }", 0},
		{"none", "fn main() { let _ = 3 }", 0},
		{"return", "fn main() i32 {\n    let s = String.from(\"x\")\n    if s.len == 1 { return 4 }\n    0\n}", 4},
		{"exit", "fn main() i32 { os.exit(5) }", 5},
	}
	for _, tc := range cases {
		src := filepath.Join(t.TempDir(), tc.name+".slc")
		if err := os.WriteFile(src, []byte("package main\n"+tc.main+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		for _, bin := range []string{slc, slc1} {
			cmd := exec.Command(bin, "run", src)
			out, _ := cmd.CombinedOutput()
			if got := cmd.ProcessState.ExitCode(); got != tc.code {
				t.Errorf("%s with %s: exit code %d, want %d\n%s", tc.name, filepath.Base(bin), got, tc.code, out)
			}
		}
	}
	for _, bad := range []string{"fn main() u32 { 3 }", "fn main(x i32) { let _ = x }"} {
		src := filepath.Join(t.TempDir(), "bad.slc")
		if err := os.WriteFile(src, []byte("package main\n"+bad+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		for _, bin := range []string{slc, slc1} {
			out, err := exec.Command(bin, "check", src).CombinedOutput()
			if err == nil || !strings.Contains(string(out), "E0201") {
				t.Errorf("%s: %q should be E0201, got:\n%s", filepath.Base(bin), bad, out)
			}
		}
	}
}

// TestRunThreads runs the programs of std.thread, which check their results themselves.
func TestRunThreads(t *testing.T) {
	slc := buildSlc(t)
	for _, src := range []string{"threads.slc", "thread_device.slc"} {
		checkArrays(t, slc, filepath.Join("run", src))
	}
	var stderr strings.Builder
	cmd := exec.Command(slc, "build", "--emit-c", "--target", "wasm32", filepath.Join("run", "threads.slc"), "-o", filepath.Join(t.TempDir(), "t.c"))
	cmd.Stderr = &stderr
	if err := cmd.Run(); err == nil || !strings.Contains(stderr.String(), "needs a target with threads") {
		t.Errorf("std.thread for wasm32: %v\n%s", err, stderr.String())
	}
}
