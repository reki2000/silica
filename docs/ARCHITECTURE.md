# Silica Compiler Architecture

This document describes the layout, compilation pipeline, determinism guarantees, code generation backends, zero-Go bootstrap process, and Flutter FFI workflow of the Silica compiler.

## 1. Repository Layout

| Path | Description |
| :--- | :--- |
| `cmd/slc/` | CLI entry point for the Stage 0 Go compiler (`slc`) |
| `internal/` | Stage 0 Go compiler packages (`span`, `lexer`, `ast`, `parser`, `pat`, `hir`, `borrowck`, `codegen`, `bindgen`, `driver`, `format`) — standard library only, zero external dependencies |
| `self/` | Stage 1 self-hosted compiler written in Silica (`package slc`, 10 files). `version.slc` is the only place that holds the version |
| `bootstrap/slc_boot.c` | Frozen portable C snapshot emitted from the verified fixed-point compiler (~1.6 MB / 23,388 lines) |
| `examples/` | Reference programs (`sm83` + Dart FFI host, `mini_psp`, `mini_lang`, `interp/threaded.slc`) |
| `tests/` | End-to-end Go test suite including `TestSelfHostFixedPoint` |
| `docs/` | Language guide, grammar, architecture guide, and compiler contracts |
| `Makefile` | Targets for `stage0`, `bootstrap`, `clean-bootstrap`, and `test` |

## 2. Two-Stage Compiler Architecture

Silica currently maintains two compiler implementations:

- **Stage 0 (Go reference compiler, `cmd/slc` + `internal/`)**: Implements the full compiler pipeline including 64-bit ternary hypercube pattern verification (`internal/pat`), borrow/view/move checking (`internal/borrowck`), C23 / `--portable-c` code generation (`internal/codegen`), and Flutter/Dart binding generation (`internal/bindgen`).
- **Stage 1 (Self-hosted compiler, `self/`)**: Implements `span`, `token`, `lexer`, `ast`, `parser`, `types`, `checker`, `codegen`, and `main` in Silica itself. It compiles itself to a byte-for-byte fixed point (`slc1 == slc2`) and builds/runs real multi-file Silica programs (`examples/mini_lang`, `examples/mini_psp`).
- **Stage 2 (Planned)**: Port the remaining three Stage 0 subsystems (`pat.slc`, `borrowck.slc`, `bindgen.slc`) into `self/` so the self-hosted compiler achieves full feature parity with Stage 0.

## 3. Flat-Arena IR & Determinism

To satisfy Silica's value-ownership model without recursive value structs or heap churn per AST node, the self-hosted compiler uses flat arena pools in `self/ast.slc` and `self/checker.slc`:

- Optional child references use the sentinel `NO_ID` (`0xFFFFFFFF`).
- Variable-length child lists are collected locally and appended contiguously into `u32_pool` via `ast.commit_u32s(...)`.
- Tokens store only `(file_id, start, end)` byte offsets into `SourceMap.files[file_id].src` (zero heap allocation per token).
- `CheckedProg` stores 1-to-1 side tables (`expr_types`, `expr_res`, `stmt_types`, `stmt_aux`, `case_res`) alongside interned `TypeArena` entries (`mangles` + `intern Map[String, u32]`).

**Fixed-point determinism rules**:
- `Map` buckets are **never** iterated directly during checking or code generation. Every symbol table, type registry, constant table, and function table keeps a parallel insertion-ordered `List[...]`.
- Directory loading relies on `os.list_dir`, which returns entries sorted lexicographically (excluding `.` and `..`).
- `self/codegen.slc` walks type IDs (`0..<prog.types.infos.len`) and declaration lists strictly in insertion order, guaranteeing `diff(slc1, slc2) == 0` on both C23 and `--portable-c` outputs.

## 4. C23 Backend & `--portable-c` Mode

Silica emits readable C source rather than custom machine code or LLVM IR, letting Clang and GCC handle register allocation, instruction selection, and platform ABIs.

