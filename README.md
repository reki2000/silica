# Silica

**Silica** (`.slc`, CLI `slc`) is a statically typed, memory-safe systems and emulator programming language with clean, minimal syntax, deterministic C23 and portable-C code generation, first-class Flutter/Dart FFI integration, and a self-hosted C-bootstrapped compiler.

## Key Features

- **Hardware-close performance** — No GC, implicit heap allocations, or hidden dynamic dispatch. Built-in arbitrary-width integers (`u1`..`u64`, `i2`..`i64`, wrapping by default), explicit endian types (`u16le`..`u64be`), SIMD vectors (`u8x16`..`f64x2`), auto-packed `bitstruct`s, exhaustive `bits(...)` decoders, `@state` binary serialization, and `@interp` / `become` tail-call dispatch.
- **Memory safety without lifetime annotations** — Value ownership, explicit `mut` / `move` modes, deterministic recursive `drop` and LIFO `defer`, `@linear` resources, non-escaping capturing closures (`|x| ...`), and explicit copies (`.clone`, `copyFrom`, `copyWithin`).
- **Disjoint `view` borrowing** — Split a composite struct (e.g. `Pocket8`) into non-overlapping subsystem `view`s (`view CpuBus of Pocket8`) with compile-time exclusivity checking, alongside second-class slices (`splitAtMut`, `swapAt`, `.asU16le`..`.asU64beMut`).
- **Low-boilerplate syntax** — Unified `if` branching (`pat => expr`, `pat if guard => expr`, `cond => expr`, `_ => expr`), flattened `T | E` + `None` unions with niche optimization (`u31 | None` = 4B), transparent `type` aliases, `struct` destructuring & field defaults (`..` / `..base`), named tuples, `is Pattern && ...` bindings, `[T, N usize]` generics, 6 string literal forms (`r"..."`, `"""..."""`, `f"""..."""`) with zero-alloc `out.push(f"...")` fusion, labeled loops, and `..` cascades.
- **Structured concurrency & FFI** — `std.thread` (`spawn`, `thread.scope`, `Pipe[T]`, `Latch[T]`), explicit `unsafe` blocks for raw pointers / `extern "C"` / `asm(...)`, `@export(flutter)` / `slc bindgen` (C, Dart/Flutter, WGSL), and `wasm32` / `std.gpu` targets.
- **Self-hosted compiler** — The self-hosted compiler in [`self/`](self/) reaches a byte-for-byte fixed point (`slc1 == slc2`) and bootstraps from [`bootstrap/slc_boot.c`](bootstrap/slc_boot.c) using Clang or GCC alone.

## Example

Based on [`examples/sm83/sm83.slc`](examples/sm83/sm83.slc):

```silica
package sm83

import std.alu

bitstruct Flags: u8 {
    z: u1
    n: u1
    h: u1
    c: u1
    _: u4 = 0
}

struct Sm83 {
    a: u8
    f: Flags
    pc: u16
}

struct Pocket8 {
    cpu: Sm83
    ram: [65536]u8
}

interface Bus {
    fn read8(addr: u16) u8
    mut fn write8(addr: u16, val: u8)
}

// Exposes only `ram`, disjoint from `pm.cpu`
view CpuBus of Pocket8 {
    mut ram
}

impl Bus for CpuBus {
    fn read8(addr: u16) u8 = ram[addr]
    mut fn write8(addr: u16, val: u8) { ram[addr] = val }
}

impl Sm83 {
    mut fn step(mut bus: Bus) u32 {
        let op = bus.read8(pc)
        pc += 1
        if op {
            bits(00, dst: u3, 110) => {
                let imm = bus.read8(pc)
                pc += 1
                bus.write8(dst.u16, imm)
                8
            }
            bits(10_000, src: u3) => {
                let v = bus.read8(src.u16)
                let r = alu.addU8(a, v, 0)
                a = r.val
                f ..z = r.z ..n = 0 ..h = r.h ..c = r.c
                4
            }
            _ => 4
        }
    }
}

pub fn tick(mut pm: Pocket8) u32 = pm.cpu.step(mut pm)
```

## Quick Start

Requires `clang` (or `gcc` for bootstrapping) and `make`:

```sh
make build                # Bootstraps and produces bin/slc
make CC=clang bootstrap   # Bootstrap with Clang and verify fixed point
make CC=gcc bootstrap     # Bootstrap with GCC and verify fixed point
make test                 # Run the full self-hosted test suite
make test-selfhost-debug  # Run the full suite with ASan/UBSan + bounds checks
```

`make bootstrap` compiles `bootstrap/slc_boot.c` into `bin/slc0`, builds `bin/slc1` and `bin/slc2` from [`self/`](self/), and verifies byte-for-byte convergence between `bin/s2_port.c` and `bin/s3_port.c` (with 0 C warnings). Run `make update-bootstrap` only when you want to refresh the checked-in `bootstrap/slc_boot.c` snapshot, and `make clean-bootstrap` to remove generated bootstrap artifacts.

> Note: Building target programs via `slc build` / `slc run` invokes `/usr/bin/clang -std=c23` (Clang 18 or later).

## Install

The [releases](https://github.com/reki2000/silica/releases) have the compiler for Linux, macOS and Windows, and the VS Code extension. [`editors/vscode`](editors/vscode/README.md) describes the extension.

To release version `X.Y.Z`, set it in `self/version.slc` and `editors/vscode/package.json` and merge the change into `main`. CI then runs the tests, generates the verified portable C from `self/`, publishes the release, and makes the tag `vX.Y.Z`.

## CLI Overview

```sh
slc check <file.slc | dir>
slc build <file.slc | dir> [-o out] [--emit-c] [--portable-c] [--debug] [-O0|-O1|-O2|-O3]
slc run <file.slc | dir> [--debug] [-O0|-O2] [-- args...]
slc fmt <file.slc | dir>...
slc bindgen --c|--dart|--wgsl <file.slc | dir>
slc lsp                                   # language server on standard input and output
slc --version
```

- `fmt`: formats `.slc` files in place with Silica's canonical style.
- `--debug`: builds with `-O0 -g`, enables runtime safety checks with `file:line` diagnostics (array/slice bounds, `/` & `%` zero-div and signed overflow, `NULL` pointer checks, `debugAssert` / `debugAssertEq`, unreachable traps), and enables ASan/UBSan on native executables.

See the [`slc` CLI Manual](docs/CLI.md) for all subcommands, flags, targets, and exit codes.

## Examples

| Example | Description |
| :--- | :--- |
| [`examples/sm83/`](examples/sm83/) | `Pocket8` (SM83 8-bit handheld) CPU core with `bitstruct`, `view`, `bits(...)`, `std.alu`, `@export(flutter)`, and Dart FFI host ([`dart_host/`](examples/sm83/dart_host/)) |
| [`examples/boids_flutter/`](examples/boids_flutter/) | 16k-particle 2D Boids flock: spatial hash grid + 4-thread `thread.scope` physics in Silica, uploaded via `std.gpu` `Ring` for GPU trail/splat rendering into a Flutter external `Texture` |
| [`examples/mini_lang/`](examples/mini_lang/) | Multi-file mini language lexer/AST/evaluator using `struct` + `type` unions, `List[T]`, `Map[K, V]`, and `String` |
| [`examples/jit_vm/`](examples/jit_vm/) | Bytecode-to-IR peephole JIT compiler (instruction fusion & immediate folding) with `@interp` / `become` tail-call dispatch |

```sh
./bin/slc run examples/mini_lang
./bin/slc run examples/jit_vm
./bin/slc run examples/sm83/sm83.slc
```

## Documentation

- [Migration Guide: v0.7 to v0.8](docs/MIGRATION_0.7_TO_0.8.md) — Breaking changes, before/after examples, and new features in v0.8.
- [LLM Coding Guide](docs/LLM_GUIDE.md) — Compact (~3.5k-token) reference for AI agents writing idiomatic Silica code.
- [CLI Manual](docs/CLI.md) — Complete reference for `slc` subcommands, build targets, options, and exit codes.
- [Language Guide](docs/LANGUAGE.md) — Complete reference for Silica syntax, types, control flow, ownership, low-level features, and diagnostics.
- [Grammar](docs/GRAMMAR.md) — The complete EBNF, line rules, and the format of `slc fmt`.
- [Compiler Architecture](docs/ARCHITECTURE.md) — Self-hosted compiler design, flat-arena IR, C23 / `--portable-c` backend, C bootstrap, and Flutter FFI workflow.

## License

Licensed under the [MIT License](LICENSE).
