package tests

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func countSLCs(t *testing.T, dir string) int {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("failed to read dir %s: %v", dir, err)
	}
	n := 0
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".slc") {
			n++
		}
	}
	return n
}

func buildSlc(t *testing.T) string {
	t.Helper()
	tmpDir := t.TempDir()
	slcBin := filepath.Join(tmpDir, "slc")
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("failed to get cwd: %v", err)
	}
	// cwd is silica/tests; build from module root
	cmd := exec.Command("go", "build", "-o", slcBin, "./cmd/slc")
	cmd.Dir = filepath.Join(cwd, "..")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("failed to build slc: %v\nOutput:\n%s", err, string(out))
	}
	return slcBin
}

func TestUIFixtures(t *testing.T) {
	slcBin := buildSlc(t)
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("failed to get cwd: %v", err)
	}
	uiDir := filepath.Join(cwd, "..", "tests", "ui")
	entries, err := os.ReadDir(uiDir)
	if err != nil {
		if os.IsNotExist(err) {
			t.Skip("tests/ui directory does not exist yet")
		}
		t.Fatalf("failed to read ui dir: %v", err)
	}

	expectedCodes := map[string]bool{
		"E0301": true, "E0302": true, "E0305": true, "E0306": true,
		"E0308": true, "E0401": true, "E0409": true, "E0410": true,
	}

	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".slc") {
			continue
		}
		filePath := filepath.Join(uiDir, entry.Name())
		content, err := os.ReadFile(filePath)
		if err != nil {
			t.Fatalf("failed to read %s: %v", filePath, err)
		}
		lines := strings.Split(string(content), "\n")
		if len(lines) == 0 {
			continue
		}
		line1 := strings.TrimSpace(lines[0])
		// expect-error: E0xxx
		if !strings.HasPrefix(line1, "// expect-error:") {
			continue
		}
		expCode := strings.TrimSpace(strings.TrimPrefix(line1, "// expect-error:"))
		if !expectedCodes[expCode] {
			t.Errorf("fixture %s has unknown expected error code %s", entry.Name(), expCode)
			continue
		}

		subTName := strings.TrimSuffix(entry.Name(), ".slc")
		t.Run(subTName, func(t *testing.T) {
			cmd := exec.Command(slcBin, "check", filePath)
			outBytes, err := cmd.CombinedOutput()
			if err == nil {
				t.Fatalf("expected check to fail for %s, but exited 0\nOutput:\n%s", entry.Name(), string(outBytes))
			}
			outStr := string(outBytes)
			if !strings.Contains(outStr, expCode) {
				t.Errorf("expected stderr/output to contain %s, got:\n%s", expCode, outStr)
			}
		})
	}
}

func TestRunExamples(t *testing.T) {
	slcBin := buildSlc(t)
	cwd, _ := os.Getwd()
	root := filepath.Join(cwd, "..")

	t.Run("Sm83", func(t *testing.T) {
		sm83Path := filepath.Join(root, "examples", "sm83", "sm83.slc")
		cmd := exec.Command(slcBin, "run", sm83Path)
		outBytes, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("failed to run sm83.slc: %v\nOutput:\n%s", err, string(outBytes))
		}
		outStr := string(outBytes)
		if !strings.Contains(outStr, "0x10") {
			t.Errorf("expected stdout to contain '0x10', got:\n%s", outStr)
		}
	})

	t.Run("ThreadedInterp", func(t *testing.T) {
		interpPath := filepath.Join(root, "examples", "interp", "threaded.slc")
		cmd := exec.Command(slcBin, "run", interpPath)
		outBytes, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("failed to run threaded.slc: %v\nOutput:\n%s", err, string(outBytes))
		}
		outStr := string(outBytes)
		if !strings.Contains(outStr, "25") {
			t.Errorf("expected stdout to contain '25', got:\n%s", outStr)
		}
	})
}

