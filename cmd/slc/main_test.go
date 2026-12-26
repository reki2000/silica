package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestParseArgsBuildFlexibleOrder(t *testing.T) {
	spec := flagSpec{
		allowOutput:  true,
		allowShared:  true,
		allowEmitC:   true,
		allowEmitAsm: true,
		allowOpt:     true,
	}

	pf, err := parseArgs("build", []string{"--shared", "-O2", "foo.slc", "-o", "out.so"}, spec)
	if err != nil {
		t.Fatalf("parseArgs failed: %v", err)
	}
	if !pf.shared || pf.optLevel != "-O2" || pf.file != "foo.slc" || pf.outputPath != "out.so" {
		t.Fatalf("unexpected parsedFlags: %+v", pf)
	}

	pf2, err := parseArgs("build", []string{"foo.slc", "--emit-asm", "-o=out.s", "-O0"}, spec)
	if err != nil {
		t.Fatalf("parseArgs failed: %v", err)
	}
	if !pf2.emitAsm || pf2.optLevel != "-O0" || pf2.file != "foo.slc" || pf2.outputPath != "out.s" {
		t.Fatalf("unexpected parsedFlags: %+v", pf2)
	}
}

func TestParseArgsBindgenOrder(t *testing.T) {
	spec := flagSpec{
		allowOutput:  true,
		allowFlutter: true,
	}
	pf, err := parseArgs("bindgen", []string{"-o", "outdir", "sm83.slc", "--flutter"}, spec)
	if err != nil {
		t.Fatalf("parseArgs failed: %v", err)
	}
	if !pf.flutter || pf.file != "sm83.slc" || pf.outputPath != "outdir" {
		t.Fatalf("unexpected parsedFlags: %+v", pf)
	}
}

func TestRunCLISubcommands(t *testing.T) {
	if code := runCLI(nil); code != 1 {
		t.Errorf("runCLI(nil) = %d, want 1", code)
	}
	if code := runCLI([]string{"unknown"}); code != 1 {
		t.Errorf("runCLI(unknown) = %d, want 1", code)
	}
	if code := runCLI([]string{"--help"}); code != 0 {
		t.Errorf("runCLI(--help) = %d, want 0", code)
	}

	sm83 := filepath.Join("..", "..", "examples", "sm83", "sm83.slc")
	if code := runCLI([]string{"check", sm83}); code != 0 {
		t.Errorf("runCLI(check sm83) = %d, want 0", code)
	}

	bad := filepath.Join("..", "..", "tests", "ui", "e0302_view_overlap.slc")
	if code := runCLI([]string{"check", bad}); code != 1 {
		t.Errorf("runCLI(check e0302) = %d, want 1", code)
	}

	outC := filepath.Join(t.TempDir(), "sm83.c")
	if code := runCLI([]string{"build", "--emit-c", sm83, "-o", outC}); code != 0 {
		t.Errorf("runCLI(build --emit-c) = %d, want 0", code)
	}

	outDir := filepath.Join(t.TempDir(), "flutter_out")
	if code := runCLI([]string{"bindgen", "-o", outDir, sm83, "--flutter"}); code != 0 {
		t.Errorf("runCLI(bindgen) = %d, want 0", code)
	}

	// Missing --flutter should fail cleanly
	if code := runCLI([]string{"bindgen", sm83, "-o", outDir}); code != 1 {
		t.Errorf("runCLI(bindgen without --flutter) = %d, want 1", code)
	}

	// Unknown flag should fail
	if _, err := parseArgs("check", []string{"--bogus", sm83}, flagSpec{}); err == nil || !strings.Contains(err.Error(), "unknown flag") {
		t.Errorf("expected unknown flag error, got: %v", err)
	}

	// Check multi-file directory package
	miniPSP := filepath.Join("..", "..", "examples", "mini_psp")
	if code := runCLI([]string{"check", miniPSP}); code != 0 {
		t.Errorf("runCLI(check mini_psp) = %d, want 0", code)
	}
}

