# `slc` Command-Line Manual

`slc` is the command-line driver for the self-hosted Silica compiler. It checks, formats, builds, runs, and generates FFI/WGSL bindings for Silica (`.slc`) programs.

## Synopsis

```sh
slc <subcommand> [options] <file.slc | dir>
slc --version | -v | version
slc --self-test
```

## Targets and Package Loading

Most subcommands accept a `<file.slc | dir>` target:

- **Single file**: loads that `.slc` file.
- **Directory**: loads every `*.slc` file directly inside the directory in lexicographical order as a single package (non-recursive).

Subcommands that perform type checking (`check`, `build`, `run`, `bindgen`) also resolve `import` declarations transitively:

- `std.alu`, `std.list`, `std.text`, `std.thread` and `std.gpu` resolve to `stdlib/alu`, `stdlib/list`, `stdlib/text`, `stdlib/thread` and `stdlib/gpu`, searched in this order:
  1. `./stdlib/<sub>`
  2. `<exe_dir>/../stdlib/<sub>`
  3. `<exe_dir>/stdlib/<sub>`
  4. `../stdlib/<sub>`
- Any other import path `a.b` resolves to `<target_dir>/a/b` relative to the parent directory of `<file.slc | dir>`.

---

## Subcommands

### `slc check`

Parse, resolve imports, and run full static analysis (types, generics, pattern exhaustiveness, borrow/move/view/thread/`@linear` checking) without generating code or invoking Clang.

```sh
slc check <file.slc | dir>
```

On success, prints a summary to stdout:

```text
checked <N> file(s), <N> struct(s), <N> enum(s), <N> fn(s)
```

Warnings are printed to stderr without failing the command. Errors are printed to stderr and exit with status `1`.

---

### `slc build`

Compile a Silica file or package into a native executable, shared library, WebAssembly module, C source file, or assembly file.

```sh
slc build <file.slc | dir> [options]
```

#### Options

| Option | Alias | Description |
| :--- | :--- | :--- |
| `-o <path>` | `--output <path>` | Output file path. See default naming below. |
| `--target <triple>` | `--target=<triple>` | Target platform: `native` (default), `wasm32` (`wasm32-unknown-unknown`), `wasm32-webgpu`, or `wasm32-wasi` (`wasm32-wasip1`). |
| `--target-cpu <cpu>` | `--target-cpu=<cpu>` | Target CPU architecture. Passes `-march=<cpu>` on native targets and `-mcpu=<cpu>` on WebAssembly targets. |
| `--shared` | `-shared` | Build a native shared library (`-shared -fPIC -DSLC_SHARED_LIB`). Ignored for WebAssembly targets. |
| `--emit-c` | `-emit-c` | Write generated C source and stop without invoking Clang. |
| `--emit-asm` | `-emit-asm` | Emit assembly (`clang -S`) instead of linking. |
| `--portable-c` | `-portable-c` | Emit portable C compatible with both Clang and GCC (`gnu11`) instead of Clang C23 extensions (`musttail`, `preserve_none`, `ext_vector_type`). Typically combined with `--emit-c`. |
| `--debug` | `-debug` | Enable debug mode: defaults optimization to `-O0`, adds `-DSLC_DEBUG -g`, enables runtime safety checks with `file:line` diagnostics (array/slice bounds, integer division/remainder by zero and signed overflow, `NULL` pointer dereference, `debugAssert`/`debugAssertEq`, unreachable traps), and enables ASan/UBSan (`-fsanitize=address,undefined -fno-sanitize-recover=all`) on native executables. |
| `-O0`, `-O1`, `-O2`, `-O3` | — | Optimization level passed to Clang. Defaults to `-O2` (or `-O0` when `--debug` is set and no `-O*` flag is given). |

#### Default Output Path

When `-o` is omitted, the output name is derived from the stem of `<file.slc | dir>`:

| Mode | Default Output |
| :--- | :--- |
| Native executable | `<stem>` |
| `--emit-c` | `<stem>.c` |
| `--shared` | `<stem>.so` |
| `--emit-asm` | `<stem>.s` |
| WebAssembly (`wasm32*`) | `<stem>.wasm` |

#### Backend and Target Notes

- **Native builds** invoke `/usr/bin/clang -std=c23` (Clang 18 or later) and link `-lm -pthread`. Non-debug, non-shared executables also pass `-fno-asynchronous-unwind-tables`.
- **`wasm32` / `wasm32-webgpu`** compile as freestanding reactor modules (`--target=wasm32 -nostdlib -msimd128 -mtail-call -mbulk-memory -Wl,--no-entry -Wl,--export-dynamic -Wl,--allow-undefined`).
- **`wasm32-webgpu`** additionally writes the JavaScript WebGPU host bridge next to the output file (e.g. `app.webgpu.mjs` for `app.wasm` or `app.c`) for all builds except `--emit-asm`.
- **`wasm32-wasi`** compiles with `--target=wasm32-wasi -msimd128 -mtail-call -mbulk-memory`.
- **`std.thread`** is only supported on native targets; building a threaded program for any `wasm32*` target fails with an error.
- **Cross-platform builds (Windows, macOS, iOS, Android)**: emit portable C with `slc build --emit-c --portable-c <target> -o out.c` and compile `out.c` with the target's Clang or GCC toolchain. See [Compiler Architecture](ARCHITECTURE.md#compilers-for-each-target) for details.