func TestMusttailAsm(t *testing.T) {
	slcBin := buildSlc(t)
	cwd, _ := os.Getwd()
	root := filepath.Join(cwd, "..")
	interpPath := filepath.Join(root, "examples", "interp", "threaded.slc")

	tmpDir := t.TempDir()
	outS := filepath.Join(tmpDir, "threaded.s")

	cmd := exec.Command(slcBin, "build", "--emit-asm", "-O2", interpPath, "-o", outS)
	if outBytes, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("failed to emit asm: %v\nOutput:\n%s", err, string(outBytes))
	}

	sContentBytes, err := os.ReadFile(outS)
	if err != nil {
		t.Fatalf("failed to read emitted assembly file %s: %v", outS, err)
	}
	sContent := string(sContentBytes)
	if !strings.Contains(sContent, "TAILCALL") && !strings.Contains(sContent, "jmp") && !strings.Contains(sContent, "tail") {
		t.Errorf("expected assembly to contain tailcall/jmp/tail, got:\n%s", sContent)
	}
}

func TestDartFFIIntegration(t *testing.T) {
	slcBin := buildSlc(t)
	cwd, _ := os.Getwd()
	root := filepath.Join(cwd, "..")
	sm83Path := filepath.Join(root, "examples", "sm83", "sm83.slc")

	tmpDir := t.TempDir()
	libSo := filepath.Join(tmpDir, "libsm83.so")

	// 1. Build shared library
	cmdBuild := exec.Command(slcBin, "build", "--shared", "-O2", sm83Path, "-o", libSo)
	if out, err := cmdBuild.CombinedOutput(); err != nil {
		t.Fatalf("failed to build shared library: %v\nOutput:\n%s", err, string(out))
	}

	// 2. Bindgen flutter
	dartHostDir := filepath.Join(tmpDir, "dart_host")
	if err := os.MkdirAll(dartHostDir, 0755); err != nil {
		t.Fatalf("failed to create dart_host dir: %v", err)
	}

	cmdBindgen := exec.Command(slcBin, "bindgen", "--flutter", sm83Path, "-o", dartHostDir)
	if out, err := cmdBindgen.CombinedOutput(); err != nil {
		t.Fatalf("failed to run bindgen: %v\nOutput:\n%s", err, string(out))
	}

	// 3. Verify generated files exist
	for _, name := range []string{"sm83.h", "sm83_bindings.dart", "hook"} {
		p := filepath.Join(dartHostDir, name)
		if _, err := os.Stat(p); err != nil {
			t.Errorf("expected generated path %s to exist: %v", p, err)
		}
	}
	hookBuildDart := filepath.Join(dartHostDir, "hook", "build.dart")
	if _, err := os.Stat(hookBuildDart); err != nil {
		t.Errorf("expected hook/build.dart to exist: %v", err)
	}

	// 4. Copy main.dart from examples/sm83/dart_host/main.dart into tmpDir/dart_host/main.dart
	srcMainDart := filepath.Join(root, "examples", "sm83", "dart_host", "main.dart")
	dstMainDart := filepath.Join(dartHostDir, "main.dart")
	mainBytes, err := os.ReadFile(srcMainDart)
	if err != nil {
		t.Fatalf("failed to read source main.dart: %v", err)
	}
	if err := os.WriteFile(dstMainDart, mainBytes, 0644); err != nil {
		t.Fatalf("failed to write main.dart to tmp dir: %v", err)
	}

	// 5. Run dart run <tmp>/dart_host/main.dart <tmp>/libsm83.so
	cmdDart := exec.Command("dart", "run", dstMainDart, libSo)
	outBytes, err := cmdDart.CombinedOutput()
	if err != nil {
		t.Fatalf("dart run failed: %v\nOutput:\n%s", err, string(outBytes))
	}
	outStr := string(outBytes)
	if !strings.Contains(outStr, "DART_FFI_OK") {
		t.Errorf("expected Dart stdout to contain 'DART_FFI_OK', got:\n%s", outStr)
	}
}

func TestRunMiniPSP(t *testing.T) {
	slcBin := buildSlc(t)
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("failed to get cwd: %v", err)
	}
	miniPSPDir := filepath.Join(cwd, "..", "examples", "mini_psp")

	cmd := exec.Command(slcBin, "run", miniPSPDir)
	outBytes, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("slc run mini_psp failed: %v\nOutput:\n%s", err, string(outBytes))
	}
	outStr := string(outBytes)
	if !strings.Contains(outStr, "MINI_PSP_OK") {
		t.Errorf("expected stdout to contain 'MINI_PSP_OK', got:\n%s", outStr)
	}
}

