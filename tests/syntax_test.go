package tests

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"silica/internal/parser"
	"silica/internal/span"
)

type syntaxCase struct{ name, src string }

func readSyntaxCases(t *testing.T, file string) []syntaxCase {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("syntax", file))
	if err != nil {
		t.Fatal(err)
	}
	var cases []syntaxCase
	for _, part := range strings.Split("\n"+string(data), "\n=== ")[1:] {
		name, src, _ := strings.Cut(part, "\n")
		cases = append(cases, syntaxCase{name, src + "\n"})
	}
	if len(cases) == 0 {
		t.Fatalf("no cases in %s", file)
	}
	return cases
}

// TestSyntaxParity runs the same programs through the Go parser and the self-hosted parser.
// Stage 1 may answer E0199 (recognized but not implemented) where Stage 0 accepts.
func TestSyntaxParity(t *testing.T) {
	slc1 := filepath.Join(t.TempDir(), "slc1")
	if out, err := exec.Command(buildSlc(t), "build", filepath.Join("..", "self"), "-o", slc1).CombinedOutput(); err != nil {
		t.Fatalf("build self: %v\n%s", err, out)
	}
	for _, file := range []string{"ok.txt", "err.txt"} {
		for _, tc := range readSyntaxCases(t, file) {
			t.Run(strings.TrimSuffix(file, ".txt")+"/"+tc.name, func(t *testing.T) {
				var stage0 strings.Builder
				sm := span.NewSourceMap()
				diags := &span.DiagBag{}
				parser.Parse(sm.AddFile(tc.name+".slc", tc.src), tc.src, diags)
				rejected0 := false
				for _, d := range diags.Items {
					stage0.WriteString(d.Code + ": " + d.Message + "\n")
					rejected0 = rejected0 || d.Code == "E0101"
				}
				path := filepath.Join(t.TempDir(), tc.name+".slc")
				if err := os.WriteFile(path, []byte(tc.src), 0o644); err != nil {
					t.Fatal(err)
				}
				out, _ := exec.Command(slc1, "parse", path).CombinedOutput()
				rejected1 := strings.Contains(string(out), "[E0101]")
				if !rejected1 && !strings.Contains(string(out), "[E0199]") && !strings.Contains(string(out), "parsed 1 file") {
					t.Fatalf("stage 1 gave no answer:\n%s", out)
				}
				want := file == "err.txt"
				if rejected0 != want {
					t.Errorf("stage 0 rejected = %v, want %v\n%s", rejected0, want, stage0.String())
				}
				if rejected1 != want {
					t.Errorf("stage 1 rejected = %v, want %v\n%s", rejected1, want, out)
				}
			})
		}
	}
}
