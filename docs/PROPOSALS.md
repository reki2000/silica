# Language Proposals

These proposals come from a port of a graphics chip of a game console emulator to Silica v0.3.1. The port has about 1,350 lines and draws triangles in software. It runs from Dart through FFI.

Each item was reproduced with a small program on commit `78d3fb3`. The syntax in the examples is a suggestion.

## Status

The items below were checked against the current compiler. The text of each item describes the state at the time of the port.

| State | Items |
| :--- | :--- |
| Done | A1, A2 (constant indexes at compile time, other indexes with `--debug`), A3, A4, B1, B2, B3 (`fn texel[PSM u32]`, called as `texel[T4](c, u, v)`), C1, C3 (`slice_from_raw`), C4 (`.as_u16le`..`.as_i64be` and `_mut()` views with `packed, may_alias`), C8 |
| Partly done | B4 (`--target-cpu` exists, but no compile-time test for a CPU feature), C2 (`size_of` and `offset_of` exist, but no `Own[T].zeroed`) |
| Open | A5 to A7, C5 to C7, D1 to D7 |

## Suggested Order

1. A1 to A4: small changes with a large effect.
2. B1, B2, C1 and C2: needed in every inner loop of an emulator.
3. A6, D1 and D2: profiling and FFI.
4. The remaining items.

## A. Defects

