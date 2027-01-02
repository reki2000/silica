# Silica LLM Coding Guide (v0.8)

Concise reference for writing idiomatic Silica (`.slc`), ordered strictly by importance.

## 1. Mental Model (vs. Rust / Go / Zig / C)

Silica is a **memory-safe, C-speed systems language**: Rust's ownership + Go's clean syntax + Zig/C's hardware-level types, with **zero lifetimes** and **zero GC**.

| Compared to | Same | Different (Watch Out) |
| :--- | :--- | :--- |
| **Rust** | Move ownership, deterministic `drop`, NLL borrowck, exhaustive patterns + guards, niche `Option` (`u31 \| None` = 4B), `unsafe` blocks | **No lifetimes (`'a`)** (borrows are second-class), **no `<T>`** (uses `[T]`), **no `match`** (unified `if`), **no payload `enum`** (use `struct` + `type` union), `mut` at **both** decl and call (`f(mut x)`), `var` instead of `let mut` |
| **Go** | `package`/dir imports, only `for` loops, optional `;`, `camelCase` stdlib | No GC, no dynamic interface dispatch (monomorphized), no `switch`, wrapping math, explicit `mut`/`move` |
| **Zig / C** | `u1`..`u64`/`i2`..`i64`, `u16be`..`u64le`, `bitstruct`, SIMD, `@repr(c)`, C ABI struct-by-value, zero hidden allocs | Memory-safe by default (borrowck + auto-`drop`), wrapping arithmetic (no signed overflow UB), generics `[T, N: usize]` + `inline if` instead of `comptime`/macros |

## 2. Critical Rules (Prevent 90% of Compile Errors)

1. **Syntax**: `name: Type` everywhere (params, fields, bindings, patterns, tuples), and `-> Type` for return types; `[T]` for generics (never `<T>`); `camelCase` for all built-ins/stdlib (`sizeOf`, `assertEq`, `os.readFile`); no leading-zero decimals (`0o10`); no `@attr` in expressions; never start a continuation line with `-` (`E0412`). Do **not** write `*const`/`*mut`, `&x`/`*p`/`p->f`, `|x|` closures, or `..`/`..base` in struct literals or patterns (`E0101`).
2. **Parser-enforced naming (`E0101`)**:
   - `struct`, `enum`, `type`, `bitstruct`, `view`, `interface`, variants, and type params `[T]` **must start with uppercase ASCII (`A`–`Z`)**.
   - `package` and every `import` segment **must be strict `snake_case`** (`a-z`, `0-9`, `_`; no leading/trailing `_`, no `__`).
3. **Only `if` and `for`**: No `switch`/`match`/`case`/`while`. Multi-way branches use `if` with `=>` and `_ =>` (`else` is boolean-only):
   ```silica
   if x { 0 => "zero", 1 | 2 => "small", _ => "other" }
   if { x < 0 => -1, x > 0 => 1, _ => 0 }
   ```
4. **Methods & `self`**: No explicit `self` param — use `fn` (read), `mut fn`, `move fn`, `static fn`. Omit `()` on zero-arg read calls (`xs.len`, `s.isEmpty`, `x.abs`). Omit `self.` in concise `impl`s; explicit `self.` is fine in large `impl`s or when a local shadows a field.
5. **`enum` is constant-only (no payloads)**: `enum Color: u8 { Red = 1, Green = 2 }`. For sum types with data, combine `struct`s with a transparent `type` union alias and destructure directly:
   ```silica
   struct Lit { val: i64 }
   struct Add { lhs: u32, rhs: u32 }
   type Expr = Lit | Add
   ```
6. **Ownership & borrows (no lifetimes)**:
   - Default param is read borrow; `mut` is required at **both** decl and call (`step(mut cpu)`), for slices too (`fn fill(mut s: []u32)`, `fill(mut buf[0..<4])`; not `s: mut []u32`); `move` transfers owned types (`String`, `List`, `Map`, `@noncopy`).
   - Local mutable borrow uses **`let p = mut items[i]`** (NLL-tracked, non-escaping). `var p = mut ...` is `E0101`.
   - `String` borrows implicitly as `Str` (`.asStr`); `[N]T` converts implicitly to `[]T` / `mut []T`. `Str`, slices and `view`s cannot be stored in a `struct`, `List` or `Map` (`E0301`): store a `String`. Return a `Str` only if it is a literal or comes from an argument. A temporary value lives until its expression ends: `size(trim(name()))` is fine, `let v = trim(name())` is `E0305`. The owner cannot change while the borrow is used later (`E0302`).
   - `let s = p.name` borrows: use `s.clone` to return or store it. Names bound by a pattern borrow the matched value in the same way.
