# Silica

**Silica** (`.slc`, CLI `slc`) is a statically typed, memory-safe systems and emulator programming language with Go-like simplicity, deterministic C23 and portable-C code generation, first-class Flutter/Dart FFI integration, and a verified Stage 1 self-hosted compiler.

## Design Principles

1. **Predictable hardware-close performance & systems practicality** — No GC, implicit heap allocations, or hidden dynamic dispatch; arbitrary-width integers, explicit endianness, `bitstruct`/`bits(...)`, SIMD, `@interp`/`become` tail calls, C/Wasm FFI, and zero-copy memory handoff out of the box.
2. **Pragmatic static safety** — Explicit `mut`/`move`, deterministic `drop`, and second-class slices/`view`s without lifetime annotation noise; low-level operations stay inside `unsafe`.
3. **Minimal symbols & keywords, low real-world boilerplate** — Unified `T | E` + `None` unions, flow-sensitive narrowing, unified `if` branching (`pat => expr`, `cond => expr`, `_ => expr`), colon-free types, optional semicolons, `()` omission on reads, `..` cascades, and `??`.
4. **Transparent execution & unambiguous grammar for fast compilation** — No hidden conversions or runtime costs; minimal-lookahead grammar and linear local analysis keep compile times fast and the compiler simple enough to self-host (`self/`).

## Key Features

- **Memory safety without lifetime annotations** — Value ownership, explicit `mut`/`move` parameter modes, second-class slices and `view`s (with last-use NLL release, single-`self` borrow returns, `split_at`/`split_at_mut`/`swap_at`, and `.as_u16le`..`.as_i64be` endian reinterpret views), field-level partial move & refill, `@linear` must-consume resources, non-escaping capturing closures (`|x| ...`), deterministic recursive `drop` and LIFO `defer`, explicit copies (`.clone`, `copy_from`, `copy_within`) for large plain data, and left-to-right call/binary evaluation order.
- **Simple, readable syntax** — No `<...>` angle brackets (type and const generics use `[T, N usize]`), optional semicolons via parser-side ASI, `@` restricted to declaration attributes, UFCS where reads need no `()`, implicit block returns, f-strings, and Dart-style `..` cascades.
- **Unified errors, unions & function pointers** — Flattened `T | E` + `None` unions with flow-sensitive narrowing, `error` enums with postfix `?` and diverging `??`, non-null `fn(T1, mut T2, move T3) R` function pointers, and directory-based `import` packages.
- **Built for emulators and binary protocols** — Arbitrary-width integers (`u1`..`u64`, `i2`..`i64`), default two's-complement wrapping arithmetic, explicit endian types (`u16le`..`u64be`, `i16le`..`i64be`), SIMD vectors (`u8x16`..`f64x2`), auto-packed `bitstruct`s, exhaustive `bits(...)` instruction decoders, inferred array lengths (`[_]T`), and `@state` deterministic binary serialization (`state_size`, `save_state`, `load_state`).
- **Disjoint `view` borrowing** — Split a composite machine struct (e.g., `GameBoy`) into non-overlapping subsystem views (`view CpuBus of GameBoy`) with compile-time exclusivity checking.
- **Fast dispatch & low-level control** — `@interp` + `become` tail-call dispatch (`preserve_none` + `musttail` on Clang C23), explicit `unsafe` blocks for raw pointers (`ptr->field`), `extern "C"`, and inline `asm(...)`.
- **Flutter & Dart FFI / WebAssembly / GPU** — Annotate exported APIs with `@export(flutter)` and run `slc bindgen --flutter` for C/Dart/Flutter bindings, target `wasm32` / `wasm32-webgpu` / `wasm32-wasi`, and verify `std.gpu` `@gpu_layout` structs against WGSL via `slc bindgen --wgsl`.
- **Verified Stage 1 self-hosting** — The self-hosted compiler in [`self/`](self/) reaches a byte-for-byte fixed point (`slc1 == slc2`) on both C23 and `--portable-c`, and bootstraps without Go from [`bootstrap/slc_boot.c`](bootstrap/slc_boot.c) using either Clang or GCC.

## Example

Excerpt from [`examples/sm83/sm83.slc`](examples/sm83/sm83.slc):

```silica
package sm83

bitstruct Flags : u8 {
    z u1
    n u1
    h u1
    c u1
    _ u4 = 0
}

view CpuBus of GameBoy {
    mut ppu
    mut ram
}

impl Sm83 {
    mut fn step_one(mut bus Bus) u32 {
        let op = bus.read8(self.pc)
        self.pc += 1
        if op {
        bits(00, dst u3, 110) => {
            let imm = bus.read8(self.pc)
            self.pc += 1
            self.set_reg8(dst, imm, mut bus)
            8
        }
        bits(01, dst u3, src u3) => {
            let v = self.get_reg8(src, bus)
            self.set_reg8(dst, v, mut bus)
            if dst == 6 || src == 6 { 8 } else { 4 }
        }
        bits(10_000, src u3) => {
            let v = self.get_reg8(src, bus)
            let r = self.a.alu_add(v, 0)
            self.a = r.val
            self.f ..z = r.z ..n = 0 ..h = r.h ..c = r.c
            if src == 6 { 8 } else { 4 }
        }
        }
    }
}
```

## Quick Start

### Option A: Zero-Go Bootstrap (C compiler only)

Requires `clang` or `gcc` and `make`:

```sh
make bootstrap            # Uses default CC (or override below)
make CC=clang bootstrap   # Bootstrap with Clang
make CC=gcc bootstrap     # Bootstrap with GCC
```

