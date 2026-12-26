package codegen

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
)

// BuildOptions controls Clang 21 compilation of emitted C23 source.
type BuildOptions struct {
	OutputPath string
	Shared     bool
	EmitAsm    bool
	Debug      bool
	OptLevel   string
	ExtraFlags []string
	ClangPath  string
}

// CompileC23 writes cSource to a temporary .c file and invokes Clang 21 with
// `-std=c23 -Wall -Wextra` to produce a native executable, shared library, or assembly file.
func CompileC23(cSource string, opts BuildOptions) error {
	clang := opts.ClangPath
	if clang == "" {
		clang = "/usr/bin/clang"
		// Windows has no fixed path for Clang.
		if runtime.GOOS == "windows" {
			clang = "clang"
		}
	}
	if opts.OutputPath == "" {
		return fmt.Errorf("codegen: BuildOptions.OutputPath is required")
	}

	tmpFile, err := os.CreateTemp("", "silica-*.c")
	if err != nil {
		return fmt.Errorf("codegen: create temp C file: %w", err)
	}
	tmpPath := tmpFile.Name()
	defer os.Remove(tmpPath)

	if _, err := tmpFile.WriteString(cSource); err != nil {
		tmpFile.Close()
		return fmt.Errorf("codegen: write temp C file: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("codegen: close temp C file: %w", err)
	}

	opt := opts.OptLevel
	if opt == "" {
		if opts.Debug {
			opt = "-O0"
		} else {
			opt = "-O2"
		}
	} else if !strings.HasPrefix(opt, "-") {
		opt = "-" + opt
	}

	args := []string{
		"-std=c23",
		opt,
		"-Wall",
		"-Wextra",
		"-Wno-unused-parameter",
	}
	if opts.Debug {
		args = append(args, "-DSLC_DEBUG", "-g", "-fno-omit-frame-pointer")
		if !opts.EmitAsm && !opts.Shared {
			args = append(args, "-fsanitize=address,undefined", "-fno-sanitize-recover=all")
		}
	}
	if opts.Shared {
		args = append(args, "-shared", "-DSLC_SHARED_LIB")
		if runtime.GOOS != "windows" {
			args = append(args, "-fPIC")
		}
	}
	if opts.EmitAsm {
		args = append(args, "-S")
	}
	if len(opts.ExtraFlags) > 0 {
		args = append(args, opts.ExtraFlags...)
	}
	args = append(args, tmpPath, "-o", opts.OutputPath)
	// The math functions are part of the C runtime on Windows.
	if !opts.EmitAsm && runtime.GOOS != "windows" {
		args = append(args, "-lm")
	}

	cmd := exec.Command(clang, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("codegen: clang failed (%s %s): %w\nstderr:\n%s\nsource:\n%s",
			clang, strings.Join(args, " "), err, stderr.String(), numberedLines(cSource))
	}
	return nil
}

func numberedLines(src string) string {
	lines := strings.Split(src, "\n")
	var b strings.Builder
	for i, line := range lines {
		fmt.Fprintf(&b, "%4d | %s\n", i+1, line)
	}
	return b.String()
}
