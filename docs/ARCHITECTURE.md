# Silica Compiler Architecture

This document describes the layout, compilation pipeline, determinism guarantees, code generation backends, C bootstrap process, and Flutter FFI workflow of the self-hosted Silica compiler (`slc`).

## 1. Repository Layout

| Path | Description |
| :--- | :--- |
| `self/` | Self-hosted compiler written in Silica (`package slc`, 18 files: `span`, `token`, `lexer`, `ast`, `parser`, `pat`, `types`, `checker`, `validate`, `borrowck`, `codegen`, `bindgen`, `format`, `json`, `lsp`, `lsp_query`, `version`, `main`). `version.slc` is the single source of truth for the compiler version |
| `bootstrap/slc_boot.c` | Frozen portable C snapshot emitted from the verified fixed-point compiler |
| `stdlib/` | Built-in standard libraries (`stdlib/alu/`, `stdlib/list/`, `stdlib/text/`, `stdlib/thread/` with C pthread runtime, `stdlib/gpu/`) |
| `examples/` | Reference programs (`sm83` + Dart FFI host, `boids_flutter`, `mini_lang`, `jit_vm`) |
| `tests/` | Syntax (`tests/syntax/`), checker (`tests/check/`), runnable (`tests/run/`), and diagnostic UI (`tests/ui/`) test suites |
| `scripts/` | Self-hosted test runner (`scripts/test-selfhost.sh`) |
| `docs/` | LLM guide, CLI manual, language guide, grammar, and compiler architecture guide |
| `Makefile` | Targets for `build`, `bootstrap`, `clean-bootstrap`, `test`, and `test-selfhost-debug` |

## 2. Compiler Pipeline

The compiler in `self/` implements the complete pipeline in Silica:

- **Frontend (`span`, `token`, `lexer`, `ast`, `parser`)**: Lexing, recursive-descent parsing, naming convention enforcement (`E0101`), and flat-arena AST construction.
- **Static Analysis (`types`, `checker`, `pat`, `borrowck`)**: Type inference, generic monomorphization, interface/view resolution, 64-bit ternary hypercube pattern verification (`E0401`/`E0409`/`E0410`), and borrow/move/view/thread/`@linear` checking (`E0301`–`E0315`).
- **Backends & Tooling (`codegen`, `bindgen`, `format`, `main`)**: C23 and `--portable-c` code generation, C/Dart/WGSL binding generation (`slc bindgen`), canonical formatting (`slc fmt`), and CLI driver.
- **Language Server (`lsp`, `lsp_query`, `json`)**: `slc lsp` checks the package of an open file after each change, and answers hover, definition, completion, outline, and formatting requests from the AST and the type tables. The checker must not stop on a program with syntax errors. [`editors/vscode`](../editors/vscode) has the client.

## 3. Flat-Arena IR & Determinism

To satisfy Silica's value-ownership model without recursive value structs or heap churn per AST node, the compiler uses flat arena pools in `self/ast.slc` and `self/checker.slc`:

- Optional child references use the sentinel `NO_ID` (`0xFFFFFFFF`).
- Variable-length child lists are collected locally and appended contiguously into `u32Pool` via `ast.commitU32s(...)`.
- Tokens store only `(fileId, start, end)` byte offsets into `SourceMap.files[fileId].src` (zero heap allocation per token).
- `CheckedProg` stores 1-to-1 side tables (`exprTypes`, `exprRes`, `stmtTypes`, `stmtAux`, `caseRes`) alongside interned `TypeArena` entries (`mangles` + `intern: Map[String, u32]`).

**Fixed-point determinism rules**:
- `Map` buckets are **never** iterated directly during checking or code generation. Every symbol table, type registry, constant table, and function table keeps a parallel insertion-ordered `List[...]`.
- Directory loading relies on `os.listDir`, which returns entries sorted lexicographically (excluding `.` and `..`).
- `self/codegen.slc` walks type IDs (`0..<prog.types.infos.len`) and declaration lists strictly in insertion order, guaranteeing `diff(slc1, slc2) == 0` on both C23 and `--portable-c` outputs.

## 4. C23 Backend & `--portable-c` Mode

Silica emits readable C source rather than custom machine code or LLVM IR, letting Clang and GCC handle register allocation, instruction selection, and platform ABIs.

| Feature | C23 Mode (default) | `--portable-c` Mode |
| :--- | :--- | :--- |
| Target compiler | Clang C23 (`/usr/bin/clang -std=c23`), Clang 18 or later | Clang C23 and GCC `gnu11` |
| `@interp` / `become` | `__attribute__((preserve_none))` + `__attribute__((musttail))` | Plain `return` |
| SIMD vectors | `ext_vector_type(N)` | GCC `vector_size` + portable splat helper |
| Constants & attributes | `static constexpr` (`static const` on Clang 18) / C23 attributes | `static const` + portable `SLC_*` macros |