| ID | Observed | Proposal |
| :--- | :--- | :--- |
| A1 | `>>=` and `<<=` are syntax errors, while `+=` and `\|=` work. | Add both tokens. |
| A2 | Array and slice indexes have no bounds check. `T[9]` on an array of 4 elements and the slice `a[2..<9]` compile and run. `List` and `read_u32le` have checks. | See [A2](#a2-bounds-checks). |
| A3 | Unknown attributes such as `@nonsense` are accepted and do nothing. A programmer who writes `@inline` believes that it works. | Report an error. |
| A4 | A function that is not exported keeps its name in C. `fn pow` clashes with `math.h`, and the user sees an error of Clang. | Add a prefix to functions without `@export`. |
| A5 | `ptr->method()` reports "indirect function calls are not supported". The correct form is `(*ptr).method()`. | Accept `ptr->method()`, or name the correct form in the error. |
| A6 | The generated `hook/build.dart` does not work with the current `hooks` package. It looks for `--out-dir` and registers no `CodeAsset`. | Generate a hook that runs `slc build --emit-c --portable-c` and builds the C file with `native_toolchain_c`, or with Clang on Windows. |
| A7 | The self-hosted compiler ignores `@export`. Every function is `static` in its C output. | Emit exported functions with external linkage, as Stage 0 does. |

### A2. Bounds checks

- Report an error when a constant index is out of range.
- Check other indexes at run time by default, and leave the check out inside `unsafe` or with a build option.
- Leave the check out when the type or the expression proves the range, such as `t[i & 15]` on an array of 16 elements. Table lookups in emulators use this form, so they stay fast.

## B. Speed

### B1. SIMD comparison, selection and conversion

The vector types have `splat`, `load`, `store`, `swizzle_dyn` and the operators `+ - * & | ^`. The operators `/` and `>>` also work, but the documentation does not list them. Without the following operations a loop cannot process several pixels at once.

- Comparison, selection with a mask, `min` and `max`.
- Conversion of the elements, such as `i32x4` to `f32x4`, and narrowing with saturation.
- Construction from scalars, and access to one element.

```silica
let v = f64x2(a.f64, b.f64)     // now: write an array, then load it
let hit = z .>= old             // a mask with the same width
let out = hit.select(new, old)
let f = i.to_f32x4
let x = v[0]                    // a constant index
```

Clang and GCC compare `vector_size` types into a mask and convert them with `__builtin_convertvector`. A selection is `(a & mask) | (b & ~mask)`. The code generator needs no intrinsics for them.

### B2. `@inline(always)` and `@inline(never)`

A larger inline limit (`-mllvm -inline-threshold=5000`) made the same source 4 to 9 % faster. The source cannot ask for it, so the package must pass an internal option of one compiler. The attributes `always_inline` and `noinline` of C cover both forms.

### B3. Constant generic parameters

A renderer needs one copy of its inner loop for each pixel format. `struct A[N usize]` and `fn f[N usize]` are not accepted, so the port declares one empty `struct` with an `interface` implementation for each format.

```silica
fn texel[PSM u32](self, c State, u u32, v u32) u32 { ... }
self.texel[T4](c, u, v)
```

### B4. Target CPU

`f64.floor` is a library call on the default x86-64 target. An option such as `--target-cpu=x86-64-v2` and a compile-time test for a CPU feature would let one source hold both forms.

## C. Expressiveness

| ID | Observed | Proposal |
| :--- | :--- | :--- |
| C1 | An array length must be a literal. `[N]u32` with a constant `N` is a syntax error. | Accept constant expressions. |
| C2 | There is no `sizeof`. The size passed to `calloc` is counted by hand, and a new field makes it wrong without an error. | Add `size_of(T)`, `offset_of(T, field)` and an allocation of zeroed memory such as `Own[T].zeroed`. |
| C3 | A slice cannot be made from a raw pointer. `p[0..<n]` is a type error, so all code behind an FFI argument stays in `unsafe`. | Add `unsafe { slice(p, n) }`, or accept `[]u8` in exported functions and pass it as a pointer and a length. |
| C4 | The same memory cannot be read as 8, 16 and 32 bits. `bitcast(*mut u16, p)` compiles, but the C code breaks the aliasing rules. | Add views of a slice such as `.as_u16le`, and use `may_alias` in the generated C. |
| C5 | Integers have no `min`, `max`, `clamp` and `abs`. There is no `read_u64le`. | Add them. |
| C6 | Conversions that never lose a value need a cast, such as `u8` to `u32`. Drawing code is hard to read because of them. | Convert implicitly when the new type holds every value. Keep the cast for narrowing and for a change of sign. |
| C7 | In `(1 << n).f64` the literal becomes `u64`. The conversion from `u64` to `f64` is slow on x86-64. | Warn when the type of a shifted literal is not given. |
| C8 | There are no function pointer types and no indirect calls. A core can report an interrupt to its host only through a return value. | Add a type such as `fn(u32) u32` and calls through it. |

## D. Tools and FFI

| ID | Observed | Proposal |
| :--- | :--- | :--- |
| D1 | The generated C has no `#line`. Profilers and debuggers show the C file. | Emit `#line`, with an option to leave it out. |
| D2 | The Dart bindings use `lookupFunction`, and the calls are not leaf calls. A caller cannot pass `Uint32List.address`. | Add `@export(flutter, leaf)` and generate `@Native(isLeaf: true)` functions. They also find the library of a `CodeAsset` without a path. |
| D3 | A `struct` with `@repr(c)` behind a pointer is `Opaque` in the bindings. Dart code that saves the state counts the field offsets by hand. | Generate the fields, or a constant for each offset. |
| D4 | `slc build` always runs `/usr/bin/clang`. | Use `--cc`, then `CC`, then `clang` on `PATH`. |
| D5 | Helpers for strings and for the OS are emitted even when the module does not use them. | Emit the used helpers only. |
| D6 | The CLI has no `--version`, and there are no release binaries. A build system must build the compiler with Go. | Add the option, and attach binaries for the main hosts to each release. |
| D7 | `slc build --shared` names its output `.so` on every host. | Use `.dll` and `.dylib` on Windows and macOS. |

## What Worked Well

- `slc check` takes about 10 ms, and its errors name the exact line and range.
- After six shift assignments were rewritten (A1), the first version of the port gave the same images and sound as the original code.
- Wrapping arithmetic and masked shift amounts match the integer operations of an emulated CPU.
- `bitstruct` replaces rows of shifts and masks for register fields.
- `interface` parameters compile to separate copies and add no cost at run time.
