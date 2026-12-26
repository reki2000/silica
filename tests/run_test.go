package tests

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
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

// TestRunSyntax runs programs that use the current syntax. syntax_core.slc uses only what the
// self-hosted compiler implements, so both compilers must run it with the same result.
func TestRunSyntax(t *testing.T) {
	slc := buildSlc(t)
	full, core := filepath.Join("run", "syntax_full.slc"), filepath.Join("run", "syntax_core.slc")
	for _, args := range [][]string{{"run", full}, {"run", "--debug", full}} {
		if got := runSLC(t, slc, args...); got != syntaxFullOut {
			t.Errorf("%v = %q, want %q", args, got, syntaxFullOut)
		}
	}
	if got := runSLC(t, slc, "run", core); got != syntaxCoreOut {
		t.Errorf("stage 0 = %q, want %q", got, syntaxCoreOut)
	}
	slc1 := filepath.Join(t.TempDir(), "slc1")
	runSLC(t, slc, "build", filepath.Join("..", "self"), "-o", slc1)
	if got := runSLC(t, slc1, "run", core); got != syntaxCoreOut {
		t.Errorf("stage 1 = %q, want %q", got, syntaxCoreOut)
	}
}