func TestRunMiniLangCompiler(t *testing.T) {
	slcBin := buildSlc(t)
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("failed to get cwd: %v", err)
	}
	miniLangDir := filepath.Join(cwd, "..", "examples", "mini_lang")

	t.Run("Default", func(t *testing.T) {
		cmd := exec.Command(slcBin, "run", miniLangDir)
		outBytes, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("slc run mini_lang failed: %v\nOutput:\n%s", err, string(outBytes))
		}
		outStr := string(outBytes)
		if !strings.Contains(outStr, "25") || !strings.Contains(outStr, "MINI_LANG_OK") {
			t.Errorf("expected stdout to contain '25' and 'MINI_LANG_OK', got:\n%s", outStr)
		}
	})

	t.Run("ArgForwarding", func(t *testing.T) {
		tmpFile := filepath.Join(t.TempDir(), "custom.expr")
		if err := os.WriteFile(tmpFile, []byte("x * 4 + 3"), 0o644); err != nil {
			t.Fatalf("failed to write temp expr file: %v", err)
		}
		cmd := exec.Command(slcBin, "run", miniLangDir, "--", tmpFile)
		outBytes, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("slc run mini_lang -- %s failed: %v\nOutput:\n%s", tmpFile, err, string(outBytes))
		}
		outStr := string(outBytes)
		if !strings.Contains(outStr, "27") || !strings.Contains(outStr, "MINI_LANG_OK") {
			t.Errorf("expected stdout to contain '27' and 'MINI_LANG_OK', got:\n%s", outStr)
		}
	})
}

func TestPortableCWithClangAndGCC(t *testing.T) {
	slcBin := buildSlc(t)
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("failed to get cwd: %v", err)
	}
	root := filepath.Join(cwd, "..")

	cases := []struct {
		name   string
		target string
		want   []string
	}{
		{"Sm83", filepath.Join(root, "examples", "sm83", "sm83.slc"), []string{"0x10"}},
		{"ThreadedInterp", filepath.Join(root, "examples", "interp", "threaded.slc"), []string{"25"}},
		{"MiniPSP", filepath.Join(root, "examples", "mini_psp"), []string{"MINI_PSP_OK"}},
		{"MiniLang", filepath.Join(root, "examples", "mini_lang"), []string{"25", "MINI_LANG_OK"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			cPath := filepath.Join(tmpDir, tc.name+".c")
			emitCmd := exec.Command(slcBin, "build", "--emit-c", "--portable-c", tc.target, "-o", cPath)
			if out, err := emitCmd.CombinedOutput(); err != nil {
				t.Fatalf("emit portable C failed: %v\nOutput:\n%s", err, string(out))
			}
			cBytes, err := os.ReadFile(cPath)
			if err != nil {
				t.Fatalf("read portable C failed: %v", err)
			}
			cStr := string(cBytes)
			if strings.Contains(cStr, "preserve_none") || strings.Contains(cStr, "musttail") {
				t.Fatalf("portable C must not contain preserve_none or musttail")
			}

			clangBin := filepath.Join(tmpDir, tc.name+"_clang")
			clangCmd := exec.Command("/usr/bin/clang", "-std=c23", "-O2", "-Wall", "-Wextra", "-Werror", "-Wno-unused-parameter", cPath, "-lm", "-o", clangBin)
			if out, err := clangCmd.CombinedOutput(); err != nil {
				t.Fatalf("clang build of portable C failed: %v\nOutput:\n%s", err, string(out))
			}

			gccBin := filepath.Join(tmpDir, tc.name+"_gcc")
			gccCmd := exec.Command("/usr/bin/gcc", "-std=gnu11", "-O2", "-Wall", "-Wextra", "-Wno-unused-parameter", cPath, "-lm", "-o", gccBin)
			if out, err := gccCmd.CombinedOutput(); err != nil {
				t.Fatalf("gcc build of portable C failed: %v\nOutput:\n%s", err, string(out))
			}

			runOut, err := exec.Command(gccBin).CombinedOutput()
			if err != nil {
				t.Fatalf("gcc binary failed: %v\nOutput:\n%s", err, string(runOut))
			}
			outStr := string(runOut)
			for _, w := range tc.want {
				if !strings.Contains(outStr, w) {
					t.Errorf("gcc binary output missing %q; got:\n%s", w, outStr)
				}
			}
		})
	}
}