7. **6 string literal forms & fused `push`**: `"..."`, `r"..."`, `f"..."`, `"""..."""`, `r"""..."""`, `f"""..."""`. `f"{c:c}"` shows a code point as a character. When a newline follows opening `"""`, the first non-blank line sets the dedent base. `out.push(f"...")` fuses directly into `out` with zero temporary allocation when no part reads `out` or can leave the function (`or return`).

## 3. High-Value Idioms (Write This, Not That)

| Instead of | Write | Why |
| :--- | :--- | :--- |
| `NO_ID = 0xFFFFFFFF` sentinel (`u32`) | `u31 \| None` | 4 bytes via automatic niche optimization (`u7\|None`=1B, `u15\|None`=2B, `bool\|None`=1B, `Ptr[T]\|None`=8B, `fn(...)\|None`=8B) |
| `out.pushStr("a"); out.pushU64(n)` | `out.push(f"a{n}")` | Unified `.push(...)` (`Str`/`String`/`u8`/`f"..."`), zero-alloc fusion |
| `let x = xs[i]; ... xs[i] = x` | `let x = mut xs[i]; x.n += 1` | NLL-tracked in-place mutable borrow |
| Specifying every struct field | `Config{port: 9000}` / `base.clone ..port = 9001` | Auto-fills field `= expr` defaults or cascades onto a clone |
| Nested `if` to match + test fields | `if e is Add{lhs, rhs} && lhs == rhs { ... }` | `is Pattern` binds into RHS of `&&` and then-block |
| `(ins >> 21) & 31` bit masking | `let bits(op: 6, rs: 5, rt: 5, imm: i16) = ins` | Top-bit-first destructuring; `_: 5` skips; bare width keeps `ins`'s type |
| `(a << 24) \| (b << 16) \| ...` | `bits.concat(a, b, g, r).u32` | Exact-width concatenation (`u8`, `u5`, etc.) |
| `read8` / `read16` / `read32` | `fn read[T](a: u32) -> T` with `x.T` / `T(x)` | Generic numeric conversions |
| Copy-pasted loops per format | `inline if fmt { 0..=15 => run[fmt](src), _ => ... }` | Compile-time specialization (`fmt` becomes const in arm) |
| `x + b.u32` (`b: u8`), `1.u32 << n` | `x + b`, `1 << n` | Implicit lossless widening (except results of `+ - * << ~` and unary `-`) |

## 4. Declarations & Types

```silica
package my_pkg
import other_pkg                          // qualified: other_pkg.Foo; stdlib: std.alu, std.list, std.text, std.thread, std.gpu

const LUT: [_]u8 = [1, 2, 3]               // `_` infers length; `[0; 256]` fills repeated value
struct Config { host: String = "localhost".toString, port: u16 = 8080 }
type Result[T] = T | IoErr                // transparent generic alias
error enum IoErr { NotFound, Denied }     // errors for `is Error`, `e: Error =>`
error struct ParseErr { line: u32, msg: String } // `T | ParseErr` converts to `T | IoErr | ParseErr`
bitstruct Flags: u8 { z: u1 = 0, n: u1 = 0, h: u1 = 0, c: u1 = 0, _: u4 = 0 }

interface Bus { fn read8(a: u16) -> u8; mut fn write8(a: u16, v: u8) }
view CpuBus of Machine { mut ram }        // disjoint field borrow (`m.cpu.step(mut m)` avoids E0302)
impl Bus for CpuBus {
    fn read8(a: u16) -> u8 = ram[a]
    mut fn write8(a: u16, v: u8) { ram[a] = v }
}
```

- Members/arms are separated by `,`, `;`, or newline. `pub` exports from the package. `impl` blocks can split across files. Single-expression bodies use `= expr`; `{ ... }` returns its last expression.

