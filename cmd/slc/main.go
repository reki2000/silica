// Command slc is the Silica v0.3 compiler CLI.
package main

import (
	"fmt"
	"os"
	"strings"

	"silica/internal/codegen"
	"silica/internal/driver"
	"silica/internal/span"
)

func main() {
	os.Exit(runCLI(os.Args[1:]))
}

func runCLI(args []string) int {
	if len(args) == 0 {
		printUsage()
		return 1
	}

	sub := args[0]
	switch sub {
	case "-h", "--help", "help":
		printUsage()
		return 0
	case "check":
		return cmdCheck(args[1:])
	case "build":
		return cmdBuild(args[1:])
	case "run":
		return cmdRun(args[1:])
	case "bindgen":
		return cmdBindgen(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "error: unknown subcommand %q\n\n", sub)
		printUsage()
		return 1
	}
}

func printUsage() {
	fmt.Fprint(os.Stderr, `Silica v0.3 compiler (slc)

Usage:
  slc check <file.slc | dir>
  slc build <file.slc | dir> [-o out] [--target native|wasm32|wasm32-wasi] [--target-cpu <cpu>] [--shared] [--emit-c] [--emit-asm] [--portable-c] [--debug] [-O0|-O2]
  slc run <file.slc | dir> [--target-cpu <cpu>] [--debug] [-O0|-O2] [-- args...]
  slc bindgen --flutter <file.slc | dir> -o <outdir>

Subcommands:
  check      Parse, type-check, and borrow-check a Silica source file or directory
  build      Compile a Silica source file or directory to binary, shared library, C23, or assembly
  run        Compile and execute a Silica program
  bindgen    Generate C header, Dart FFI bindings, and Flutter Native Assets hook
  help       Show this help message
`)
}

type parsedFlags struct {
	file       string
	outputPath string
	shared     bool
	emitC      bool
	emitAsm    bool
	portableC  bool
	debug      bool
	flutter    bool
	optLevel   string
	target     string
	targetCPU  string
	help       bool
}

type flagSpec struct {
	allowOutput    bool
	allowShared    bool
	allowEmitC     bool
	allowEmitAsm   bool
	allowPortableC bool
	allowDebug     bool
	allowFlutter   bool
	allowOpt       bool
	allowTarget    bool
	allowTargetCPU bool
}

func parseArgs(sub string, args []string, spec flagSpec) (parsedFlags, error) {
	var pf parsedFlags
	var positionals []string
	literalOnly := false

	for i := 0; i < len(args); i++ {
		arg := args[i]
		if literalOnly {
			positionals = append(positionals, arg)
			continue
		}
		if arg == "--" {
			literalOnly = true
			continue
		}
		if arg == "-h" || arg == "--help" {
			pf.help = true
			return pf, nil
		}

		if strings.HasPrefix(arg, "-") && arg != "-" {
			if spec.allowOutput && (arg == "-o" || arg == "--output") {
				if i+1 >= len(args) {
					return pf, fmt.Errorf("%s: flag %s requires a value", sub, arg)
				}
				i++
				pf.outputPath = args[i]
				continue
			}
			if spec.allowOutput && (strings.HasPrefix(arg, "-o=") || strings.HasPrefix(arg, "--output=")) {
				val := arg[strings.IndexByte(arg, '=')+1:]
				if val == "" {
					return pf, fmt.Errorf("%s: flag %s requires a non-empty value", sub, arg)
				}
				pf.outputPath = val
				continue
			}
			if spec.allowTarget && arg == "--target" {
				if i+1 >= len(args) {
					return pf, fmt.Errorf("%s: flag %s requires a value", sub, arg)
				}
				i++
				norm, err := codegen.NormalizeTarget(args[i])
				if err != nil {
					return pf, fmt.Errorf("%s: %w", sub, err)
				}
				pf.target = norm
				continue
			}
			if spec.allowTarget && strings.HasPrefix(arg, "--target=") {
				val := arg[strings.IndexByte(arg, '=')+1:]
				if val == "" {
					return pf, fmt.Errorf("%s: flag --target= requires a non-empty value", sub)
				}
				norm, err := codegen.NormalizeTarget(val)
				if err != nil {
					return pf, fmt.Errorf("%s: %w", sub, err)
				}
				pf.target = norm
				continue
			}
			if spec.allowTargetCPU && arg == "--target-cpu" {
				if i+1 >= len(args) {
					return pf, fmt.Errorf("%s: flag %s requires a value", sub, arg)
				}
				i++
				if args[i] == "" {
					return pf, fmt.Errorf("%s: flag --target-cpu requires a non-empty value", sub)
				}
				pf.targetCPU = args[i]
				continue
			}
			if spec.allowTargetCPU && strings.HasPrefix(arg, "--target-cpu=") {
				val := arg[strings.IndexByte(arg, '=')+1:]
				if val == "" {
					return pf, fmt.Errorf("%s: flag --target-cpu= requires a non-empty value", sub)
				}
				pf.targetCPU = val
				continue
			}

			switch arg {
			case "--shared", "-shared":
				if !spec.allowShared {
					return pf, fmt.Errorf("%s: unknown flag %s", sub, arg)
				}
				pf.shared = true
			case "--emit-c", "-emit-c":
				if !spec.allowEmitC {
					return pf, fmt.Errorf("%s: unknown flag %s", sub, arg)
				}
				pf.emitC = true
			case "--emit-asm", "-emit-asm":
				if !spec.allowEmitAsm {
					return pf, fmt.Errorf("%s: unknown flag %s", sub, arg)
				}
				pf.emitAsm = true
			case "--portable-c", "-portable-c":
				if !spec.allowPortableC {
					return pf, fmt.Errorf("%s: unknown flag %s", sub, arg)
				}
				pf.portableC = true
			case "--debug", "-debug":
				if !spec.allowDebug {
					return pf, fmt.Errorf("%s: unknown flag %s", sub, arg)
				}
				pf.debug = true
			case "--flutter", "-flutter":
				if !spec.allowFlutter {
					return pf, fmt.Errorf("%s: unknown flag %s", sub, arg)
				}
				pf.flutter = true
			case "-O0", "-O1", "-O2", "-O3", "-Os", "-Oz":
				if !spec.allowOpt {
					return pf, fmt.Errorf("%s: unknown flag %s", sub, arg)
				}
				pf.optLevel = arg
			default:
				return pf, fmt.Errorf("%s: unknown flag %s", sub, arg)
			}
			continue
		}

		positionals = append(positionals, arg)
	}

	if len(positionals) == 0 {
		return pf, fmt.Errorf("%s: missing input <file.slc | dir>", sub)
	}
	if len(positionals) > 1 {
		return pf, fmt.Errorf("%s: unexpected extra argument %q", sub, positionals[1])
	}
	pf.file = positionals[0]
	return pf, nil
}