func TestSelfHostWave1(t *testing.T) {
	slcBin := buildSlc(t)
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("failed to get cwd: %v", err)
	}
	root := filepath.Join(cwd, "..")
	selfDir := filepath.Join(root, "self")
	tmpDir := t.TempDir()

	// 1. Build Stage 1 Wave 1 via Stage 0 Clang C23 backend.
	slc1Bin := filepath.Join(tmpDir, "slc1")
	cmdBuild := exec.Command(slcBin, "build", selfDir, "-o", slc1Bin)
	if out, err := cmdBuild.CombinedOutput(); err != nil {
		t.Fatalf("slc build self failed: %v\nOutput:\n%s", err, string(out))
	}

	// 2. Run --self-test and `lex self`.
	cmdSelfTest := exec.Command(slc1Bin, "--self-test")
	cmdSelfTest.Dir = root
	if out, err := cmdSelfTest.CombinedOutput(); err != nil {
		t.Fatalf("slc1 --self-test failed: %v\nOutput:\n%s", err, string(out))
	} else if !strings.Contains(string(out), "SLC1_WAVE1_SELF_TEST_OK") {
		t.Fatalf("expected SLC1_WAVE1_SELF_TEST_OK, got:\n%s", string(out))
	}

	wantLex := fmt.Sprintf("lexed %d file(s)", countSLCs(t, selfDir))
	cmdLexSelf := exec.Command(slc1Bin, "lex", selfDir)
	if out, err := cmdLexSelf.CombinedOutput(); err != nil {
		t.Fatalf("slc1 lex self failed: %v\nOutput:\n%s", err, string(out))
	} else if !strings.Contains(string(out), wantLex) {
		t.Fatalf("expected %q, got:\n%s", wantLex, string(out))
	}

	// 3. Emit --portable-c and verify GCC builds and runs it.
	bootC := filepath.Join(tmpDir, "slc1_boot.c")
	cmdEmit := exec.Command(slcBin, "build", "--emit-c", "--portable-c", selfDir, "-o", bootC)
	if out, err := cmdEmit.CombinedOutput(); err != nil {
		t.Fatalf("slc build --emit-c --portable-c self failed: %v\nOutput:\n%s", err, string(out))
	}

	slc1Gcc := filepath.Join(tmpDir, "slc1_gcc")
	cmdGcc := exec.Command("/usr/bin/gcc", "-std=gnu11", "-O2", "-Wall", "-Wextra", "-Wno-unused-parameter", "-Wno-unused-function", bootC, "-lm", "-o", slc1Gcc)
	if out, err := cmdGcc.CombinedOutput(); err != nil {
		t.Fatalf("gcc compile of slc1_boot.c failed: %v\nOutput:\n%s", err, string(out))
	}

	cmdGccTest := exec.Command(slc1Gcc, "--self-test")
	cmdGccTest.Dir = root
	if out, err := cmdGccTest.CombinedOutput(); err != nil {
		t.Fatalf("slc1_gcc --self-test failed: %v\nOutput:\n%s", err, string(out))
	} else if !strings.Contains(string(out), "SLC1_WAVE1_SELF_TEST_OK") {
		t.Fatalf("expected SLC1_WAVE1_SELF_TEST_OK from gcc binary, got:\n%s", string(out))
	}
}

