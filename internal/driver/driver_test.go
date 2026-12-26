package driver

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func repoPath(rel string) string {
	return filepath.Join("..", "..", rel)
}

func TestCheckFileSM83(t *testing.T) {
	res, err := CheckFile(repoPath("examples/sm83/sm83.slc"))
	if err != nil {
		t.Fatalf("CheckFile(sm83.slc) failed: %v", err)
	}
	if res == nil || res.Program == nil {
		t.Fatalf("expected non-nil Result and Program")
	}
	if res.Diags.HasErrors() {
		t.Fatalf("expected 0 errors, got %d:\n%s", res.Diags.ErrorCount(), res.RenderDiagnostics())
	}
	if res.Program.Package != "sm83" {
		t.Errorf("Program.Package = %q, want %q", res.Program.Package, "sm83")
	}
}

func TestCheckFileViewOverlap(t *testing.T) {
	res, err := CheckFile(repoPath("tests/ui/e0302_view_overlap.slc"))
	if err == nil {
		t.Fatalf("expected CheckFile to fail with E0302")
	}
	if res == nil || res.Diags == nil || !res.Diags.HasErrors() {
		t.Fatalf("expected diagnostics on Result")
	}
	found := false
	for _, d := range res.Diags.Items {
		if d.Code == "E0302" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected E0302 diagnostic, got:\n%s", res.RenderDiagnostics())
	}
	if !strings.Contains(err.Error(), "E0302") {
		t.Errorf("expected error string to contain E0302, got: %v", err)
	}
}

func TestCheckFileMissingAndParseError(t *testing.T) {
	if _, err := CheckFile(filepath.Join(t.TempDir(), "missing.slc")); err == nil {
		t.Fatalf("expected error for missing file")
	}

	badPath := filepath.Join(t.TempDir(), "bad.slc")
	if err := os.WriteFile(badPath, []byte("not_a_package\n"), 0o644); err != nil {
		t.Fatalf("write bad.slc: %v", err)
	}
	res, err := CheckFile(badPath)
	if err == nil {
		t.Fatalf("expected parse error")
	}
	if res == nil || !res.Diags.HasErrors() || res.Diags.Items[0].Code != "E0101" {
		t.Fatalf("expected E0101 diagnostic, got: %+v", res)
	}
}

func TestRunFileThreaded(t *testing.T) {
	var stdout, stderr bytes.Buffer
	res, code, err := RunFile(repoPath("examples/interp/threaded.slc"), "-O2", &stdout, &stderr)
	if err != nil {
		t.Fatalf("RunFile(threaded.slc) failed: %v\nstderr:\n%s", err, stderr.String())
	}
	if res == nil || res.Diags.HasErrors() {
		t.Fatalf("expected no diagnostics")
	}
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr: %s)", code, stderr.String())
	}
	if got := strings.TrimSpace(stdout.String()); got != "25" {
		t.Fatalf("stdout = %q, want %q", got, "25")
	}
}

func TestRunFileNonZeroExit(t *testing.T) {
	srcPath := filepath.Join(t.TempDir(), "fail_assert.slc")
	src := `package failtest

pub fn main() {
    assert_eq(1, 2)
}
`
	if err := os.WriteFile(srcPath, []byte(src), 0o644); err != nil {
		t.Fatalf("write %s: %v", srcPath, err)
	}

	var stdout, stderr bytes.Buffer
	res, code, err := RunFile(srcPath, "-O0", &stdout, &stderr)
	if err != nil {
		t.Fatalf("unexpected RunFile error: %v", err)
	}
	if res == nil || res.Diags.HasErrors() {
		t.Fatalf("expected no compile diagnostics")
	}
	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
}

