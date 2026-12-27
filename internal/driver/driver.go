// Package driver orchestrates the Silica compiler pipeline from source files
// through parsing, type checking, borrow checking, C23 codegen, Clang
// compilation, execution, and Flutter FFI bindgen.
package driver

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"silica/internal/ast"
	"silica/internal/bindgen"
	"silica/internal/borrowck"
	"silica/internal/codegen"
	"silica/internal/hir"
	"silica/internal/span"
)

// Result holds the source map, diagnostics, AST(s), and HIR program produced by
// running the compiler pipeline on a Silica source file or package directory.
type Result struct {
	SourceMap *span.SourceMap
	Diags     *span.DiagBag
	AST       *ast.File
	ASTs      []*ast.File
	Program   *hir.Program

	packages []*hir.Package
}

// RenderDiagnostics formats all accumulated diagnostics using the Result's SourceMap.
func (r *Result) RenderDiagnostics() string {
	if r == nil || r.Diags == nil || len(r.Diags.Items) == 0 {
		return ""
	}
	for i := range r.Diags.Items {
		showPackageNames(r.packages, &r.Diags.Items[i])
	}
	return span.RenderAll(r.SourceMap, r.Diags)
}

// BuildOptions controls code generation and Clang compilation for BuildFile.
type BuildOptions struct {
	OutputPath string
	Shared     bool
	EmitC      bool
	EmitAsm    bool
	PortableC  bool
	Debug      bool
	OptLevel   string
	Target     string
	TargetCPU  string
	GpuBackend string
}

// RunOptions controls compilation and execution for RunFileWithOptions.
type RunOptions struct {
	OptLevel   string
	Debug      bool
	TargetCPU  string
	GpuBackend string
	Args       []string
}

func collectSLCFiles(path string) (paths []string, isDir bool, err error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, false, fmt.Errorf("stat %s: %w", path, err)
	}
	if !info.IsDir() {
		return []string{path}, false, nil
	}

	entries, err := os.ReadDir(path)
	if err != nil {
		return nil, true, fmt.Errorf("read dir %s: %w", path, err)
	}
	var names []string
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		if strings.HasSuffix(entry.Name(), ".slc") {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)
	if len(names) == 0 {
		return nil, true, fmt.Errorf("no .slc files found in directory %s", path)
	}

	paths = make([]string, len(names))
	for i, name := range names {
		paths[i] = filepath.Join(path, name)
	}
	return paths, true, nil
}

// CheckFile reads path (a single .slc file or a directory package) and runs
// lexing/parsing, HIR type checking, and borrow checking.
func CheckFile(path string) (*Result, error) {
	filePaths, isDir, err := collectSLCFiles(path)
	if err != nil {
		return nil, err
	}

	sm := span.NewSourceMap()
	diags := &span.DiagBag{}
	res := &Result{
		SourceMap: sm,
		Diags:     diags,
	}

	asts, err := parseFiles(filePaths, sm, diags)
	if err != nil {
		return nil, err
	}
	res.ASTs = asts
	if len(asts) > 0 {
		res.AST = asts[0]
	}
	if diags.HasErrors() {
		return res, diagError(res)
	}

	root, mainDir := filepath.Dir(path), ""
	if isDir {
		root, mainDir = filepath.Join(path, ".."), path
	}
	pkgs, err := loadPackages(asts, root, mainDir, sm, diags)
	if err != nil {
		return nil, err
	}
	if diags.HasErrors() {
		return res, diagError(res)
	}
	files := asts
	if len(pkgs) > 1 {
		res.packages = pkgs
		files = hir.LinkPackages(pkgs, diags)
		if diags.HasErrors() {
			return res, diagError(res)
		}
	}

	prog := hir.CheckFiles(files, diags)
	res.Program = prog
	if diags.HasErrors() {
		return res, diagError(res)
	}

	borrowck.Check(prog, diags)
	if diags.HasErrors() {
		return res, diagError(res)
	}

	return res, nil
}