func TestSelfHostWave2(t *testing.T) {
	slcBin := buildSlc(t)
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("failed to get cwd: %v", err)
	}
	root := filepath.Join(cwd, "..")
	selfDir := filepath.Join(root, "self")
	tmpDir := t.TempDir()

	slc1Bin := filepath.Join(tmpDir, "slc1")
	if out, err := exec.Command(slcBin, "build", selfDir, "-o", slc1Bin).CombinedOutput(); err != nil {
		t.Fatalf("slc build self failed: %v\nOutput:\n%s", err, string(out))
	}

	cmdTest := exec.Command(slc1Bin, "--self-test")
	cmdTest.Dir = root
	if out, err := cmdTest.CombinedOutput(); err != nil {
		t.Fatalf("slc1 --self-test failed: %v\nOutput:\n%s", err, string(out))
	} else if !strings.Contains(string(out), "SLC1_WAVE2_SELF_TEST_OK") {
		t.Fatalf("expected SLC1_WAVE2_SELF_TEST_OK, got:\n%s", string(out))
	}

	wantParse := fmt.Sprintf("parsed %d file(s)", countSLCs(t, selfDir))
	targets := []struct {
		path string
		want string
	}{
		{selfDir, wantParse},
		{filepath.Join(root, "examples", "sm83", "sm83.slc"), "parsed 1 file(s)"},
		{filepath.Join(root, "examples", "interp", "threaded.slc"), "parsed 1 file(s)"},
		{filepath.Join(root, "examples", "mini_psp"), "parsed 2 file(s)"},
		{filepath.Join(root, "examples", "mini_lang"), "parsed 3 file(s)"},
	}
	for _, tc := range targets {
		cmd := exec.Command(slc1Bin, "parse", tc.path)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("slc1 parse %s failed: %v\nOutput:\n%s", tc.path, err, string(out))
		} else if !strings.Contains(string(out), tc.want) {
			t.Fatalf("slc1 parse %s got %q, want substring %q", tc.path, string(out), tc.want)
		}
	}

	bootC := filepath.Join(tmpDir, "slc1_boot.c")
	if out, err := exec.Command(slcBin, "build", "--emit-c", "--portable-c", selfDir, "-o", bootC).CombinedOutput(); err != nil {
		t.Fatalf("emit portable C failed: %v\nOutput:\n%s", err, string(out))
	}
	slc1Gcc := filepath.Join(tmpDir, "slc1_gcc")
	if out, err := exec.Command("/usr/bin/gcc", "-std=gnu11", "-O2", "-Wall", "-Wextra", "-Wno-unused-parameter", "-Wno-unused-function", bootC, "-lm", "-o", slc1Gcc).CombinedOutput(); err != nil {
		t.Fatalf("gcc build failed: %v\nOutput:\n%s", err, string(out))
	}
	if out, err := exec.Command(slc1Gcc, "parse", selfDir).CombinedOutput(); err != nil {
		t.Fatalf("slc1_gcc parse self failed: %v\nOutput:\n%s", err, string(out))
	} else if !strings.Contains(string(out), wantParse) {
		t.Fatalf("slc1_gcc parse self got %q, want %q", string(out), wantParse)
	}
}