func TestBuildFileModesAndDefaults(t *testing.T) {
	tmp := t.TempDir()
	srcPath := filepath.Join(tmp, "hello.slc")
	src := `package hello

@export(c)
pub fn add_u32(a u32, b u32) u32 = a + b

pub fn main() {
    print_u64(42)
}
`
	if err := os.WriteFile(srcPath, []byte(src), 0o644); err != nil {
		t.Fatalf("write %s: %v", srcPath, err)
	}

	t.Chdir(tmp)

	// Default EmitC -> hello.c
	if _, err := BuildFile(srcPath, BuildOptions{EmitC: true}); err != nil {
		t.Fatalf("BuildFile EmitC failed: %v", err)
	}
	cData, err := os.ReadFile(filepath.Join(tmp, "hello.c"))
	if err != nil || !strings.Contains(string(cData), "add_u32") {
		t.Fatalf("expected generated hello.c containing add_u32 (err=%v)", err)
	}

	// Default Shared -> hello.so
	if _, err := BuildFile(srcPath, BuildOptions{Shared: true, OptLevel: "-O2"}); err != nil {
		t.Fatalf("BuildFile Shared failed: %v", err)
	}
	if info, err := os.Stat(filepath.Join(tmp, "hello.so")); err != nil || info.Size() == 0 {
		t.Fatalf("expected non-empty hello.so (err=%v)", err)
	}

	// Default EmitAsm -> hello.s
	if _, err := BuildFile(srcPath, BuildOptions{EmitAsm: true, OptLevel: "-O2"}); err != nil {
		t.Fatalf("BuildFile EmitAsm failed: %v", err)
	}
	if info, err := os.Stat(filepath.Join(tmp, "hello.s")); err != nil || info.Size() == 0 {
		t.Fatalf("expected non-empty hello.s (err=%v)", err)
	}

	// Default Executable -> hello
	if _, err := BuildFile(srcPath, BuildOptions{OptLevel: "-O0"}); err != nil {
		t.Fatalf("BuildFile executable failed: %v", err)
	}
	if info, err := os.Stat(filepath.Join(tmp, "hello")); err != nil || info.Size() == 0 {
		t.Fatalf("expected non-empty hello binary (err=%v)", err)
	}
}

func TestBindgenFlutter(t *testing.T) {
	outDir := t.TempDir()
	res, err := BindgenFlutter(repoPath("examples/sm83/sm83.slc"), outDir)
	if err != nil {
		t.Fatalf("BindgenFlutter(sm83.slc) failed: %v", err)
	}
	if res == nil || res.Diags.HasErrors() {
		t.Fatalf("expected no diagnostics")
	}

	expectedFiles := []string{
		filepath.Join(outDir, "sm83.h"),
		filepath.Join(outDir, "sm83_bindings.dart"),
		filepath.Join(outDir, "hook", "build.dart"),
	}
	for _, p := range expectedFiles {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("expected generated file %s: %v", p, err)
		}
		if len(data) == 0 {
			t.Errorf("expected non-empty file %s", p)
		}
		if !strings.Contains(string(data), "gb_step") && !strings.Contains(string(data), "sm83") {
			t.Errorf("unexpected content in %s", p)
		}
	}
}

func TestCheckFileMultiFileDir(t *testing.T) {
	res, err := CheckFile(repoPath("examples/mini_psp"))
	if err != nil {
		t.Fatalf("CheckFile(examples/mini_psp) failed: %v", err)
	}
	if res == nil || res.Program == nil {
		t.Fatalf("expected non-nil Result and Program")
	}
	if res.Diags.HasErrors() {
		t.Fatalf("expected 0 errors, got:\n%s", res.RenderDiagnostics())
	}
	if res.Program.Package != "minipsp" {
		t.Errorf("Program.Package = %q, want %q", res.Program.Package, "minipsp")
	}
	if len(res.ASTs) != 2 {
		t.Errorf("len(ASTs) = %d, want 2", len(res.ASTs))
	}
	if res.AST == nil || res.AST != res.ASTs[0] {
		t.Errorf("expected Result.AST to point to ASTs[0]")
	}
}