#### Examples

```sh
# Build an optimized native binary
slc build examples/mini_lang -o mini_lang

# Build with ASan/UBSan and runtime bounds checks
slc build --debug examples/mini_lang -o mini_lang_dbg

# Build a shared library for Dart/Flutter FFI
slc build --shared examples/sm83/sm83.slc -o libsm83.so

# Emit portable C for cross-compilation or bootstrapping
slc build --emit-c --portable-c self -o bootstrap/slc_boot.c

# Build a WebAssembly + WebGPU module and its .webgpu.mjs host bridge
slc build --target=wasm32-webgpu tests/wasm/webgpu.slc -o dist/app.wasm
```

---

### `slc run`

Compile a native executable to a temporary file (`/tmp/slc_run_<pid>`), execute it, remove the temporary binary, and propagate its exit status.

```sh
slc run <file.slc | dir> [options] [-- args...]
```

#### Options

| Option | Alias | Description |
| :--- | :--- | :--- |
| `--target-cpu <cpu>` | `--target-cpu=<cpu>` | Pass `-march=<cpu>` to Clang. |
| `--debug` | `-debug` | Enable debug mode (`-O0`, `-g`, runtime safety checks, ASan/UBSan). |
| `-O0`, `-O1`, `-O2`, `-O3` | — | Optimization level (default `-O2`, or `-O0` with `--debug`). |
| `-- <args...>` | — | Forward all following arguments to the compiled program (`os.argc` / `os.argv`). |

#### Examples

```sh
slc run examples/mini_lang
slc run --debug examples/mini_lang
slc run my_tool.slc -- --input data.bin
```

---

### `slc fmt`

Format one or more `.slc` files or directories (all `*.slc` directly inside each directory) in place using Silica's canonical formatting rules (see [Grammar](GRAMMAR.md#8-formatter)).

```sh
slc fmt <file.slc | dir>...
```

- Takes no options.
- Files are only rewritten when formatting produces a change.
- If a file has syntax errors, it is left untouched, diagnostics are printed to stderr, remaining inputs are still processed, and `slc fmt` exits with status `1`.

---

### `slc bindgen`

Generate C, Dart/Flutter FFI, or WGSL bindings from `@repr(c)` / `@gpuLayout(...)` structs and `@export(...)` functions.

```sh
slc bindgen [--c | --dart | --wgsl] [-o <out>] <file.slc | dir>
```

#### Options

| Option | Description |
| :--- | :--- |
| `--c` | Emit a C header (`#pragma once`, `extern "C"`). Default when no mode flag is given. |
| `--dart` | Emit Dart `dart:ffi` bindings. |
| `--wgsl` | Emit WGSL struct definitions for `@gpuLayout` types. |
| `-o <out>` | Write output to `<out>` instead of stdout. |

#### Examples

```sh
slc bindgen --c examples/sm83/sm83.slc -o sm83.h
slc bindgen --dart examples/sm83/sm83.slc -o sm83_bindings.dart
slc bindgen --wgsl examples/boids_flutter/boids.slc
```

---

### Diagnostic & Utility Subcommands

#### `slc lsp`

Run the language server on the standard input and output. Editors start it; [`editors/vscode`](../editors/vscode/) is the extension for VS Code.

```sh
slc lsp
```

---

### `slc --version`

Print the compiler version (aliases: `-v`, `version`).

```sh
slc --version
# => slc v0.8.0
```

#### `slc lex`

Tokenize a file or directory without resolving imports, and print file and token counts.

```sh
slc lex <file.slc | dir>
# => lexed <N> file(s), <N> token(s)
```

#### `slc parse`

Tokenize and parse a file or directory without resolving imports, and print file, declaration, and expression counts.

```sh
slc parse <file.slc | dir>
# => parsed <N> file(s), <N> decl(s), <N> expr(s)
```

#### `slc --self-test`

Run the built-in compiler self-tests covering the lexer, parser, type checker, and C code generator.

```sh
slc --self-test
```

---

## Exit Codes

| Code | Meaning |
| :--- | :--- |
| `0` | Success (for `slc run`, the compiled program exited with `0`). |
| `1` | Invalid CLI usage, file I/O failure, compiler diagnostic error, or unsupported target combination. |
| Non-zero | For `slc build` / `slc run`, the exit code returned by Clang or by the executed program. |