| Category | Syntax | Key Behavior |
| :--- | :--- | :--- |
| Integers | `u1`..`u64`, `i2`..`i64`, `usize`, `isize` | Wrapping arithmetic; masked shifts; arbitrary widths pack in `bitstruct`. |
| Float / Bool | `f32`, `f64`, `bool` | Postfix casts `.u32`, `.f64`. |
| Endian / SIMD | `u16le`..`i64be`, `u8x16`..`f64x2` | Endian uses `.native`. SIMD: `T.load(a)`, `T.splat(v)`, `.store(mut a)`, lane ops. |
| Strings | `Str`, `String` | `Str` is Copy for literals, borrow-tracked when derived from `String`. |
| Arrays / Slices | `[N]T`, `[]T`, `mut []T` | Copied at any size if `T` is plain data (`W0204` warns about a large copy; `.clone` silences it). Slices and `Str` are second-class. |
| Containers | `List[T]`, `Map[K, V]` | Owned; deterministic recursive `drop` at scope exit. `let t = s` borrows; `var t = s`, `x = s`, `P{a: s}` need `move s` or `s.clone`; returning a local variable does not. |
| Unions / Tuples | `T \| E`, `T \| None`, `(a: T, b: U)` | Flattened unions (`none` literal); 2+ element tuples only; named tuples access `.a` or `.0`; values `(1, 2)`, `(a: 1, b: 2)`; names must match, or be absent on one side. Union aliases use free functions + UFCS (no `impl` on union aliases); an alias of a tuple with names can have an `impl`. `List[u32 \| None].pop` is an error: wrap in a `struct`. |
| Pointers / Fns | `Ptr[T]`, `mut Ptr[T]`, `fn(T) -> R` | Non-NULL (`Ptr[T] \| None` is 8B = C `T*`, `none` = `NULL`). Create via `.asPtr`/`.asMutPtr`: `[]T`/`List[T]`/`String`/`Str` return `Ptr[T] \| None`; `struct` and `[N]T` (`N >= 1`) return `Ptr[T]` (implicitly widens to `Ptr[T] \| None`); free fns use `f.asPtr`; primitives cannot take `.asPtr` (use `extern "C"` `mut` out-param or `[1]T`). Deref via `p.field`/`p[i]` (`p[0]` for single value) inside `unsafe`; arithmetic is `p + n`/`p - n` (integer offset only; `p + q`/`p - q` is `E0201`). Capturing closures `fn(x) => ...` / `fn(x) { ... }` are call-arg only. |

## 5. Control Flow, Patterns & Safety

```silica
if op {
    bits(00, dst: u3, 110) => 8            // exhaustive bit-pattern matching
    bits(10_000, src: u3) => 4
    _ => 4
}
if shape {
    Circle{r} if r > 10.0 => r * r        // struct destructuring + guard
    Rect{w} => w
    _ => 0.0
}
if mut shape { Circle{r} => r = 1.0, _ => {} }  // the names change `shape` in place
if tok { "auto" | "break" => 1, _ => 0 }  // string literal patterns

let x = maybeFn() or defaultVal           // unwrap None/Error (`or return` / `or break` / `or continue`)
let y = fallibleFn() or e => return e     // bind stripped Error/None member(s) and propagate or recover (no `?`/`??`)

outer: for i in 0..<n {                   // `..=` inclusive; `for i, v in xs`; `for k, v in map`; `for mut p in e` when `p` is a `mut []T`; `it.toList`/`it.toMap`/`it.toString` collect an iterator, list, array, slice, string or map; `for cond`; `for { ... }`
    for j in 0..<m {
        if skip { continue outer }
        if done { break outer }
    }
}
```

- `for x in e` works for every type with `fn iter()` whose result has `mut fn next() -> T | None`. An iterator that borrows is a tuple with names (`type Chars = (src: Str, pos: usize)`), and its own `iter` is `= self`.
- `defer expr` / `defer { ... }` runs LIFO at scope exit. `become f(...)` is a guaranteed tail call (`@interp`).
- Cascades mutate in place (`cfg ..a = 1 ..b = 2`, `arr ..[0] = 1 ..[1] = 2`) or build from temporaries (`base.clone ..port = 9001`, `Config{} ..port = 9001`).
- Attributes: `@inline` / `@inline(always)` / `@inline(never)`, `@linear` (must consume, `E0315`), `@state` (deterministic binary `saveState`/`loadState`), `@drop(cFn)`, `@repr(c)`, `@gpuLayout(storage | uniform)`, `@export(c | flutter | wasm)`.
- `extern "C"` / `@export` pass read-only struct parameters by value to match C ABI. Declare C pointer parameters as `Ptr[T] | None` / `mut Ptr[T] | None` by default (narrow to `Ptr[T]` only when non-NULL is guaranteed), and use `mut out: T` for C out-parameters.

## 6. Built-in & Stdlib APIs (`camelCase`)