| Feature | C23 Mode (default) | `--portable-c` Mode |
| :--- | :--- | :--- |
| Target compiler | Clang C23 (`/usr/bin/clang -std=c23`) | Clang C23 and GCC `gnu11` |
| `@interp` / `become` | `__attribute__((preserve_none))` + `__attribute__((musttail))` | Plain `return` |
| SIMD vectors | `ext_vector_type(N)` | GCC `vector_size` + portable splat helper |
| Constants & attributes | `static constexpr` / C23 attributes | `static const` + portable `SLC_*` macros |

Ownership lowering emits deterministic `slc_drop_<Type>` and `slc_take_<Type>` helpers for every type where `needs_drop` is true. Owned locals are dropped in reverse scope order on block exit, `return`, `break`, and `continue`, while owned rvalues passed by read-only borrow are captured in temporary-cleanup statement expressions. The self-hosted compiler passes Clang `-std=c23 -Wall -Wextra -Werror -Wno-unused-parameter -Wno-unused-function -fsanitize=address,undefined` (ASan, LSan, UBSan) with zero warnings, zero leaks, zero use-after-free errors, and zero UB.

## 5. Zero-Go Bootstrap Process

`bootstrap/slc_boot.c` is frozen from the verified `--portable-c` output of the self-hosted compiler. Users without Go can bootstrap Silica using only a C compiler and `make`:

```text
bootstrap/slc_boot.c
   │  $(CC) -std=gnu11 -O2 ...
   ▼
bin/slc0
   │  build --emit-c --portable-c self  ──► bin/s1_port.c  (must equal bootstrap/slc_boot.c)
   │  build self                        ──► bin/slc1
   ▼
bin/slc1
   │  build --emit-c --portable-c self  ──► bin/s2_port.c  (must equal bin/s1_port.c)
   │  build self                        ──► bin/slc2
```

Both `make CC=clang bootstrap` and `make CC=gcc bootstrap` pass both byte-for-byte `diff` checks.

## 6. Dart & Flutter FFI Workflow

For emulator cores embedded in Flutter applications, Silica separates the high-performance core from the UI layer:

1. Mark structs crossing the ABI with `@repr(c)` and exported functions with `@export(flutter)`.
2. Generate bindings with the Stage 0 compiler:
   ```sh
   slc bindgen --flutter examples/sm83/sm83.slc -o examples/sm83/dart_host
   ```
   This writes:
   - A C header (`sm83.h`)
   - Pure `dart:ffi` bindings with an explicit disposable handle wrapper (`sm83_bindings.dart`)
   - A Flutter Native Assets build hook (`hook/build.dart`)
3. Build the shared library directly with `slc build --shared examples/sm83/sm83.slc -o libsm83.so` (which defines `-DSLC_SHARED_LIB` and compiles with `-fPIC`), and load it from Dart/Flutter (see [`examples/sm83/dart_host/main.dart`](../examples/sm83/dart_host/main.dart)).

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

Run the full test suite with:

```sh
make test   # go test -p 1 ./...
```

Package parallelism is pinned to `-p 1` because both `internal/driver` and `tests` execute `examples/mini_lang`, which writes to a shared temporary binary path.

`TestSyntaxParity` runs the programs of `tests/syntax/` through both parsers, `TestRunSyntax` runs `tests/run/`, and `TestRepositoryIsFormatted` in `internal/format` fails when a `.slc` file is not in the format of `slc fmt`.

`TestSelfHostFixedPoint` in `tests/e2e_test.go` verifies:
- Stage 0 -> Stage 1 -> Stage 2 compilation and `SLC1_WAVE4_SELF_TEST_OK`
- Byte-for-byte equality of `s1_c23.c == s2_c23.c`, `s1_port.c == s2_port.c`, and `s2_port.c == bootstrap/slc_boot.c`
- Zero-Go bootstrap using both `clang` (`-Werror`) and `gcc` (when installed)
- Execution of `examples/mini_lang` (`25`, `MINI_LANG_OK`) and `examples/mini_psp` (`MINI_PSP_OK`) via `slc2`