This compiles `bootstrap/slc_boot.c` into `bin/slc0`, builds `bin/slc1` and `bin/slc2` from [`self/`](self/), and verifies byte-for-byte convergence across `bootstrap/slc_boot.c`, `bin/s1_port.c`, and `bin/s2_port.c`. Run `make clean-bootstrap` to remove generated bootstrap artifacts.

> Note: Building target programs via `slc2 build` / `slc2 run` invokes `/usr/bin/clang -std=c23`.

### Option B: Stage 0 Reference Compiler (Go 1.24+ & Clang)

Zero external Go dependencies (standard library only):

```sh
make stage0   # go build -o bin/slc ./cmd/slc
make test     # go test -p 1 ./...
```

## CLI Overview

```sh
slc check <file.slc | dir>
slc build <file.slc | dir> [-o out] [--target native|wasm32|wasm32-webgpu|wasm32-wasi] [--target-cpu <cpu>] [--gpu=wgpu] [--shared] [--emit-c] [--emit-asm] [--portable-c] [--debug] [-O0|-O1|-O2|-O3]
slc run <file.slc | dir> [--target-cpu <cpu>] [--gpu=wgpu] [--debug] [-O0|-O2] [-- args...]
slc fmt <file.slc | dir>...
slc bindgen --flutter <file.slc | dir> -o <outdir>
slc bindgen --wgsl <file.slc | dir> -o <out.wgsl>
```

- `fmt`: rewrites files in the one Silica format. It has no options.
- `--debug`: builds with `-O0 -g` by default, enables runtime safety checks with `file:line` diagnostics (array/slice/SIMD bounds, `/` & `%` zero-div and signed overflow, `NULL` pointer checks, `debug_assert` / `debug_assert_eq`, unreachable traps), and enables ASan/UBSan on native executable builds.
- `--target wasm32` (freestanding reactor with 16B free-list linear-memory allocator, SIMD128, tail-call, and `@export(wasm)` exports), `--target wasm32-webgpu` (adds `std.gpu` command-tape encoder and emits a sibling zero-allocation `.webgpu.mjs` ES module bridge), and `--target wasm32-wasi` (requires WASI sysroot for linking; `--emit-c`/`--emit-asm` work with Clang alone).
- `--gpu=wgpu`: enables the `#ifdef SLC_GPU_WGPU` `webgpu.h` backend hook instead of the default native verification backend for programs importing `std.gpu`.
- `--target-cpu <cpu>`: forwards `-march=<cpu>` (native) or `-mcpu=<cpu>` (`wasm32*`).

> Note: The Stage 1 self-hosted compiler (`bin/slc2`) implements `check`, `build`, `run`, `lex`, `parse`, and `--self-test`. The Stage 0 Go compiler (`bin/slc`) additionally provides `fmt`, `bindgen` and full `pat`/`borrowck` diagnostics (planned for Stage 2 in `self/`).

## Examples

| Example | Description |
| :--- | :--- |
| [`examples/sm83/`](examples/sm83/) | SM83 (Game Boy) CPU core with `bitstruct`, `view`, `bits(...)`, `alu_add`, `@export(flutter)`, and Dart FFI host ([`dart_host/`](examples/sm83/dart_host/)) |
| [`examples/mini_psp/`](examples/mini_psp/) | Multi-file Allegrex/VFPU subset using split `impl`, tuples, optionals, `bit(n)`, unaligned endian ops, and `math.*` |
| [`examples/mini_lang/`](examples/mini_lang/) | Multi-file mini language lexer/AST/evaluator using tagged `enum`s, `List[T]`, `Map[K, V]`, and `String` |
| [`examples/interp/threaded.slc`](examples/interp/threaded.slc) | Direct-threaded bytecode interpreter using `@interp` and `become` tail calls |
| [`examples/gpu_compute/`](examples/gpu_compute/) | `std.gpu` compute demo with `@gpu_layout`, `DirtyPages`, `Ring`/`ParamRing`/`ReadbackRing`, and `bindgen --wgsl` |

Run examples with either `bin/slc` or bootstrapped `bin/slc2`:

```sh
./bin/slc2 run examples/mini_lang
./bin/slc2 run examples/mini_psp
./bin/slc run examples/interp/threaded.slc
./bin/slc run examples/gpu_compute
./bin/slc build --shared examples/sm83/sm83.slc -o libsm83.so
```

## Documentation

- [Language Guide](docs/LANGUAGE.md) — Complete reference for Silica syntax, types, control flow, ownership, low-level features, and diagnostics.
- [Grammar](docs/GRAMMAR.md) — The complete EBNF, line rules, and the format of `slc fmt`.
- [Compiler Architecture](docs/ARCHITECTURE.md) — Two-stage compiler design, flat-arena IR, C23 / `--portable-c` backend, zero-Go bootstrap, and Flutter FFI workflow.
- [Compiler Contracts (Stage 0)](docs/CONTRACTS.md) — Shared specification, error codes, and v0.3 extensions.
- [Self-Hosting Contracts (Stage 1)](docs/SELF_HOST_CONTRACTS.md) — Module map, arena conventions, determinism rules, and public APIs for `self/`.
- [Concurrency Specification](docs/CONCURRENCY.md) — Design specification for Go-channel-like safe structured concurrency. `spawn`, `thread.scope`, `Pipe[T]` and `Latch[T]` of `std.thread` are implemented.
- [GPU & WebGPU Standard Library](docs/GPU_STDLIB.md) — Design specification for `std.gpu` compute and rendering (including Wasm WebGPU).
- [Language Proposals](docs/PROPOSALS.md) — Future language and toolchain proposals.

## License

Licensed under the [MIT License](LICENSE).