func TestSelfHostWave3(t *testing.T) {
	slcBin := buildSlc(t)
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("failed to get cwd: %v", err)
	}
	root := filepath.Join(cwd, "..")
	selfDir := filepath.Join(root, "self")
	tmpDir := t.TempDir()

	slc1Bin := filepath.Join(tmpDir, "slc1")
	if out, err := exec.Command(slcBin, "build", selfDir, "-o", slc1Bin).CombinedOutput(); err != nil {
		t.Fatalf("slc build self failed: %v\nOutput:\n%s", err, string(out))
	}

	cmdTest := exec.Command(slc1Bin, "--self-test")
	cmdTest.Dir = root
	if out, err := cmdTest.CombinedOutput(); err != nil {
		t.Fatalf("slc1 --self-test failed: %v\nOutput:\n%s", err, string(out))
	} else if !strings.Contains(string(out), "SLC1_WAVE3_SELF_TEST_OK") {
		t.Fatalf("expected SLC1_WAVE3_SELF_TEST_OK, got:\n%s", string(out))
	}

	wantCheck := fmt.Sprintf("checked %d file(s)", countSLCs(t, selfDir))
	targets := []struct {
		path string
		want string
	}{
		{selfDir, wantCheck},
		{filepath.Join(root, "examples", "mini_lang"), "checked 3 file(s)"},
		{filepath.Join(root, "examples", "mini_psp"), "checked 2 file(s)"},
	}
	for _, tc := range targets {
		cmd := exec.Command(slc1Bin, "check", tc.path)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("slc1 check %s failed: %v\nOutput:\n%s", tc.path, err, string(out))
		} else if !strings.Contains(string(out), tc.want) {
			t.Fatalf("slc1 check %s got %q, want substring %q", tc.path, string(out), tc.want)
		}
	}

	bootC := filepath.Join(tmpDir, "slc1_boot.c")
	if out, err := exec.Command(slcBin, "build", "--emit-c", "--portable-c", selfDir, "-o", bootC).CombinedOutput(); err != nil {
		t.Fatalf("emit portable C failed: %v\nOutput:\n%s", err, string(out))
	}
	slc1Gcc := filepath.Join(tmpDir, "slc1_gcc")
	if out, err := exec.Command("/usr/bin/gcc", "-std=gnu11", "-O2", "-Wall", "-Wextra", "-Wno-unused-parameter", "-Wno-unused-function", bootC, "-lm", "-o", slc1Gcc).CombinedOutput(); err != nil {
		t.Fatalf("gcc build failed: %v\nOutput:\n%s", err, string(out))
	}
	if out, err := exec.Command(slc1Gcc, "check", selfDir).CombinedOutput(); err != nil {
		t.Fatalf("slc1_gcc check self failed: %v\nOutput:\n%s", err, string(out))
	} else if !strings.Contains(string(out), wantCheck) {
		t.Fatalf("slc1_gcc check self got %q, want %q", string(out), wantCheck)
	}
}