func cmdCheck(args []string) int {
	pf, err := parseArgs("check", args, flagSpec{})
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	if pf.help {
		fmt.Fprintln(os.Stderr, "Usage: slc check <file.slc | dir>")
		return 0
	}

	res, err := driver.CheckFile(pf.file)
	if err != nil {
		reportError(res, err)
		return 1
	}
	reportWarnings(res)
	return 0
}

func cmdBuild(args []string) int {
	pf, err := parseArgs("build", args, flagSpec{
		allowOutput:    true,
		allowShared:    true,
		allowEmitC:     true,
		allowEmitAsm:   true,
		allowPortableC: true,
		allowDebug:     true,
		allowOpt:       true,
		allowTarget:    true,
		allowTargetCPU: true,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	if pf.help {
		fmt.Fprintln(os.Stderr, "Usage: slc build <file.slc | dir> [-o out] [--target native|wasm32|wasm32-wasi] [--target-cpu <cpu>] [--shared] [--emit-c] [--emit-asm] [--portable-c] [--debug] [-O0|-O2]")
		return 0
	}

	res, err := driver.BuildFile(pf.file, driver.BuildOptions{
		OutputPath: pf.outputPath,
		Shared:     pf.shared,
		EmitC:      pf.emitC,
		EmitAsm:    pf.emitAsm,
		PortableC:  pf.portableC,
		Debug:      pf.debug,
		OptLevel:   pf.optLevel,
		Target:     pf.target,
		TargetCPU:  pf.targetCPU,
	})
	if err != nil {
		reportError(res, err)
		return 1
	}
	reportWarnings(res)
	return 0
}

func splitRunArgs(args []string) (cliArgs, runArgs []string) {
	for i, arg := range args {
		if arg == "--" {
			return args[:i], args[i+1:]
		}
	}
	return args, nil
}

func cmdRun(args []string) int {
	cliArgs, runArgs := splitRunArgs(args)
	pf, err := parseArgs("run", cliArgs, flagSpec{
		allowDebug:     true,
		allowOpt:       true,
		allowTargetCPU: true,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	if pf.help {
		fmt.Fprintln(os.Stderr, "Usage: slc run <file.slc | dir> [--target-cpu <cpu>] [--debug] [-O0|-O2] [-- args...]")
		return 0
	}

	res, code, err := driver.RunFileWithOptions(pf.file, driver.RunOptions{
		OptLevel:  pf.optLevel,
		Debug:     pf.debug,
		TargetCPU: pf.targetCPU,
		Args:      runArgs,
	}, os.Stdout, os.Stderr)
	if err != nil {
		reportError(res, err)
		return 1
	}
	reportWarnings(res)
	return code
}

func cmdBindgen(args []string) int {
	pf, err := parseArgs("bindgen", args, flagSpec{
		allowOutput:  true,
		allowFlutter: true,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	if pf.help {
		fmt.Fprintln(os.Stderr, "Usage: slc bindgen --flutter <file.slc | dir> -o <outdir>")
		return 0
	}
	if !pf.flutter {
		fmt.Fprintln(os.Stderr, "error: bindgen: missing required --flutter flag")
		return 1
	}
	if pf.outputPath == "" {
		fmt.Fprintln(os.Stderr, "error: bindgen: missing required -o <outdir> flag")
		return 1
	}

	res, err := driver.BindgenFlutter(pf.file, pf.outputPath)
	if err != nil {
		reportError(res, err)
		return 1
	}
	reportWarnings(res)
	return 0
}

func reportWarnings(res *driver.Result) {
	if res == nil || res.Diags == nil || len(res.Diags.Items) == 0 {
		return
	}
	rendered := span.RenderAll(res.SourceMap, res.Diags)
	fmt.Fprint(os.Stderr, rendered)
	if !strings.HasSuffix(rendered, "\n") {
		fmt.Fprintln(os.Stderr)
	}
}

func reportError(res *driver.Result, err error) {
	if res != nil && res.Diags != nil && len(res.Diags.Items) > 0 {
		rendered := span.RenderAll(res.SourceMap, res.Diags)
		fmt.Fprint(os.Stderr, rendered)
		if !strings.HasSuffix(rendered, "\n") {
			fmt.Fprintln(os.Stderr)
		}
		if res.Diags.HasErrors() {
			return
		}
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
	}
}
