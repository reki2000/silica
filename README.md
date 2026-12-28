# Silica

**Silica** (`.slc`, CLI `slc`) is a statically typed, memory-safe systems and emulator programming language with clean, minimal syntax, deterministic C23 and portable-C code generation, first-class Flutter/Dart FFI integration, and a self-hosted C-bootstrapped compiler.

## Key Features

- **Hardware-close performance** — No GC, implicit heap allocations, or hidden dynamic dispatch. Built-in arbitrary-width integers (`u1`..`u64`, `i2`..`i64`, wrapping by default), explicit endian types (`u16le`..`u64be`), SIMD vectors (`u8x16`..`f64x2`), auto-packed `bitstruct`s, exhaustive `bits(...)` decoders, `@state` binary serialization, and `@interp` / `become` tail-call dispatch.
- **Memory safety without lifetime annotations** — Value ownership, explicit `mut` / `move` modes, deterministic recursive `drop` and LIFO `defer`, `@linear` resources, non-escaping capturing closures (`|x| ...`), and explicit copies (`.clone`, `copyFrom`, `copyWithin`).
- **Disjoint `view` borrowing** — Split a composite struct (e.g. `Pocket8`) into non-overlapping subsystem `view`s (`view CpuBus of Pocket8`) with compile-time exclusivity checking, alongside second-class slices (`splitAtMut`, `swapAt`, `.as_u16le`..`.as_u64be_mut`).
- **Low-boilerplate syntax** — Unified `if` branching (`pat => expr`, `cond => expr`, `_ => expr`), flattened `T | E` + `None` unions with flow-sensitive narrowing and `?` / `??`, `[T, N usize]` generics, optional semicolons, implicit `self.` access, `()` omission on reads, f-strings, and `..` cascades.
- **Structured concurrency & FFI** — `std.thread` (`spawn`, `thread.scope`, `Pipe[T]`, `Latch[T]`), explicit `unsafe` blocks for raw pointers / `extern "C"` / `asm(...)`, `@export(flutter)` / `slc bindgen` (C, Dart/Flutter, WGSL), and `wasm32` / `std.gpu` targets.
- **Self-hosted compiler** — The self-hosted compiler in [`self/`](self/) reaches a byte-for-byte fixed point (`slc1 == slc2`) and bootstraps from [`bootstrap/slc_boot.c`](bootstrap/slc_boot.c) using Clang or GCC alone.

## Example

Based on [`examples/sm83/sm83.slc`](examples/sm83/sm83.slc):

```silica
package sm83

bitstruct Flags : u8 {
    z u1
    n u1
    h u1
    c u1
    _ u4 = 0
}

struct Sm83 {
    a u8
    f Flags
    pc u16
}

struct Pocket8 {
    cpu Sm83
    ram [65536]u8
}

interface Bus {
    fn read8(addr u16) u8
    mut fn write8(addr u16, val u8)
}

// Exposes only `ram`, disjoint from `pm.cpu`
view CpuBus of Pocket8 {
    mut ram
}

impl Bus for CpuBus {
    fn read8(addr u16) u8 = self.ram[addr]
    mut fn write8(addr u16, val u8) { self.ram[addr] = val }
}

impl Sm83 {
    mut fn step(mut bus Bus) u32 {
        let op = bus.read8(pc)
        pc += 1
        if op {
        bits(00, dst u3, 110) => {
            let imm = bus.read8(pc)
            pc += 1
            bus.write8(dst.u16, imm)
            8
        }
        bits(10_000, src u3) => {
            let v = bus.read8(src.u16)
            let r = a.aluAdd(v, 0)
            a = r.val
            f ..z = r.z ..n = 0 ..h = r.h ..c = r.c
            4
        }
        _ => 4
        }
    }
}

pub fn tick(mut pm Pocket8) u32 = pm.cpu.step(mut pm)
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

`make bootstrap` compiles `bootstrap/slc_boot.c` into `bin/slc0`, builds `bin/slc1` and `bin/slc2` from [`self/`](self/), and verifies byte-for-byte convergence across `bootstrap/slc_boot.c`, `bin/s1_port.c`, and `bin/s2_port.c`. Run `make clean-bootstrap` to remove generated bootstrap artifacts.

> Note: Building target programs via `slc build` / `slc run` invokes `/usr/bin/clang -std=c23` (Clang 18 or later).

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

## Examples

| Example | Description |
| :--- | :--- |
| [`examples/sm83/`](examples/sm83/) | `Pocket8` (SM83 8-bit handheld) CPU core with `bitstruct`, `view`, `bits(...)`, `aluAdd`, `@export(flutter)`, and Dart FFI host ([`dart_host/`](examples/sm83/dart_host/)) |
| [`examples/mandelbulb_flutter/`](examples/mandelbulb_flutter/) | 3D Mandelbulb raymarching animation computed on GPU (WGSL compute shader) and displayed in Flutter via `@export(flutter)` external `Texture` |
| [`examples/mini_psp/`](examples/mini_psp/) | Multi-file Allegrex/VFPU subset using split `impl`, tuples, optionals, `bit(n)`, unaligned endian ops, and `math.*` |
| [`examples/mini_lang/`](examples/mini_lang/) | Multi-file mini language lexer/AST/evaluator using tagged `enum`s, `List[T]`, `Map[K, V]`, and `String` |
| [`examples/interp/threaded.slc`](examples/interp/threaded.slc) | Direct-threaded bytecode interpreter using `@interp` and `become` tail calls |
| [`examples/gpu_compute/`](examples/gpu_compute/) | `std.gpu` compute demo with `@gpu_layout`, `DirtyPages`, `Ring`/`ParamRing`/`ReadbackRing`, and `bindgen --wgsl` |

```sh
./bin/slc run examples/mini_lang
./bin/slc run examples/mini_psp
./bin/slc run examples/interp/threaded.slc
./bin/slc run examples/sm83/sm83.slc
```

## Documentation

- [LLM Coding Guide](docs/LLM_GUIDE.md) — Compact (~3.5k-token) reference for AI agents writing idiomatic Silica code.
- [Language Guide](docs/LANGUAGE.md) — Complete reference for Silica syntax, types, control flow, ownership, low-level features, and diagnostics.
- [Grammar](docs/GRAMMAR.md) — The complete EBNF, line rules, and the format of `slc fmt`.
- [Compiler Architecture](docs/ARCHITECTURE.md) — Self-hosted compiler design, flat-arena IR, C23 / `--portable-c` backend, C bootstrap, and Flutter FFI workflow.
- [Compiler Contracts](docs/CONTRACTS.md) — Shared specification, error codes, and language extensions.
- [Self-Hosting Contracts](docs/SELF_HOST_CONTRACTS.md) — Module map, arena conventions, determinism rules, and public APIs for `self/`.
- [Concurrency Specification](docs/CONCURRENCY.md) — Design specification for channel-based safe structured concurrency. `spawn`, `thread.scope`, `Pipe[T]` and `Latch[T]` of `std.thread` are implemented.
- [GPU & WebGPU Standard Library](docs/GPU_STDLIB.md) — Design specification for `std.gpu` compute and rendering (including Wasm WebGPU).
- [Language Proposals](docs/PROPOSALS.md) — Future language and toolchain proposals.

## License

Licensed under the [MIT License](LICENSE).