// BuildFile checks path (file or directory), emits C23 source, and either
// writes the C file or compiles it via Clang according to opts.
func BuildFile(path string, opts BuildOptions) (*Result, error) {
	normTarget, err := codegen.NormalizeTarget(opts.Target)
	if err != nil {
		return nil, err
	}
	res, err := CheckFile(path)
	if err != nil {
		return res, err
	}
	if res == nil || res.Diags.HasErrors() {
		if res != nil {
			return res, diagError(res)
		}
		return nil, fmt.Errorf("check failed for %s", path)
	}

	if res.Program.UsesThreads && strings.HasPrefix(normTarget, "wasm") {
		return res, fmt.Errorf("`std.thread` needs a target with threads, which %s has not", normTarget)
	}
	cSrc, err := codegen.EmitC(res.Program, codegen.EmitOptions{
		PortableC: opts.PortableC,
		Debug:     opts.Debug,
		SourceMap: res.SourceMap,
		Target:    normTarget,
	})
	if err != nil {
		return res, err
	}

	outPath := opts.OutputPath
	if outPath == "" {
		outPath = defaultOutputPath(path, opts, normTarget)
	}

	if opts.EmitC {
		if err := os.WriteFile(outPath, []byte(cSrc), 0o644); err != nil {
			return res, fmt.Errorf("write C output %s: %w", outPath, err)
		}
		if normTarget == "wasm32-webgpu" {
			jsPath := strings.TrimSuffix(outPath, filepath.Ext(outPath)) + ".webgpu.mjs"
			if err := os.WriteFile(jsPath, []byte(codegen.EmitWebGpuJS()), 0o644); err != nil {
				return res, fmt.Errorf("write WebGPU JS bridge %s: %w", jsPath, err)
			}
		}
		return res, nil
	}

	if err := codegen.CompileC23(cSrc, codegen.BuildOptions{
		OutputPath: outPath,
		Shared:     opts.Shared,
		EmitAsm:    opts.EmitAsm,
		Debug:      opts.Debug,
		OptLevel:   opts.OptLevel,
		Target:     normTarget,
		TargetCPU:  opts.TargetCPU,
		GpuBackend: opts.GpuBackend,
	}); err != nil {
		return res, err
	}
	if normTarget == "wasm32-webgpu" && !opts.EmitAsm {
		jsPath := strings.TrimSuffix(outPath, filepath.Ext(outPath)) + ".webgpu.mjs"
		if err := os.WriteFile(jsPath, []byte(codegen.EmitWebGpuJS()), 0o644); err != nil {
			return res, fmt.Errorf("write WebGPU JS bridge %s: %w", jsPath, err)
		}
	}
	return res, nil
}

// RunFile builds path to a temporary executable, executes it with stdout/stderr
// forwarded, removes the temporary executable, and returns the process exit code.
func RunFile(path string, optLevel string, stdout, stderr io.Writer) (*Result, int, error) {
	return RunFileWithOptions(path, RunOptions{OptLevel: optLevel}, stdout, stderr)
}

// RunFileWithArgs builds path to a temporary executable, executes it with runArgs
// and stdout/stderr forwarded, removes the temporary directory, and returns the
// child process exit code.
func RunFileWithArgs(path string, optLevel string, runArgs []string, stdout, stderr io.Writer) (*Result, int, error) {
	return RunFileWithOptions(path, RunOptions{OptLevel: optLevel, Args: runArgs}, stdout, stderr)
}

// RunFileWithOptions builds path to a temporary executable using opts, executes
// it with opts.Args and stdout/stderr forwarded, removes the temporary directory,
// and returns the child process exit code.
func RunFileWithOptions(path string, opts RunOptions, stdout, stderr io.Writer) (*Result, int, error) {
	tmpDir, err := os.MkdirTemp("", "silica-run-*")
	if err != nil {
		return nil, 1, fmt.Errorf("create temp dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	binPath := filepath.Join(tmpDir, targetStem(path))
	if runtime.GOOS == "windows" {
		binPath += ".exe"
	}
	res, err := BuildFile(path, BuildOptions{
		OutputPath: binPath,
		Debug:      opts.Debug,
		OptLevel:   opts.OptLevel,
		TargetCPU:  opts.TargetCPU,
		GpuBackend: opts.GpuBackend,
	})
	if err != nil {
		return res, 1, err
	}

	cmd := exec.Command(binPath, opts.Args...)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return res, exitErr.ExitCode(), nil
		}
		return res, 1, fmt.Errorf("run %s: %w", binPath, err)
	}
	return res, 0, nil
}

