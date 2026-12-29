# Silica LLM Coding Guide

Compact reference for writing idiomatic Silica (`.slc`, v0.8) without the full specs.

## 0. Top Pitfalls (Read First)

1. **No `switch` / `match` / `case`**: Every multi-way branch uses `if` with `=>` and `_ =>`:
   ```silica
   if x { 0 => "zero", 1 | 2 => "small", _ => "other" }
   if { x < 0 => -1, x > 0 => 1, _ => 0 }
   ```
   `else` is ONLY for boolean `if cond { ... } else { ... }`.
2. **Parameter & type order is `name Type`**: `fn add(a u32, b u32) u32 = a + b`.
3. **Naming is parser-enforced (`E0101`)**:
   - `struct`, `enum`, `error`, `bitstruct`, `view`, `interface`, enum/error variants, and generic type params (`[T]`) **MUST start with uppercase ASCII (`A`–`Z`)**.
   - `package` and every `import` segment **MUST be strict `snake_case`** (`a-z`, `0-9`, `_`, no trailing `_`, no `__`).
4. **No explicit `self` parameter in `impl`**: Methods declare receiver mode via qualifiers: `fn` (read), `mut fn`, `move fn`, `static fn`. Implicit `self.` is preferred in concise `impl` blocks; explicit `self.` is allowed and encouraged in large `impl` blocks or when a local/parameter shadows a field.
5. **No `()` on zero-arg read calls**: `list.len`, `s.isEmpty`, `x.abs.sqrt`.
6. **No lifetimes, no implicit copies of owned types**: Owned containers (`String`, `List[T]`, `Map[K,V]`, `Own[T]`, `@noncopy`) require explicit `move` or `.clone`. Pass mutable args with `mut` at BOTH declaration and call site: `step(mut cpu)`. For local borrows use `let p = mut items[i]` (never `var p = mut ...`, which is `E0101`).
7. **Built-ins and stdlib use `camelCase`**: `sizeOf(T)`, `offsetOf(S, f)`, `assertEq(a, b)`, `s.push("hi")`, `os.readFile(p)`.
8. **`enum` is constant-only (no payloads)**: Use `struct` + transparent `type` union aliases (`type Expr = Add | Lit`) and destructure with `Add{lhs, rhs, ..} => ...`.
9. **6 string literal forms**: `"..."`, `r"..."`, `f"..."` (single-line) and `"""..."""`, `r"""..."""`, `f"""..."""` (multiline; dedents by the first non-blank line's indent when a newline immediately follows the opening `"""`). Decimals cannot have leading zeros (`0o10` for octal).
10. **No `@` in expressions**: `@repr(c)`, `@export(flutter)`, `@state`, `@linear`, `@noncopy`, `@gpuLayout(uniform)`, `@interp`, `@drop(fn)` are declaration attributes only.

## 1. File Structure & Declarations

```silica
package my_pkg
import other_pkg            // qualified access: other_pkg.Foo
import std.thread           // stdlib: std.alu, std.thread, std.gpu

const MAX u32 = 256
const LUT [_]u8 = [1, 2, 3] // `_` infers array length from initializer
const ZEROS [256]u8 = [0; 256] // repeated value

struct Point[T] { x T, y T }
struct Config { host Str = "localhost", port u16 = 8080 } // defaults: `Config{port: 9000, ..}` or `Config{..base}`
struct Circle { r f64 }
struct Rect { w f64, h f64 }
type Shape = Circle | Rect                  // transparent type alias (supports generics: `type Result[T] = T | IoErr`)
enum Color : u8 { Red = 1, Green = 2 }      // constant-only enum with optional backing integer type
error IoErr { NotFound, Denied }
bitstruct Flags : u8 { z u1 = 0, n u1 = 0, h u1 = 0, c u1 = 0, _ u4 = 0 }

interface Bus { fn read8(addr u16) u8; mut fn write8(addr u16, v u8) }
view CpuBus of Machine { mut ram }          // disjoint field borrow
impl Bus for CpuBus {
    fn read8(addr u16) u8 = ram[addr]
    mut fn write8(addr u16, v u8) { ram[addr] = v }
}

impl Point[T] {
    static fn origin(z T) Point[T] = Point{x: z, y: z}
    fn getX() T = x
    mut fn setX(v T) { x = v }
}
```

- Members/arms are separated by `,`, `;`, or newline.
- `pub` exports from the package.
- `impl` blocks of a type can be split across files of the package.
- Single-expression bodies use `= expr`; in `{ ... }` the last expression is the return value.

## 2. Types

| Category | Syntax | Notes |
| :--- | :--- | :--- |
| Integers | `u1`..`u64`, `i2`..`i64`, `usize`, `isize` | Wrapping by default (`+`, `-`, `*`); arbitrary widths pack in `bitstruct`. |
| Floats / Bool | `f32`, `f64`, `bool` | Casts use postfix `.u32`, `.f64`. Integers widen implicitly if no value changes, except results of `+ - * <<`. |
| Endian | `u16le`..`u64be`, `i16le`..`i64be` | Use `.native` to read host-endian value. |
| SIMD | `u8x16`, `i16x8`, `u32x4`, `f32x4`, `f64x2`, etc. | `T.load(arr)`, `T.splat(v)`, `.store(mut arr)`, `&`, `|`, `^`, `+`, `-`, `*`. |
| Strings | `Str` (borrowed slice), `String` (owned) | `"..."`, `r"..."`, `f"..."`, `"""..."""`, `r"""..."""`, `f"""..."""`. `String` borrows implicitly as `Str` (`.asStr`). `out.push(f"...")` fuses in-place with zero temp alloc. |
| Arrays / Slices | `[N]T`, `[]T`, `mut []T` | `[N]T` converts implicitly to `[]T` / `mut []T`. Slices are second-class (cannot be stored in structs or returned). |
| Containers | `List[T]`, `Map[K, V]`, `Own[T]` | Owned; deterministic recursive `drop` at scope exit. |
| Unions / Option | `T \| E`, `T \| None` | Flattened; `none` literal for `None`. Niche-optimized: `u31 \| None` is 4B, `bool \| None` is 1B, `Own[T] \| None` & `fn(...) \| None` are 8B. |
| Tuples | `(A, B)`, `(index u32, len u32)` | Named elements accessible via `.index` or `.0` (compatible with `(u32, u32)`). Destructure with `let (a, b) = f()`. |
| Pointers / Fns | `*const T`, `*mut T`, `fn(u32) u32` | Raw pointer deref/arithmetic requires `unsafe { ... }`. |

## 3. Control Flow, Patterns & Unions

```silica
// Exhaustive bit-pattern decoding
if op {
    bits(00, dst u3, 110) => 8 // dst is u3
    bits(10_000, src u3) => 4
    _ => 4
}

// Struct, string, tuple patterns & guards
if shape {
    Circle{r} if r > 10.0 => r * r
    Rect{w, ..} => w
    _ => 0.0
}
if tok { "auto" | "break" => 1, _ => 0 }

// Union / optional handling & `is Pattern` binding
let x = maybeFn() ?? defaultVal       // unwrap T | None or T | E with fallback
let y = fallibleFn()?                 // propagate E or None to caller
if v is Rect{w, h} && w == h { ... }  // `is Pattern` binds into RHS of `&&` and then-block
if opt { val u32 => use(val), none => fallback() }

// Loops (only `for`, with optional labels)
outer: for i in 0..<n {               // exclusive range (`..=` for inclusive)
    for j in 0..<m {
        if skip { continue outer }
        if done { break outer }
    }
}
for i in 0..<4 { f(i) }               // `i` takes the integer type that its use needs, else `usize`
for i, v in items { ... }             // index + element
for cond { ... }                      // while-style
for { if done { break } }            // infinite
```

- `defer { ... }` or `defer cleanup()` runs LIFO at scope exit.
- `become handler(pc, state)` emits a guaranteed tail call (for `@interp` dispatch loops).
- Cascades `..` mutate fields/elements/methods in place: `cfg ..power = High ..metrics = true` or `arr ..[0] = 1 ..[1] = 2`.
- Closures `|x| x + cap` can only be passed to functions, never stored/returned.

## 4. Preferred Style

Keep one idea on a line, and let types carry widths and shifts.

| Instead of | Write |
| :--- | :--- |
| `(ins >> 21) & 31` and other fields of one integer | `let bits(op 6, rs 5, rt 5, imm i16) = ins` (from the top bit; `_ 5` skips; a number keeps the type of `ins`) |
| `(a << 24) \| ((b & 0xff) << 16) \| ...` | `bits.concat(a, b, g, r).u32` with fields of the exact width (`u8`, `u5`) |
| `if c { 1 } else { 0 }` | `c.u32` |
| `a >= X && a < Y \|\| a >= Z && a < W` | `if a { X..<Y \| Z..<W => ..., _ => ... }` |
| `0x10 \| 0x11 \| 0x12` in an arm | `0x10..=0x12` |
| raw format and register numbers | `const` names |
| `read8` / `read16` / `read32` | `fn read[T](a u32) T`; `x.T` and `T(x)` convert to `T` |
| one copy of a loop for each format | `inline if format { 0..=15 => unpack[format](src), _ => ... }` (`format` is a constant in the arm) |
| `a.b[i].x` on many lines | a method on the element: `a.b[i].take(n)` |
| `NO_ID = 0xFFFFFFFF` sentinel with `u32` | `u31 \| None` (4 bytes via automatic niche optimization; type-safe `none`, no sentinel constant) |
| `out.pushStr("a"); out.pushU64(n)` | `out.push(f"a{n}")` (zero-allocation in-place fusion into `out`) |
| `let x = items[i]; ... items[i] = x` | `let x = mut items[i]; x.field += 1` (NLL-tracked local mutable borrow) |
| `self.x` in small `impl`, `x + b.u32` with `b u8`, `1.u32 << n` | `x` (explicit `self.x` is fine in large `impl`s), `x + b`, `1 << n` |

- **Niche-optimized optional IDs**: Use `u31 | None` (4 bytes), `u15 | None` (2 bytes), or `u7 | None` (1 byte) for compact arena indices and optional handles instead of magic sentinels like `NO_ID = 0xFFFFFFFF`. The compiler stores `none` in the unused top bit with zero extra memory overhead.
- In a decoder, an arm is one call. Move checks and longer work into a named method.
- Mark a small helper on a hot path `@inline`; `@inline(always)` is for measured cases.

## 5. Ownership, Borrowing & Special Attributes

- **Modes**: default is read-only borrow; `mut` is exclusive mutable borrow; `move` transfers ownership (source becomes uninitialized, `E0301` if reused).
- **Disjoint `view`**: `view CpuBus of Pocket8 { mut ram }` lets `pm.cpu.step(mut pm)` borrow `pm.cpu` and `pm.ram` simultaneously without `E0302`.
- **`@linear`**: Value must be explicitly consumed (`move` into a consuming fn); dropping at scope exit is a compile error (`E0315`).
- **`@state`**: Validates deterministic POD/array/nested-`@state` layout (`E0201`) and auto-generates `stateSize`, `saveState`, `loadState` (`StateErr`).
- **`@drop(cFn)`**: Runs `cFn` on value drop for wrapping C handles.

## 6. Built-in Functions & Stdlib (`camelCase`)

- **Core**: `sizeOf(T)`, `offsetOf(S, field)`, `bitcast(T, expr)`, `sliceFromRaw(ptr, len)` (in `unsafe`), `assertTrue(b)`, `assertEq(a, b)`, `debugAssert(b)`, `debugAssertEq(a, b)`, `printU64(n)`, `printI64(n)`, `printHex(n)`.
- **Numeric / Bits**: `x.abs`, `x.sqrt`, `x.clamp(lo, hi)`, `x.min(y)`, `x.max(y)`, `x.sin`, `x.exp`, `x.log`, `x.pow(y)`, `y.atan2(x)` and so on (floats, also `math.sin(x)`; `min`/`max` also integers), `math.pi`, `x.bit(n)`, `bits.concat(hi, lo)` (for ALU flags, `import std.alu`: `alu.addU8`/`alu.subU8`..`alu.addI64`/`alu.subI64`).
- **Slices / Copies**: `s.len`, `s.splitAt(i)`, `s.splitAtMut(i)`, `s.swapAt(i, j)`, `dst.copyFrom(src)`, `s.copyWithin(dst, src, n)`, `bytes.asU16le`..`asU64beMut`.
- **`String`**: `String.new`, `String.from(s)`, `.len`, `.isEmpty`, `.byteAt(i)`, `.asStr`, `.asBytes`, `.push(x)` (`Str`/`String`/`u8`/`f"..."`), `.pushByte(b)`, `.pushStr(s)`, `.pushString(s)`, `.pushU64(n)`, `.clone`.
- **`List[T]`**: `List[T].new`, `.len`, `.isEmpty`, `.push(v)`, `.pop()`, `.asSlice`, `.clone`.
- **`Map[K, V]`**: `Map[K, V].new`, `.len`, `.get(k)` (`V | None`), `.set(k, v)`, `.has(k)`, `.remove(k)`.
- **`os.*`**: `os.println(s)`, `os.eprintln(s)`, `os.readFile(p)`, `os.readLine()` (`String | None`), `os.readBytes(n)` (`String | None`), `os.flush()`, `os.writeFile(p, s)`, `os.args()`, `os.isDir(p)`, `os.exit(code)`.
- **`std.thread`**: `spawn`, `thread.scope(|s| { ... })`, `Pipe[T]` (`send`, `recv`, `trySend`, `tryRecv`, `close`), `Latch[T]`.
- **FFI / GPU**: `extern "C" { fn ... }`, `@repr(c)`, `@gpuLayout(storage | uniform)`, `@export(c | flutter | wasm)`, `unsafe { ... }`.

## 7. CLI & Verification Workflow

```sh
./bin/slc check <file.slc | dir>                  # Fast type + borrow + exhaustiveness check
./bin/slc run <file.slc | dir> [--debug]          # Compile & run (--debug adds ASan/UBSan + bounds)
./bin/slc build <file.slc | dir> [-o out] [-O2]   # Native C23 binary (--portable-c for C99/C11)
./bin/slc fmt <file.slc | dir>                    # Canonical formatter
./bin/slc bindgen --c|--dart|--wgsl <path>        # Generate C / Dart FFI / WGSL bindings
```

## 8. Common Diagnostics (Quick Fix Map)

- `E0101`: Syntax or naming rule violation (see section 0).
- `E0201`: Undefined symbol / type mismatch / `@state` layout violation.
- `E0301`: Use after `move` or escaping closure/slice — use `.clone` or pass by borrow.
- `E0302`: Overlapping mutable borrow (aliasing args or overlapping `view`) — hoist read into a `let` before the `mut` call, or split fields via `view` / `splitAtMut`.
- `E0303`: Change of a `let` variable or of a parameter without `mut`: declare it with `var`, or add `mut` to the parameter (`mut fn` for `self`).
- `E0305`: Cannot mutate while borrowed.
- `E0310`–`E0314`: Thread safety (`@nonsend` across `spawn`, non-`'static` capture outside `thread.scope`).
- `E0315`: `@linear` value dropped without being consumed.
- `E0401`/`E0409`: Non-exhaustive `if` arms or unreachable arm — add `_ =>` or cover all variants/bit patterns.
- `E0412`: Newline started with `-`, `*`, or `&` parsed as new statement — move operator to end of previous line.
- `E0501`: `@gpuLayout` alignment/padding mismatch with WGSL `std430`/`uniform`.