func TestSelfHostFixedPoint(t *testing.T) {
	slc0Bin := buildSlc(t)
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("failed to get cwd: %v", err)
	}
	root := filepath.Join(cwd, "..")
	selfDir := filepath.Join(root, "self")
	bootC := filepath.Join(root, "bootstrap", "slc_boot.c")
	tmpDir := t.TempDir()

	readBytes := func(path string) []byte {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("failed to read %s: %v", path, err)
		}
		return b
	}

	assertSameFile := func(a, b, label string) {
		t.Helper()
		ba := readBytes(a)
		bb := readBytes(b)
		if !bytes.Equal(ba, bb) {
			t.Fatalf("%s mismatch: %s (%d bytes) != %s (%d bytes)", label, a, len(ba), b, len(bb))
		}
	}

	slc1Bin := filepath.Join(tmpDir, "slc1")
	if out, err := exec.Command(slc0Bin, "build", selfDir, "-o", slc1Bin).CombinedOutput(); err != nil {
		t.Fatalf("slc0 build self failed: %v\nOutput:\n%s", err, string(out))
	}
	cmdTest1 := exec.Command(slc1Bin, "--self-test")
	cmdTest1.Dir = root
	if out, err := cmdTest1.CombinedOutput(); err != nil {
		t.Fatalf("slc1 --self-test failed: %v\nOutput:\n%s", err, string(out))
	} else if !strings.Contains(string(out), "SLC1_WAVE4_SELF_TEST_OK") {
		t.Fatalf("expected SLC1_WAVE4_SELF_TEST_OK from slc1, got:\n%s", string(out))
	}

	s1C23 := filepath.Join(tmpDir, "s1_c23.c")
	s1Port := filepath.Join(tmpDir, "s1_port.c")
	if out, err := exec.Command(slc1Bin, "build", "--emit-c", selfDir, "-o", s1C23).CombinedOutput(); err != nil {
		t.Fatalf("slc1 emit C23 failed: %v\nOutput:\n%s", err, string(out))
	}
	if out, err := exec.Command(slc1Bin, "build", "--emit-c", "--portable-c", selfDir, "-o", s1Port).CombinedOutput(); err != nil {
		t.Fatalf("slc1 emit portable C failed: %v\nOutput:\n%s", err, string(out))
	}

	slc2Bin := filepath.Join(tmpDir, "slc2")
	if out, err := exec.Command(slc1Bin, "build", selfDir, "-o", slc2Bin).CombinedOutput(); err != nil {
		t.Fatalf("slc1 build self -> slc2 failed: %v\nOutput:\n%s", err, string(out))
	}
	cmdTest2 := exec.Command(slc2Bin, "--self-test")
	cmdTest2.Dir = root
	if out, err := cmdTest2.CombinedOutput(); err != nil {
		t.Fatalf("slc2 --self-test failed: %v\nOutput:\n%s", err, string(out))
	} else if !strings.Contains(string(out), "SLC1_WAVE4_SELF_TEST_OK") {
		t.Fatalf("expected SLC1_WAVE4_SELF_TEST_OK from slc2, got:\n%s", string(out))
	}

	s2C23 := filepath.Join(tmpDir, "s2_c23.c")
	s2Port := filepath.Join(tmpDir, "s2_port.c")
	if out, err := exec.Command(slc2Bin, "build", "--emit-c", selfDir, "-o", s2C23).CombinedOutput(); err != nil {
		t.Fatalf("slc2 emit C23 failed: %v\nOutput:\n%s", err, string(out))
	}
	if out, err := exec.Command(slc2Bin, "build", "--emit-c", "--portable-c", selfDir, "-o", s2Port).CombinedOutput(); err != nil {
		t.Fatalf("slc2 emit portable C failed: %v\nOutput:\n%s", err, string(out))
	}

	assertSameFile(s1C23, s2C23, "C23 fixed point")
	assertSameFile(s1Port, s2Port, "portable-c fixed point")
	assertSameFile(s2Port, bootC, "bootstrap/slc_boot.c")

	clangBoot := filepath.Join(tmpDir, "slc_boot_clang")
	if out, err := exec.Command("/usr/bin/clang", "-std=c23", "-O2", "-Wall", "-Wextra", "-Werror", "-Wno-unused-parameter", "-Wno-unused-function", bootC, "-lm", "-o", clangBoot).CombinedOutput(); err != nil {
		t.Fatalf("clang zero-Go bootstrap failed: %v\nOutput:\n%s", err, string(out))
	}
	s3Clang := filepath.Join(tmpDir, "s3_clang.c")
	if out, err := exec.Command(clangBoot, "build", "--emit-c", "--portable-c", selfDir, "-o", s3Clang).CombinedOutput(); err != nil {
		t.Fatalf("clang boot emit portable C failed: %v\nOutput:\n%s", err, string(out))
	}
	assertSameFile(bootC, s3Clang, "clang zero-Go bootstrap")

	if gccPath, err := exec.LookPath("gcc"); err == nil {
		gccBoot := filepath.Join(tmpDir, "slc_boot_gcc")
		if out, err := exec.Command(gccPath, "-std=gnu11", "-O2", "-Wall", "-Wextra", "-Wno-unused-parameter", "-Wno-unused-function", bootC, "-lm", "-o", gccBoot).CombinedOutput(); err != nil {
			t.Fatalf("gcc zero-Go bootstrap failed: %v\nOutput:\n%s", err, string(out))
		}
		s3Gcc := filepath.Join(tmpDir, "s3_gcc.c")
		if out, err := exec.Command(gccBoot, "build", "--emit-c", "--portable-c", selfDir, "-o", s3Gcc).CombinedOutput(); err != nil {
			t.Fatalf("gcc boot emit portable C failed: %v\nOutput:\n%s", err, string(out))
		}
		assertSameFile(bootC, s3Gcc, "gcc zero-Go bootstrap")
	}

	examples := []struct {
		dir  string
		want []string
	}{
		{filepath.Join(root, "examples", "mini_lang"), []string{"25", "MINI_LANG_OK"}},
		{filepath.Join(root, "examples", "mini_psp"), []string{"MINI_PSP_OK"}},
	}
	for _, tc := range examples {
		out, err := exec.Command(slc2Bin, "run", tc.dir).CombinedOutput()
		if err != nil {
			t.Fatalf("slc2 run %s failed: %v\nOutput:\n%s", tc.dir, err, string(out))
		}
		s := string(out)
		for _, w := range tc.want {
			if !strings.Contains(s, w) {
				t.Fatalf("slc2 run %s missing %q in output:\n%s", tc.dir, w, s)
			}
		}
	}
}