func TestCheckFileEmptyDir(t *testing.T) {
	emptyDir := t.TempDir()
	if _, err := CheckFile(emptyDir); err == nil {
		t.Fatalf("expected CheckFile on empty directory to fail")
	}
}

func TestBuildFileDirDefaultOutput(t *testing.T) {
	tmp := t.TempDir()
	pkgDir := filepath.Join(tmp, "my_pkg.v1")
	if err := os.MkdirAll(pkgDir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", pkgDir, err)
	}
	src := `package mypkg

pub fn main() {
    print_u64(7)
}
`
	if err := os.WriteFile(filepath.Join(pkgDir, "main.slc"), []byte(src), 0o644); err != nil {
		t.Fatalf("write main.slc: %v", err)
	}

	outDir := t.TempDir()
	t.Chdir(outDir)

	if _, err := BuildFile(pkgDir+string(filepath.Separator), BuildOptions{EmitC: true}); err != nil {
		t.Fatalf("BuildFile dir EmitC failed: %v", err)
	}
	if info, err := os.Stat(filepath.Join(outDir, "my_pkg.v1.c")); err != nil || info.Size() == 0 {
		t.Fatalf("expected default directory output my_pkg.v1.c (err=%v)", err)
	}
}

func TestRunFileWithArgsMiniLang(t *testing.T) {
	exprPath := filepath.Join(t.TempDir(), "expr.txt")
	if err := os.WriteFile(exprPath, []byte("x * 10 + 2"), 0o644); err != nil {
		t.Fatalf("write expr file: %v", err)
	}

	var stdout, stderr bytes.Buffer
	res, code, err := RunFileWithArgs(repoPath("examples/mini_lang"), "-O2", []string{exprPath}, &stdout, &stderr)
	if err != nil {
		t.Fatalf("RunFileWithArgs(examples/mini_lang) failed: %v\nstderr:\n%s", err, stderr.String())
	}
	if res == nil || res.Diags.HasErrors() {
		t.Fatalf("expected no diagnostics")
	}
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr: %s)", code, stderr.String())
	}
	out := stdout.String()
	if !strings.Contains(out, "62") || !strings.Contains(out, "MINI_LANG_OK") {
		t.Fatalf("unexpected stdout:\n%s", out)
	}
}

func TestRunDebugExamplesAndShared(t *testing.T) {
	cases := []struct {
		name string
		path string
		want string
	}{
		{"mini_psp", "examples/mini_psp", "MINI_PSP_OK"},
		{"mini_lang", "examples/mini_lang", "MINI_LANG_OK"},
		{"threaded", "examples/interp/threaded.slc", "25"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			res, code, err := RunFileWithOptions(repoPath(tc.path), RunOptions{
				Debug: true,
			}, &stdout, &stderr)
			if err != nil {
				t.Fatalf("RunFileWithOptions(%s, debug) failed: %v\nstderr:\n%s", tc.path, err, stderr.String())
			}
			if res == nil || res.Diags.HasErrors() {
				t.Fatalf("unexpected diagnostics for %s", tc.path)
			}
			if code != 0 {
				t.Fatalf("exit code = %d, want 0\nstderr:\n%s", code, stderr.String())
			}
			if !strings.Contains(stdout.String(), tc.want) {
				t.Fatalf("stdout missing %q:\n%s", tc.want, stdout.String())
			}
		})
	}

	soOut := filepath.Join(t.TempDir(), "libsm83_dbg.so")
	if _, err := BuildFile(repoPath("examples/sm83/sm83.slc"), BuildOptions{
		OutputPath: soOut,
		Shared:     true,
		Debug:      true,
	}); err != nil {
		t.Fatalf("BuildFile sm83 --debug --shared failed: %v", err)
	}
	if info, err := os.Stat(soOut); err != nil || info.Size() == 0 {
		t.Fatalf("expected non-empty debug shared library (err=%v)", err)
	}
}