- **Core**: `sizeOf(T)`, `offsetOf(S, f)`, `bitcast(T, x)` (same size both sides; safe only between plain-data types whose every bit pattern is a value, `unsafe` if a pointer/`bool`/`enum`/union/`Str`/slice is involved, never for owning types), `sliceFromRaw(p, n)` (`unsafe`), `assertTrue(b)`, `assertEq(a, b)` (polymorphic), `debugAssert(b)`, `debugAssertEq(a, b)`, `printU64`/`printI64`/`printHex`.
- **`String`**: `String.new`, `String.from(s)`, `.len`, `.isEmpty`, `.byteAt(i)`, `.asStr`, `.asBytes`, `.asPtr`, `.asMutPtr`, `.push(x)`, `.pushU64(n)`, `.clone`. `s[a..<b]` is a `Str`; `<` compares bytes; `'あ'` is the code point `0x3042`; `"\u{3042}"`.
- **`std.list`** (methods on `[]T`, `List[T]` and arrays): `sort()`, `sortBy(fn(x) => key)`, `sortWith(fn(a, b) => aComesFirst)`; stable. `contains(x)` (`==`; a `Str` works for a list of `String`). Only on `List[T]`: `truncate(n)` keeps the first `n` elements, `append(move ys)` moves the elements of `ys` to the end. Add your own with `impl []T { ... }` or `impl List[T] { ... }`.
- **`std.text`** (methods on `Str` and `String`): `chars`, `charIndices`, `lines`, `split(sep)`, `splitOnce(sep)`, `startsWith`, `endsWith`, `find`, `contains`, `trim`, `parseU64`, `parseI64`, `isUtf8`, `toUtf16`, `pushChar(c)`, `text.fromUtf16(u)`.
- **`List[T]` / `Map[K, V]`**: `.new`, `.len`, `.isEmpty`, `.push(v)`, `.pop()`, `.swapAt(i, j)`, `xs[a..<b]`, `.asSlice`, `.asPtr`, `.asMutPtr`, `.clone` / `m[k]` (`V | None`), `m[k] = v`, `if mut m[k] { v: V => .., none => .. }`, `.has(k)`, `.remove(k)`, `.withCap(n)`, `.len`, `.isEmpty`, `.clone`; keys: integer, `bool`, `String`, enum; no `.get`/`.set`, no `m[k] += 1`.
- **Slices / Copies**: `.len`, `.asPtr`, `.asMutPtr`, `.splitAt(i)`, `.splitAtMut(i)`, `.swapAt(i, j)`, `.copyFrom(src)`, `.copyWithin(dst, src, n)`, `.asU16le`..`.asU64beMut`.
- **Numeric / Bits**: `x.abs`, `x.sqrt`, `x.clamp(lo, hi)`, `x.min(y)`, `x.max(y)`, `math.sin`/`cos`/`exp`/`log`/`pow`/`atan2`/`pi`, `x.bit(n)`, `bits.concat(...)`, `satAdd`/`satSub`, `std.alu` (`alu.addU8`..`subI64`).
- **`os.*`**: `os.println`/`eprintln`, `os.readFile`/`writeFile`, `os.readLine`/`readBytes`/`flush`, `os.args`/`execArgs`, `os.isDir`, `os.exit`.
- **`std.thread` / `std.gpu`**: `spawn`, `thread.scope { ... }`, `Pipe[T]`, `Latch[T]`; `gpu.Device`, `Buffer[T]`, `Ring[T]`.

## 7. CLI & Diagnostic Quick-Fix Map

```sh
./bin/slc check <path>          # Type + borrow + exhaustiveness check
./bin/slc run --debug <path>    # Compile & run with ASan/UBSan + bounds checks
./bin/slc build -O2 <path>      # Native C23 binary (--portable-c for C99/C11)
./bin/slc fmt <path>            # Canonical formatter
./bin/slc bindgen --c|--dart|--wgsl <path>
```

- `E0101`: Syntax or naming rule violation (see Section 2).
- `E0201`: Undefined symbol, type mismatch, implicit narrowing, or `@state` layout error.
- `E0301`: Second-class borrow (`[]T`, `view`, `String`-derived `Str`, capturing closure) escaping or stored in a struct.
- `E0302`: Overlapping mutable borrow — hoist read into `let`, or split via `view` / `splitAtMut`.
- `E0303`: Mutating a `let` binding or read parameter — use `var` / `mut` / `mut fn`.
- `E0305`: Use after `move`, a missing `move`, or moving out of a borrowed place — use `.clone` or pass `move`.
- `E0310`–`E0315`: Thread safety (`@nonsend`, unscoped borrow) or unconsumed `@linear` value (`E0315`).
- `E0401`/`E0409`/`E0410`: `bits(...)` width mismatch, unreachable arm, or non-exhaustive `if`.
- `E0412`: Statement without effect, dropped `error`, or newline starting with `-`.
- `E0501`: `@gpuLayout` alignment/padding mismatch with WGSL.
