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
	"strings"

	"silica/internal/ast"
	"silica/internal/bindgen"
	"silica/internal/borrowck"
	"silica/internal/codegen"
	"silica/internal/hir"
	"silica/internal/parser"
	"silica/internal/span"
)

// Result holds the source map, diagnostics, AST, and HIR program produced by
// running the compiler pipeline on a Silica source file.
type Result struct {
	SourceMap *span.SourceMap
	Diags     *span.DiagBag
	AST       *ast.File
	Program   *hir.Program
}

// RenderDiagnostics formats all accumulated diagnostics using the Result's SourceMap.
func (r *Result) RenderDiagnostics() string {
	if r == nil || r.Diags == nil || len(r.Diags.Items) == 0 {
		return ""
	}
	return span.RenderAll(r.SourceMap, r.Diags)
}

// BuildOptions controls code generation and Clang compilation for BuildFile.
type BuildOptions struct {
	OutputPath string
	Shared     bool
	EmitC      bool
	EmitAsm    bool
	OptLevel   string
}

// CheckFile reads path and runs lexing/parsing, HIR type checking, and borrow checking.
func CheckFile(path string) (*Result, error) {
	srcBytes, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	src := string(srcBytes)

	sm := span.NewSourceMap()
	diags := &span.DiagBag{}
	fid := sm.AddFile(path, src)

	res := &Result{
		SourceMap: sm,
		Diags:     diags,
	}

	astFile := parser.Parse(fid, src, diags)
	res.AST = astFile
	if diags.HasErrors() {
		return res, diagError(res)
	}

	prog := hir.Check(astFile, diags)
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

// BuildFile checks path, emits C23 source, and either writes the C file or
// compiles it via Clang according to opts.
func BuildFile(path string, opts BuildOptions) (*Result, error) {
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

	cSrc, err := codegen.EmitC23(res.Program)
	if err != nil {
		return res, err
	}

	outPath := opts.OutputPath
	if outPath == "" {
		outPath = defaultOutputPath(path, opts)
	}

	if opts.EmitC {
		if err := os.WriteFile(outPath, []byte(cSrc), 0o644); err != nil {
			return res, fmt.Errorf("write C output %s: %w", outPath, err)
		}
		return res, nil
	}

	if err := codegen.CompileC23(cSrc, codegen.BuildOptions{
		OutputPath: outPath,
		Shared:     opts.Shared,
		EmitAsm:    opts.EmitAsm,
		OptLevel:   opts.OptLevel,
	}); err != nil {
		return res, err
	}
	return res, nil
}

// RunFile builds path to a temporary executable, executes it with stdout/stderr
// forwarded, removes the temporary executable, and returns the process exit code.
func RunFile(path string, optLevel string, stdout, stderr io.Writer) (*Result, int, error) {
	tmpDir, err := os.MkdirTemp("", "silica-run-*")
	if err != nil {
		return nil, 1, fmt.Errorf("create temp dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	binPath := filepath.Join(tmpDir, fileStem(path))
	res, err := BuildFile(path, BuildOptions{
		OutputPath: binPath,
		OptLevel:   optLevel,
	})
	if err != nil {
		return res, 1, err
	}

	cmd := exec.Command(binPath)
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

// BindgenFlutter checks path and generates a C header, Dart FFI bindings, and
// a Dart Native Assets hook/build.dart inside outDir.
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
		libName = fileStem(path)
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

func diagError(res *Result) error {
	rendered := strings.TrimRight(res.RenderDiagnostics(), "\n")
	if rendered != "" {
		return fmt.Errorf("%s", rendered)
	}
	return fmt.Errorf("compilation failed with %d error(s)", res.Diags.ErrorCount())
}

func fileStem(path string) string {
	base := filepath.Base(path)
	stem := strings.TrimSuffix(base, filepath.Ext(base))
	if stem == "" || stem == "." {
		return "out"
	}
	return stem
}

func defaultOutputPath(path string, opts BuildOptions) string {
	stem := fileStem(path)
	switch {
	case opts.EmitC:
		return stem + ".c"
	case opts.Shared:
		return stem + ".so"
	case opts.EmitAsm:
		return stem + ".s"
	default:
		return stem
	}
}