Ownership lowering emits deterministic `slc_drop_<Type>` and `slc_take_<Type>` helpers for every type where `needsDrop` is true. Owned locals are dropped in reverse scope order on block exit, `return`, `break`, and `continue`, while owned rvalues passed by read-only borrow are captured in temporary-cleanup statement expressions. The compiler passes Clang `-std=c23 -Wall -Wextra -Werror -Wno-unused-parameter -Wno-unused-function -fsanitize=address,undefined` (ASan, LSan, UBSan) with zero warnings, zero leaks, zero use-after-free errors, and zero UB.

## 5. C Bootstrap Process

`bootstrap/slc_boot.c` is a periodic `--portable-c` snapshot of the self-hosted compiler. Building Silica requires only a C compiler (`clang` or `gcc`) and `make`:

```text
bootstrap/slc_boot.c
   │  $(CC) -std=gnu11 -O2 ...
   ▼
bin/slc0
   │  build self                        ──► bin/slc1
   ▼
bin/slc1
   │  build --emit-c --portable-c self  ──► bin/s2_port.c
   │  build self                        ──► bin/slc2
   ▼
bin/slc2
   │  build --emit-c --portable-c self  ──► bin/s3_port.c  (must equal bin/s2_port.c)
```

Both `make CC=clang bootstrap` and `make CC=gcc bootstrap` verify the byte-for-byte `diff` between `bin/s2_port.c` and `bin/s3_port.c` and compile `bin/s2_port.c` with zero C warnings. Routine commits to `self/` do not need to touch `bootstrap/slc_boot.c`; run `make update-bootstrap` only when refreshing the snapshot.

## 6. Dart & Flutter FFI Workflow

For emulator cores or GPU compute modules embedded in Flutter applications, Silica separates the high-performance core from the UI layer:

1. Mark structs crossing the ABI with `@repr(c)` (and `@gpuLayout(...)` for WGSL uniforms/storage) and exported functions with `@export(flutter)`.
2. Generate bindings with `slc bindgen`:
   ```sh
   slc bindgen --c examples/sm83/sm83.slc
   slc bindgen --dart examples/sm83/sm83.slc
   slc bindgen --wgsl examples/boids_flutter/boids.slc
   ```
3. Build the shared library directly with `slc build --shared examples/sm83/sm83.slc -o libsm83.so` (which defines `-DSLC_SHARED_LIB` and compiles with `-fPIC`), and load it from Dart/Flutter (see [`examples/sm83/dart_host/main.dart`](../examples/sm83/dart_host/main.dart) and [`examples/boids_flutter/main.dart`](../examples/boids_flutter/main.dart)).

### Compilers for each target

`slc build --emit-c --portable-c` writes one C file for every target. These compilers build it as a shared library:

| Target | Compiler |
| :--- | :--- |
| Linux | Clang or GCC |
| Android | Clang of the NDK |
| macOS, iOS | Clang of Xcode |
| Windows | Clang with the MSVC libraries: `clang --target=x86_64-pc-windows-msvc -std=gnu11 -O2 -shared` |

MSVC (`cl.exe`) does not work, and the generated C stops with an `#error`. Expressions such as `if` become statement expressions, and vector types become `vector_size` types. MSVC has neither of them. Clang for Windows uses the headers, the libraries and the linker of the installed Visual Studio, so the library links with code from MSVC. Install it as the "C++ Clang Compiler for Windows" component of Visual Studio or from the LLVM releases.

On Windows an exported function is marked with `__declspec(dllexport)`. On iOS `os.exec` always returns -1, because the SDK does not allow `system()`.

## 7. Testing & Verification

Run the full self-hosted test suite with:

```sh
make test                 # Full suite via scripts/test-selfhost.sh
make test-selfhost-debug  # Same suite compiled with ASan/UBSan + runtime bounds checks
```

`scripts/test-selfhost.sh` verifies:
- Compiler `--self-test`
- Syntax corpus (`tests/syntax/ok.txt` and `tests/syntax/err.txt`)
- Checker corpus (`tests/check/ok.txt` and `tests/check/err.txt`, with the error codes of each program)
- Traps of debug builds (`tests/run/traps.txt`)
- Programs that move owned values, under ASan/UBSan
- All runnable programs in `tests/run/` (including packages, borrowing, threads, closures, and generics)
- All diagnostic UI fixtures in `tests/ui/` (`E0201`–`E0412`)
- CLI tools (`--version`, `fmt`, `bindgen --c/--dart/--wgsl`)
- Reference examples (`examples/mini_lang`, `examples/jit_vm`, `examples/sm83/sm83.slc`)