// BindgenFlutter checks path (file or directory) and generates a C header,
// Dart FFI bindings, and a Dart Native Assets hook/build.dart inside outDir.
func BindgenFlutter(path string, outDir string) (*Result, error) {
	res, err := CheckFile(path)
	if err != nil {
		return res, err
	}
	if res == nil || res.Diags.HasErrors() {
		if res != nil {
			return res, diagError(res)
		}
		return nil, fmt.Errorf("check failed for %s", path)
	}

	libName := ""
	if res.Program != nil {
		libName = res.Program.Package
	}
	if libName == "" {
		libName = targetStem(path)
	}

	mod := codegen.ExtractExportModule(res.Program, libName)

	hookDir := filepath.Join(outDir, "hook")
	if err := os.MkdirAll(hookDir, 0o755); err != nil {
		return res, fmt.Errorf("create output directory %s: %w", hookDir, err)
	}

	headerPath := filepath.Join(outDir, libName+".h")
	if err := os.WriteFile(headerPath, []byte(bindgen.GenerateCHeader(mod)), 0o644); err != nil {
		return res, fmt.Errorf("write header %s: %w", headerPath, err)
	}

	dartPath := filepath.Join(outDir, libName+"_bindings.dart")
	if err := os.WriteFile(dartPath, []byte(bindgen.GenerateDartFFI(mod)), 0o644); err != nil {
		return res, fmt.Errorf("write Dart bindings %s: %w", dartPath, err)
	}

	hookPath := filepath.Join(hookDir, "build.dart")
	if err := os.WriteFile(hookPath, []byte(bindgen.GenerateNativeAssetsHook(mod)), 0o644); err != nil {
		return res, fmt.Errorf("write Native Assets hook %s: %w", hookPath, err)
	}

	return res, nil
}

// BindgenWGSL checks path (file or directory) and emits WGSL definitions for
// all `@gpu_layout` structs and `bitstruct : u32` types into outPath.
func BindgenWGSL(path string, outPath string) (*Result, error) {
	res, err := CheckFile(path)
	if err != nil {
		return res, err
	}
	if res == nil || res.Diags.HasErrors() {
		if res != nil {
			return res, diagError(res)
		}
		return nil, fmt.Errorf("check failed for %s", path)
	}
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return res, fmt.Errorf("create output directory for %s: %w", outPath, err)
	}
	if err := os.WriteFile(outPath, []byte(bindgen.GenerateWGSL(res.Program)), 0o644); err != nil {
		return res, fmt.Errorf("write WGSL output %s: %w", outPath, err)
	}
	return res, nil
}

func diagError(res *Result) error {
	rendered := strings.TrimRight(res.RenderDiagnostics(), "\n")
	if rendered != "" {
		return fmt.Errorf("%s", rendered)
	}
	return fmt.Errorf("compilation failed with %d error(s)", res.Diags.ErrorCount())
}

func targetStem(path string) string {
	if info, err := os.Stat(path); err == nil && info.IsDir() {
		stem := filepath.Base(filepath.Clean(path))
		if stem == "" || stem == "." || stem == string(filepath.Separator) {
			return "out"
		}
		return stem
	}
	return fileStem(path)
}

func fileStem(path string) string {
	base := filepath.Base(path)
	stem := strings.TrimSuffix(base, filepath.Ext(base))
	if stem == "" || stem == "." {
		return "out"
	}
	return stem
}

func defaultOutputPath(path string, opts BuildOptions, normTarget string) string {
	stem := targetStem(path)
	switch {
	case opts.EmitC:
		return stem + ".c"
	case opts.Shared:
		return stem + ".so"
	case opts.EmitAsm:
		return stem + ".s"
	case strings.HasPrefix(normTarget, "wasm32"):
		return stem + ".wasm"
	default:
		return stem
	}
}
