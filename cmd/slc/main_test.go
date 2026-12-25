package main

import (
	"path/filepath"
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
}