func TestParseArgsDebugTargetAndCPU(t *testing.T) {
	buildSpec := flagSpec{
		allowOutput:    true,
		allowShared:    true,
		allowEmitC:     true,
		allowEmitAsm:   true,
		allowPortableC: true,
		allowDebug:     true,
		allowOpt:       true,
		allowTarget:    true,
		allowTargetCPU: true,
	}
	pf, err := parseArgs("build", []string{"--debug", "--target", "wasm32", "--target-cpu", "native", "foo.slc"}, buildSpec)
	if err != nil {
		t.Fatalf("parseArgs failed: %v", err)
	}
	if !pf.debug || pf.target != "wasm32" || pf.targetCPU != "native" || pf.file != "foo.slc" {
		t.Fatalf("unexpected parsedFlags: %+v", pf)
	}

	pf2, err := parseArgs("build", []string{"--target=wasm32-wasi", "--target-cpu=x86-64-v2", "foo.slc"}, buildSpec)
	if err != nil {
		t.Fatalf("parseArgs(=) failed: %v", err)
	}
	if pf2.target != "wasm32-wasi" || pf2.targetCPU != "x86-64-v2" {
		t.Fatalf("unexpected parsedFlags: %+v", pf2)
	}

	if _, err := parseArgs("build", []string{"--target", "sparc64", "foo.slc"}, buildSpec); err == nil {
		t.Fatalf("expected invalid --target to fail")
	}
	if _, err := parseArgs("build", []string{"--target-cpu=", "foo.slc"}, buildSpec); err == nil {
		t.Fatalf("expected empty --target-cpu= to fail")
	}

	runSpec := flagSpec{allowDebug: true, allowOpt: true, allowTargetCPU: true}
	pfr, err := parseArgs("run", []string{"--debug", "--target-cpu=x86-64-v2", "foo.slc"}, runSpec)
	if err != nil {
		t.Fatalf("parseArgs(run) failed: %v", err)
	}
	if !pfr.debug || pfr.targetCPU != "x86-64-v2" {
		t.Fatalf("unexpected run parsedFlags: %+v", pfr)
	}
}

func TestSplitRunArgsAndForwarding(t *testing.T) {
	cli, run := splitRunArgs([]string{"-O2", "examples/mini_lang", "--", "-v", "--help", "--", "arg2"})
	wantCLI := []string{"-O2", "examples/mini_lang"}
	wantRun := []string{"-v", "--help", "--", "arg2"}
	if !reflect.DeepEqual(cli, wantCLI) {
		t.Fatalf("cliArgs = %v, want %v", cli, wantCLI)
	}
	if !reflect.DeepEqual(run, wantRun) {
		t.Fatalf("runArgs = %v, want %v", run, wantRun)
	}

	pf, err := parseArgs("run", cli, flagSpec{allowOpt: true})
	if err != nil {
		t.Fatalf("parseArgs(run) failed: %v", err)
	}
	if pf.optLevel != "-O2" || pf.file != "examples/mini_lang" {
		t.Fatalf("unexpected parsedFlags: %+v", pf)
	}

	// Verify cmdRun forwards dash-prefixed args verbatim after '--'
	srcPath := filepath.Join(t.TempDir(), "echo_args.slc")
	src := `package echoargs

pub fn main() {
    assert_eq(os.argc.u64, 3)
    assert_true(os.argv(1) == "--custom-flag")
    assert_true(os.argv(2) == "-O0")
    os.println("ARGS_FORWARD_OK")
}
`
	if err := os.WriteFile(srcPath, []byte(src), 0o644); err != nil {
		t.Fatalf("write %s: %v", srcPath, err)
	}

	out := captureStdout(t, func() {
		code := runCLI([]string{"run", srcPath, "-O0", "--", "--custom-flag", "-O0"})
		if code != 0 {
			t.Fatalf("runCLI(run with --) = %d, want 0", code)
		}
	})
	if !strings.Contains(out, "ARGS_FORWARD_OK") {
		t.Fatalf("expected ARGS_FORWARD_OK in stdout, got:\n%s", out)
	}
}

func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	oldStdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	os.Stdout = w
	defer func() {
		os.Stdout = oldStdout
	}()

	var buf bytes.Buffer
	done := make(chan struct{})
	go func() {
		_, _ = io.Copy(&buf, r)
		close(done)
	}()

	fn()
	_ = w.Close()
	<-done
	_ = r.Close()
	return buf.String()
}

func TestFmtCommand(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.slc")
	if err := os.WriteFile(path, []byte("package a\nfn f(a ?u32) { while true {} }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if code := runCLI([]string{"fmt", path}); code != 0 {
			t.Fatalf("exit code %d", code)
		}
		got, _ := os.ReadFile(path)
		if want := "package a\nfn f(a u32 | None) { for {} }\n"; string(got) != want {
			t.Fatalf("run %d: got %q, want %q", i, got, want)
		}
	}
	for _, args := range [][]string{{"fmt"}, {"fmt", "--check", path}, {"fmt", path + ".missing"}} {
		if code := runCLI(args); code == 0 {
			t.Errorf("%v succeeded", args)
		}
	}
}
