package codegen

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// NormalizeTarget validates and canonicalizes a target triple string.
// Supported values are ""/"native" (canonical ""), "wasm32"/"wasm32-unknown-unknown"
// (canonical "wasm32"), and "wasm32-wasi"/"wasm32-wasip1" (canonical "wasm32-wasi").
func NormalizeTarget(target string) (string, error) {
	switch target {
	case "", "native":
		return "", nil
	case "wasm32", "wasm32-unknown-unknown":
		return "wasm32", nil
	case "wasm32-webgpu":
		return "wasm32-webgpu", nil
	case "wasm32-wasi", "wasm32-wasip1":
		return "wasm32-wasi", nil
	default:
		return "", fmt.Errorf("unknown target %q (expected native, wasm32, wasm32-unknown-unknown, wasm32-webgpu, wasm32-wasi, or wasm32-wasip1)", target)
	}
}

// BuildOptions controls Clang 21 compilation of emitted C23 source.
type BuildOptions struct {
	OutputPath string
	Shared     bool
	EmitAsm    bool
	Debug      bool
	OptLevel   string
	Target     string
	TargetCPU  string
	GpuBackend string
	ExtraFlags []string
	ClangPath  string
}

// nativeTargetCPUFlag returns the Clang CPU selection flag for the host arch.
// x86 targets take -march=<cpu>, while ARM/ARM64 targets take -mcpu=<cpu>.
func nativeTargetCPUFlag(goarch, cpu string) string {
	if goarch == "arm64" || goarch == "arm" {
		return "-mcpu=" + cpu
	}
	return "-march=" + cpu
}

// CompileC23 writes cSource to a temporary .c file and invokes Clang 21 with
// `-std=c23 -Wall -Wextra` to produce a native executable, shared library,
// WebAssembly module, or assembly file.
func CompileC23(cSource string, opts BuildOptions) error {
	normTarget, err := NormalizeTarget(opts.Target)
	if err != nil {
		return fmt.Errorf("codegen: %w", err)
	}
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

	var args []string
	switch normTarget {
	case "wasm32", "wasm32-webgpu":
		args = []string{
			"--target=wasm32",
			"-std=c23",
			opt,
			"-fno-math-errno",
			"-msimd128",
			"-mtail-call",
			"-mbulk-memory",
			"-nostdlib",
			"-Wall",
			"-Wextra",
			"-Wno-unused-parameter",
			"-Wno-unused-function",
			"-DSLC_WASM_FREESTANDING",
			"-DSLC_WASM_REACTOR",
		}
		if normTarget == "wasm32-webgpu" {
			args = append(args, "-DSLC_GPU_WASM=1")
		}
		if opts.TargetCPU != "" {
			args = append(args, "-mcpu="+opts.TargetCPU)
		}
		if opts.Debug {
			args = append(args, "-DSLC_DEBUG", "-g")
		}
		if opts.EmitAsm {
			args = append(args, "-S")
		} else {
			if _, err := exec.LookPath("wasm-ld"); err != nil {
				return fmt.Errorf("codegen: wasm-ld (from lld) is required to link .wasm output; install lld or use --emit-c / --emit-asm")
			}
			args = append(args, "-Wl,--no-entry", "-Wl,--export-dynamic", "-Wl,--allow-undefined")
		}
		if len(opts.ExtraFlags) > 0 {
			args = append(args, opts.ExtraFlags...)
		}
		args = append(args, tmpPath, "-o", opts.OutputPath)
	case "wasm32-wasi":
		args = []string{
			"--target=wasm32-wasi",
			"-std=c23",
			opt,
			"-fno-math-errno",
			"-msimd128",
			"-mtail-call",
			"-mbulk-memory",
			"-Wall",
			"-Wextra",
			"-Wno-unused-parameter",
			"-Wno-unused-function",
		}
		if wasiSDK := os.Getenv("WASI_SDK_PATH"); wasiSDK != "" {
			args = append(args, "--sysroot="+filepath.Join(wasiSDK, "share", "wasi-sysroot"))
		}
		if opts.TargetCPU != "" {
			args = append(args, "-mcpu="+opts.TargetCPU)
		}
		if opts.Debug {
			args = append(args, "-DSLC_DEBUG", "-g")
		}
		if opts.EmitAsm {
			args = append(args, "-S")
		}
		if len(opts.ExtraFlags) > 0 {
			args = append(args, opts.ExtraFlags...)
		}
		args = append(args, tmpPath, "-o", opts.OutputPath)
	default:
		args = []string{
			"-std=c23",
			opt,
			"-fno-math-errno",
			"-Wall",
			"-Wextra",
			"-Wno-unused-parameter",
		}
		if opts.TargetCPU != "" {
			args = append(args, nativeTargetCPUFlag(runtime.GOARCH, opts.TargetCPU))
		}
		if opts.GpuBackend == "wgpu" {
			args = append(args, "-DSLC_GPU_WGPU=1")
			if dir := os.Getenv("WGPU_NATIVE_DIR"); dir != "" {
				args = append(args, "-I"+filepath.Join(dir, "include"), "-L"+filepath.Join(dir, "lib"), "-lwgpu_native")
			} else {
				args = append(args, "-lwgpu_native")
			}
		}
		if opts.Debug {
			args = append(args, "-DSLC_DEBUG", "-g", "-fno-omit-frame-pointer")
			if !opts.EmitAsm && !opts.Shared && runtime.GOOS != "windows" {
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
			if strings.Contains(cSource, threadRuntimeMark) {
				args = append(args, "-pthread")
			}
		}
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
