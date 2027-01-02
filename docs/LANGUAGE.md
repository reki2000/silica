# Silica Language Guide

This guide documents the Silica programming language (`.slc`) as implemented by the self-hosted compiler in `self/`. [GRAMMAR.md](GRAMMAR.md) has the complete grammar, and [LLM_GUIDE.md](LLM_GUIDE.md) provides a compact quick reference.

## 1. Design Principles

Prioritized core principles:

1. **Predictable hardware-close performance & systems practicality (zero-cost abstractions)**:
   No GC, no implicit heap allocations, and no hidden dynamic dispatch — code maps cleanly to hand-written C / assembly performance. Built-in arbitrary-width integers, explicit endian types, `bitstruct`, exhaustive `bits(...)` patterns, SIMD, `@interp`/`become` tail calls, C/Wasm FFI, and backend-independent zero-copy memory handoff cover systems, emulator, and GPU/Wasm workloads end-to-end.
2. **Pragmatic static safety (ownership without lifetime complexity)**:
   Explicit `mut`/`move`, automatic deterministic `drop`, and second-class borrows (slices and `view`s) statically prevent memory errors and aliasing bugs without lifetime annotation noise. Low-level operations are isolated in `unsafe`.
3. **Minimal symbols & keywords with low real-world boilerplate**:
   Unify overlapping mechanisms to keep symbols and reserved words small (`T | E` + `None` unions, flow-sensitive narrowing, unified `if` branching with `=>` / `_ =>`, contextual `is` and built-in `None` without reserving new keywords) while eliminating frequent boilerplate (optional semicolons, `()` omission on reads, `..` cascades, and `or` default/failure coalescing).
4. **"What you see is what runs" transparency & unambiguous grammar for fast compilation**:
   No implicit conversion or copy that can lose information or hide a large cost. What converts by itself is only what cannot change the value: an integer widens to a type that holds all its values (never from an expression that may have wrapped, such as `a * b`), and a union converts to a larger union that contains all its members. Plain data copies at any size, as a small value does; the compiler leaves out a copy that nobody can notice and warns about one over 64 bytes that stays (`W0204`, silenced by writing `.clone`). Narrowing, sign-changing and bit reinterpretation (`bitcast`) stay explicit, and memory layout, control flow, and ownership transfers remain visible in source. An unambiguous grammar (minimal lookahead, local type inference, single-pass linear analysis) keeps compile times fast and the compiler simple enough to self-host (`self/`). `--debug` enables thorough runtime checks with zero release overhead.

### Concrete Syntax Rules

- **No `<...>` in syntax**: Generics, pointers, lists, and maps use square brackets (`List[T]`, `Map[K, V]`, `Ptr[T]`, `struct Arena[T]`).
- **`@` only on declarations**: Attributes such as `@repr(c)`, `@export(flutter)`, `@export(wasm)`, `@interp`, `@state`, `@noncopy`, `@linear`, and `@cc(interp)` decorate declarations, never expressions.
- **A colon after every name**: a `:` always stands between a name and its type or value: `let a: u32`, `struct P { x: f32 }`, `fn f(n: u32) u32`, `P{x: 1}`, `(a: 1, b: 2)`, `enum Color: u8`. A type without a name has none, as the result of a function and the elements of `(u32, Str)`. `slc fmt` adds a missing one.
- **Optional semicolons (parser-side ASI)**: Statements end at `;` or a newline. A line that starts with `.`, `..`, or a binary operator continues the previous one, except for `-`, `*`, and `&`, which are also prefix operators. A leading `(` on a new line always begins a new statement.
- **Explicit `unsafe`**: Raw pointer field access (`ptr->field`), dereference (`*ptr`), pointer indexing (`ptr[i]`), `extern "C"` calls, inline `asm(...)`, and a `bitcast` to or from a pointer, `bool`, `enum`, union, `Str` or slice require an `unsafe` block or `unsafe fn`.

## 2. Program Structure

Every `.slc` file begins with a `package` declaration, followed by optional `import` declarations and top-level declarations. Multiple `.slc` files in the same directory sharing the same `package` name are compiled together as a single package, including split `impl` blocks.

```silica
package minipsp

const RAM_AT: u32 = 0x08800000
const VCST: [4]u32 = [0x3F800000, 0x40000000, 0x40400000, 0x40800000]

pub fn main() {
    os.println("Hello, Silica!")
}
```

### Packages

`import a.b` uses the package in the directory `a/b`, whose files begin with `package b`. The path starts at the parent of the directory that is compiled, or at the directory of the file when a single file is compiled. The packages of a program are therefore directories next to each other:

```
emu/jit/*.slc        package jit
emu/console/*.slc    package console, with `import jit`

slc build --shared emu/console
```

The `pub` declarations of an imported package are used as `jit.Name`: types, constants, functions, enum variants (`jit.Op.Add`) and interfaces (`impl jit.Host for Machine`). An import holds for its own file, and a local variable of the same name hides it. Every declaration of a package has a name space of its own, so two packages may use the same names. In a package, `x.f(y)` finds the free functions of that package only.

- The fields and methods of an imported type are all usable, with or without `pub`.
- A package adds methods to its own types and to built-in types only.
- Packages cannot import each other in a circle, and a program cannot use two packages with the same last name.
- Functions in `extern "C"` blocks and functions with `@export` keep their names in C. Two packages may declare the same C function with the same type. They pass a struct by value, as C does; only an array and a `mut` parameter are pointers.

The program starts at `main`, which takes no parameters. `fn main()` ends with exit code 0, and `fn main() i32` returns the exit code. The system keeps only the low 8 bits on Linux and macOS.

Top-level constants (`const NAME: Type = expr`) support scalars and fixed arrays `[N]T`. The value of a scalar can use the functions of `math` (`const R: f64 = math.sqrt(2.0)`), which the C compiler computes ahead when it optimizes; an element of an array cannot. On `wasm32`, a function that comes from the host runs at each use of the constant. They are read-only and never moved.

## 3. Type System

### Primitive & Numeric Types

| Category | Types |
| :--- | :--- |
| Void & Boolean | `void`, `bool` |
| Arbitrary-width unsigned | `u1`..`u64` (including `u8`, `u16`, `u32`, `u64`) |
| Arbitrary-width signed | `i2`..`i64` (including `i8`, `i16`, `i32`, `i64`) |
| Pointer-sized integers | `usize`, `isize` |
| Floating point | `f32`, `f64` |
| Explicit endian | `u16le`, `u16be`, `u32le`, `u32be`, `u64le`, `u64be`, `i16le`, `i16be`, `i32le`, `i32be`, `i64le`, `i64be` |
| SIMD vectors | `u8x16`, `u16x8`, `u32x4`, `u64x2`, `i8x16`, `i16x8`, `i32x4`, `i64x2`, `f32x4`, `f64x2` |

### Composite, Borrowed & Owned Types

| Kind | Syntax | Ownership |
| :--- | :--- | :--- |
| Fixed array | `[N]T` (e.g. `[65536]u8`) | Copy if `T` is Copy, else Move (`.clone` copies it) |
| Slice | `[]T`, `mut []T` | Second-class borrow (cannot be stored in `struct`/`enum`) |
| Raw pointer | `Ptr[T]`, `mut Ptr[T]` | Copy, non-NULL (`Ptr[T] \| None` is 8B = C `T*`); create via `.asPtr`/`.asMutPtr`; `unsafe` required for `p.field`/`p[i]`; arithmetic `p + n`/`p - n` |
| Function pointer | `fn(T1, mut T2, move T3) -> R` | Copy, and never null; `f.asPtr` makes one and `p(...)` calls it |
| Tuple | `(T1, T2, ...)` or `(a: T1, b: T2)` | 2+ elements only; named elements accessible via `.a` or `.0`; values `(1, 2)` or `(a: 1, b: 2)`; Move if any element is Move; second-class if any element is second-class |
| Tagged union | `T \| E`, `T \| E1 \| E2` | Canonical flattened sum type (`None` last); Move if any member is Move; second-class if any member is second-class. Niche-optimized `T \| None` omits the tag for `u1..u7`, `u9..u15`, `u17..u31`, `u33..u63`, `bool`, `Ptr[T]`, and `fn(...)` |
| Unit absence | `None` (value `none`) | Copy, 0-byte member inside unions |
| String slice | `Str` | Copy for literals (`"..."`, `r"..."`, `"""..."""`, `r"""..."""`); also borrowed from `String` via `.asStr` or implicit `String` → `Str` (borrow-tracked, non-escaping) |
| Owned string | `String` | Move, heap-allocated, NUL-terminated internally; `f"..."` / `f"""..."""` formats into owned `String` with compile-time specs `{expr:[<\|>][0][width][.prec][x\|X\|b\|c]}` (`c` shows the character of a code point, as in `f"{'あ':c}"`; `{{`/`}}` escapes). Unified `.push(...)` accepts `Str`, `String`, `u8`, or `f"..."` (fused in-place with zero temporary allocation) |
| Dynamic array | `List[T]` | Move, heap-backed, recursive `drop` (also used for arenas + index handles) |
| Hash map | `Map[K, V]` | Move, open-addressing (keys: integer, `bool`, `String` or an enum), recursive `drop` |

### Characters & Escapes

A `Str` is a byte string that is UTF-8 by convention. There is no character type: `'あ'` is an untyped integer with the value of the code point (`0x3042`), so `'a'` fits in a `u8` and `let b: u8 = 'あ'` is an error (`E0201`). `==` and `<` `<=` `>` `>=` compare strings byte by byte.

The escapes are `\n` `\r` `\t` `\0` `\\` `\"` `\'`, `\xE3` for a byte, and `\u{3042}` with 1 to 6 hex digits for a character.

## 4. Expressions, Arithmetic & Bit Operations

### Order of Evaluation

The receiver and the arguments of a call, and the operands of a binary operator, are evaluated from left to right, so `f(next(mut c), next(mut c))` passes the first result first, `f(c.n, next(mut c))` passes the old value of `c.n`, and `next(mut c) * 10 + next(mut c)` evaluates the left operand first. An assignment evaluates its value before its place. A compound assignment such as `a[f()] += g()` finds its place first, once.

### Wrapping Arithmetic & Explicit Conversions

- `+`, `-`, `*`, `<<`, `>>`, and compound assignments (`+=`, `-=`, etc.) always wrap modulo $2^W$. Shift amounts are masked by `W - 1` (for `W >= 1`); unsigned `>>` is logical and signed `>>` is arithmetic.
- An integer converts implicitly to a type that holds all its values: `u8` to `u32` or `i16`, `i32` to `i64`, `u32` to `usize`, `usize` to `u64`. This applies to assignments, arguments, results, fields, the branches of an `if`, and the operands of an operator (`x + b` with `x: u32` and `b: u8` is a `u32`). Every other conversion between integers needs to be explicit (`E0201`): to fewer bits, and between signed and unsigned.
- An expression that can have lost upper bits does not widen: `let p: u64 = a * b` with `u32` operands is an error, and so are `+`, `-`, `<<`, `~` and unary `-`. Write `a.u64 * b` for the full product, or `(a * b).u64` for the wrapped one.
- Array/slice/pointer indexing accepts any unsigned integer. Untyped integer literals, `sizeOf(T)` and `offsetOf(T, f)` take the type that the place needs. The size of a type needs at least 32 bits, and is `usize` if nothing decides its type. `slc` warns about a conversion of a literal that the place makes needless, such as `x & (1.u32 << n)` (`W0202`).
- Explicit conversions work as postfix UFCS or prefix calls:
  - Shrinking truncates low bits (`x.u8` / `u8(x)`).
  - Same-width signed/unsigned reinterprets bits.
  - Widening zero-extends unsigned sources and sign-extends signed sources (`rel.i8.i16` reinterprets `u8` as `i8`, then sign-extends to `i16`).
  - In a generic declaration, `x.T` / `T(x)` converts to the type parameter `T` in the same way. An instance with a `T` that is not a number is an error (`E0201`).
  - Endian conversion uses `x.native` / `x.u16be` / `u16be(x)` / `u16be.from(x)`. Direct arithmetic on endian types is rejected (`E0201`).
- Bit reinterpretation uses `bitcast(DstType, src)`. The two types must have the same size (`E0201`), checked again in the generated C so a narrower-pointer target cannot read past the source. The cast is safe only when every bit pattern is a value of both types: numbers, endian types, `bitstruct`s, SIMD vectors, and plain-data arrays, tuples and structs (including `@repr(c)`) built from those. If either side is or contains a pointer, function pointer, `bool`, `enum`, union, `Str` or slice, some patterns are not values, so the cast requires `unsafe` (`E0308`). A type that owns memory or forbids a copy (`String`, `List`, `Map`, a struct with a `drop` or `@noncopy`/`@linear`, or a composite containing one), and a `view`, interface, `void` or `None`, cannot take part at all (`E0201`), not even in `unsafe`.

### Bit, ALU, Math, Memory & SIMD Helpers

- **ALU flags** (`import std.alu`, returns `alu.Flags[T]` `{ val: T, z: u1, h: u1, c: u1, v: u1, n: u1 }`): `alu.addU8` / `alu.subU8`, `alu.addU16` / `alu.subU16`, `alu.addU32` / `alu.subU32`, `alu.addU64` / `alu.subU64`, and signed `alu.addI8`..`alu.subI64`.
- **Text** (`import std.text`, which adds methods to `Str`; a `String` has them too): `s.chars` and `s.charIndices` (code points), `lines`, `split(sep)`, `splitOnce(sep)`, `startsWith`, `endsWith`, `find`, `contains`, `trim`, `parseU64`, `parseI64`, `isUtf8`, `toUtf16`, and `string.pushChar(c)` and `text.fromUtf16(u)`. Nothing requires a string to be UTF-8: `chars` gives `text.REPLACEMENT` (U+FFFD) for each malformed byte, and never reads past the end.
- **Lists** (`import std.list`, which adds methods to `[]T`; a `List` and an array have them too): `xs.sort()` (numbers or strings, the smallest first), `xs.sortBy(fn(x) => x.cost)` (by the number or string that the function gives) and `xs.sortWith(fn(a, b) => ...)` (`true` where `a` comes before `b`). They keep the order of equal elements, and use memory for as many elements while they run (none for up to 12). For a key that is a `String`, give `x.name.asStr`. A `List` also has `xs.truncate(n)`, which keeps the first `n` elements and drops the others, and `xs.append(move ys)`, which moves the elements of another list to the end. `xs.contains(x)` compares with `==`, so it takes a `Str` for a list of `String`.
- **Saturating arithmetic**: `satAdd(a, b)` / `a.satAdd(b)`, `satSub(a, b)` / `a.satSub(b)`.
- **Bit helpers**: `x.bit(n)` (`bool`), `bits.concat(a, b, ...)`, `rol`, `ror`, `rcl`, `rcr`, `clz`, `popcnt`, `rev`, `bits.carryAt(bit, a, b, cin)`, `bits.extract(x, hi, lo)`.
- **Unaligned endian memory ops** (on `[N]u8`, `[]u8`, `mut []u8`, `List[u8]`): `readU16le`, `readU32le`, `readU16be`, `readU32be`, `writeU16le`, `writeU32le`, `writeU16be`, `writeU32be`.
- **Floating-point math** (`f32`/`f64`, UFCS or `math.*`): `sqrt`, `abs`, `floor`, `ceil`, `trunc`, `round`, `isNaN`, `isInf`, `clamp(lo, hi)`.
  - `sin`, `cos`, `tan`, `asin`, `acos`, `atan`, `exp`, `exp2`, `log` (natural), `log2`, `log10`, `cbrt`, `y.atan2(x)`, `x.pow(y)`, `hypot(y)`, `copysign(y)`, `fma(y, z)` (`x * y + z`, rounded once) are the functions of the C library, so the last digits depend on it.
  - `math.pi`, `math.tau` and `math.e` are literals, so they fit `f32` and `f64`.
  - Integers have `min` and `max` too. `math.max(A, B)` of constants works as an array length.
  - `a.min(b)` is `a < b ? a : b` and `a.max(b)` is `a > b ? a : b`: one instruction, and `b` when either is NaN.
  - `floor`, `ceil`, `trunc`, `round` and `fma` are single instructions only with a `--target-cpu` that has them, such as `native`. Without one, `fma` is slower than `x * y + z`.
  - `wasm32` and `wasm32-webgpu` have no C library. The module imports the functions that it uses from `math`, so the host passes `{ env, math: Math }`; `fma` is an error there.
  - A function of the program with the name of one of these (not `sqrt` to `clamp`) comes first.
- **SIMD**: `u8x16.splat(v)`, scalar constructors (`f64x2(a, b)`, `f32x4(a, b, c, d)`, `i32x4(...)`, etc.), `u8x16.load(arr)`, `v.store(mut arr)`, `lut.swizzleDyn(idx)`, constant lane indexing (`v[0]`, `v[1] = x`, `v[2] += y`), elementwise `+`, `-`, `*`, `/`, `&`, `|`, `^`, `<<`, `>>`, `~`, comparisons (`eq`, `ne`, `lt`, `le`, `gt`, `ge`), `mask.select(a, b)`, `min`, `max`, `clamp(lo, hi)`, `abs` (float & signed int), reductions (`any`, `all`, `bitmask`), element conversions (`toF32x4`, `toI32x4`, `toU32x4`, `toF64x2`, `toI64x2`, `toU64x2`, `toI16x8`, `toU16x8`, `toI8x16`, `toU8x16`), saturating narrowing (`packU16Sat`, `packI16Sat`, `packU8Sat`, `packI8Sat`), and widening (`widenLo`, `widenHi`).

### UFCS, Zero-Arg Calls & Cascades

A read looks like a field, and a call that does something shows `()`:

- `()` may be left out of a conversion (`rel.i8.i16`), of a method that only reads its receiver (`x.clz`, `list.len`), and of a function reached through a type or a built-in namespace (`List[u8].new`, `os.argc`).
- Every other call needs `()`: free functions, methods with `mut self` or `move self`, and `b.items.pop()` (`E0201`).

`&f` takes a pointer to a free function. Its type `fn(T1, mut T2) R` lists the modes and the types of the parameters, without names, and leaves out `R` when there is no result. Any value of such a type is called like a function: a variable, a constant, an element (`OPS[i](a, b)`), a result (`pick(n)(a, b)`), or a field (`device.read(addr)`, where the field comes before a method of that name). An argument takes `mut` or `move` as in a direct call.

```silica
const OPS: [2]fn(u32, u32) u32 = [&add, &sub]

struct Device {
    read: fn(u32) u32
}
```

The members of a union follow the whole type, so `fn(u32) -> u32 | None` is an optional pointer. A pointer to an `extern "C"`, `unsafe` or `@cc(interp)` function has a type of its own that `fn(...)` does not accept. Pass such a pointer to C with `bitcast`. `become` needs a direct call.

### Closures

Closures use `fn(params...) => expr` / `fn(params...) { ... }`. Parameter types and modes may be omitted when inferred from an expected `fn(...) -> R` parameter type. In the call of a generic function, the other arguments give the types of the parameters, and the closure can give the type of its result (`xs.sortBy(fn(x) => x.cost)`). In a method of lists, a number without a type is an `i64` for elements with a sign, and has the type of the elements for floats:

```silica
let dbl: fn(u32) -> u32 = fn(x: u32) => x * 2  // non-capturing: plain function pointer
applyU32(23, fn(x) => x + offset)              // capturing: second-class call argument
forEachU32(xs, fn(x) { total += x })           // mutable capture checked by borrowck
```

- **Non-capturing closures** lower to plain static C functions and coerce to `fn(...) -> R` anywhere.
- **Capturing closures** are second-class (`E0301`): they may only be passed directly as arguments to calls expecting `fn(...) -> R` (never stored in structs, variables, or collections, returned, or passed to `spawn`/`become`). Direct calls specialize with a stack-allocated environment struct (zero heap allocation, zero dynamic dispatch), and captured locals are checked as read/`mut` borrows for the duration of the call (`E0302`/`E0305`).

Resolution order for `x.f(args...)` / `x.f`:
1. Direct `struct`/`bitstruct`/`view` field (`bitstruct.raw` included; colliding with a 0-arg method is `E0201`).
2. Numeric/endian type conversion or `.native`.
3. Method from `impl ... for TypeOf(x)`.
4. Built-in UFCS helper (`rol`, `satAdd`, `store`, `swizzleDyn`, etc.).
5. Free function `f(x, args...)` in the same package.

Dart-style `..` cascades sit immediately above assignment `=`:

```silica
cpu.f ..z = r.z ..n = 0 ..h = r.h ..c = r.c
```

Steps may be `..field = expr` (or compound assign), `..[idx] = expr`, or `..method(args)`. Unparenthesized nested cascades on the RHS of a step are rejected (`E0101`). A cascade on an existing variable or field is a statement and has no value. A cascade on a new value yields that value: `let c = Counter{n: 1}..inc()`.

### Discarded Values

An expression statement must have an effect. `a + 1;` and `s.len;` are errors (`E0412`), and so is a call whose result may be an `error`. Write `let _ = save(p)` to discard a value on purpose. A dropped `T | None` is allowed, as in `items.pop()`.

## 5. Declarations

### `struct` & `bitstruct`

```silica
struct Point {
    x: i32 = 0
    y: i32 = 0
}

bitstruct Flags: u8 {
    z: u1 = 0
    n: u1 = 0
    h: u1 = 0
    c: u1 = 0
    _: u4 = 0
}
```

In a `bitstruct`, omitting `[msb:lsb]` packs fields automatically from MSB down to LSB. Explicit bit ranges (`field: u3[7:5]`) are also supported. Total width must cover the backing integer completely with no gaps or overlaps (`E0205`). Named `bitstruct` fields may declare `= IntLit` defaults; wildcard padding `_: u4 = 0` remains fixed.

Struct fields may declare `= expr` defaults (expanded at literal sites). Struct and `bitstruct` literals support:
- Field shorthand when the variable name matches the field name: `Point{x, y}` (equivalent to `Point{x: x, y: y}`).
- Omitted fields with declared defaults are filled automatically: `Point{y: 10}` or `Point{}` (no `..` needed).
- Partial updates use a cascade on a clone: `p.clone ..y = 10` (`..base` is not used).

### `enum` & `type` Aliases

`enum` declares constant / tag enumerations only (payload variants are rejected with `E0101`). An optional `: BackingType` specifies the integer representation (`u8`..`u64`, `i8`..`i64`; defaults to `i32`):

```silica
enum Color: u8 { Red = 0, Green = 1, Blue = 2 }
```

Where the enum is known, `.Variant` is enough: `let c: Color = .Red`, `paint(.Blue)`, `if c == .Green`.

For tagged sum types with data, combine `struct`s with a transparent `type` alias (which may also be generic):

```silica
struct IntLit { val: u64 }
struct Binary { op: u8, lhs: u32, rhs: u32 }
struct Empty {}

type Expr = IntLit | Binary | Empty
type Result[T] = T | IoErr
```

`type` aliases are completely transparent: `Expr` and `IntLit | Binary | Empty` are the same type, and `struct` patterns (`Binary{op, lhs} => ...`) destructure union members directly (unmentioned fields are ignored automatically).

`impl` on a union alias is not allowed; define free functions and call them with UFCS (`e.eval`):

```silica
fn eval(e: Expr) -> u64 = if e {
    IntLit{val} => val
    Binary{lhs, rhs} => (lhs + rhs).u64
    Empty => 0
}
```

### `view`, `interface`, `impl` & Generics

```silica
view CpuBus of GameBoy {
    mut ppu
    mut ram
}

interface Bus {
    fn read8(addr: u16) u8
    mut fn write8(addr: u16, val: u8)
}

impl Bus for CpuBus {
    fn read8(addr: u16) u8 = ...
    mut fn write8(addr: u16, val: u8) { ... }
}
```

- Inside `impl` and `interface`, `self` is implicit: `fn` borrows `self` immutably, `mut fn` borrows `self` mutably, `move fn` consumes `self` by value, and `static fn` declares an associated function without `self` (called as `Type.f(...)`). Modifier order is `Attr* pub? unsafe? (mut | move | static)? fn`. Explicit `self` in parameter lists and `mut`/`move`/`static` on top-level or `extern` functions are syntax errors (`E0101`).
- **Implicit `self.` access**: Inside non-`static` `impl` methods, direct fields and methods of `self` may be accessed without the `self.` prefix (resolution order: locals/params → `self` fields/methods → package constants/functions). This holds for the fields of a `view` too. Implicit `self.` is preferred in concise `impl` blocks, while explicit `self.` is allowed and encouraged in large `impl` blocks (or whenever a local/parameter shadows a field) for clarity.
- **Inferred array length (`[_]T`)**: In `const`, `let`, and `var` declarations with an initializer (including nested `[_][_]T`), `[_]T` infers the fixed array length `N` from the initializer (rejected with `E0201` in positions without an initializer or on empty `[]`).
- **Repeated value (`[value; length]`)**: `[0; 256]` is an array of 256 zeros, and `[[0; 4]; 8]` has 8 rows. The length is a constant, also a parameter such as `N`. The value is evaluated once and copied, so its type must not own memory and must not be `@noncopy` or `@linear` (`E0201`).
- **`@state` serialization**: Annotating a `struct`, `enum`, or `bitstruct` with `@state` enforces compile-time serializability (rejecting raw pointers, function pointers, `usize`/`isize`, heap containers, and non-`@state` user types with `E0201`) and generates `static fn stateSize() usize`, `fn saveState(mut dst: []u8) usize | StateErr` (called as `s.saveState(mut buf)`), and `mut fn loadState(src: []u8) usize | StateErr` using a deterministic, padding-free little-endian wire format (`StateErr` = `BufferTooSmall | InvalidTag`).
- `impl` blocks can be split across multiple files in the same package, and can target primitive and built-in types (`impl u32 { ... }`, `impl Str { ... }`, `impl String { ... }`) to add extension methods, 0-arg getters, and associated `static fn` functions without extra keywords. They can also target an alias of a tuple whose elements have names (`type Chars = (src: Str, pos: usize)`, `impl Chars { ... }`). Two aliases with the same names and types are the same type, so a method that both define is a duplicate (`E0201`).
- `impl []T { ... }` and `impl List[T] { ... }` add methods for lists of any element type. `T` is a name of your choice. A `List` and an array have the methods of `[]T` too, so `self` is the slice of the whole value, and `mut fn` needs a receiver that can change. A method can have more parameters in brackets (`fn fold[A](start: A, add: fn(A, T) -> A) -> A`). The methods cannot be for one element type (`impl []u8`) or `static` (`E0201`).
- Interface-typed parameters are monomorphized automatically at every call site (zero dynamic dispatch overhead).
- User-defined generics use square brackets: `struct Arena[T] { ... }`, `impl Arena[T] { ... }`, `fn swap[T](mut a: T, mut b: T)`. Arguments are inferred, or given explicitly: `id[u64](5)`, and for a method `list.pick[3](x)`. The brackets may leave out the last arguments that the call itself gives. An argument that is neither written nor inferred is an error (`E0201`).
- A generic parameter with a type is a constant. It takes a constant expression and works as an array length:
  ```silica
  struct Ring[T, N usize] {
      items [N]T
  }

  fn texel[PSM u32](x u32) u32 {
      if PSM {
          PSMCT32 => x * 4
          PSMT8 => x
          _ => 0
      }
  }

  let t = texel[PSMT8](7)
  ```

## 6. Control Flow

- **Implicit returns**: The trailing expression of a block (`fn`, `if`/`else`, `unsafe`, branch arm) is its value in non-`void` contexts. Single-expression functions use `fn name(params) RetType = expr`.
- **`if` / `else if` and flow-sensitive type narrowing**:
  Checking a union variable with `x == none`, `x != none`, `x is Type`, or `x is not Type` (including `!`, `&&`, `||`, and diverging guard clauses like `if x == none { return }`) automatically narrows `x` to the proven member or remainder union without introducing a separate variable:
  ```silica
  let val = cpu.readReg(3)
  if val != none {
      val.u64.assertEq(25)
  } else {
      assertTrue(false)
  }
  ```
  Direct reassignment (`x = ...`) or passing `mut x` with the full union type invalidates narrowing; loop bodies pre-invalidate variables mutated inside the loop.
  A variable whose narrowing leaves two or more members goes to the union of exactly these members, as in `if x is A || x is B { let e: A | B = x }`. It also goes to any larger union.
  `pop`, `m[k]` of a map and `remove` give `T | None`. When `T` has `None` already, they give `T`, so `none` stands for a stored `none` as well as for no element; `len` and `has` tell these apart.
- **`for` loops** (the only loop):
  - Condition-only: `for cond { ... }`
  - Infinite: `for { ... }`
  - Half-open range: `for i in 0..<n { ... }`
  - Inclusive range: `for i in 0..=n { ... }`. A loop over a range has one name (`E0201` for `for i, j in a..<b`).
  - The variable of a range has the type of the bounds. When both bounds are untyped constants, as in `0..<4`, the first use that needs another integer type than `usize`, such as `f(i)` for a `u32` parameter or `sum += i`, gives the type, if the bounds fit in it. Otherwise it is `usize`.
  - Collection: `for x in coll { ... }` or `for i, x in coll { ... }` (`[N]T`, `[]T`, `mut []T`, `List[T]`, and `String` and `Str`, which give bytes)
  - Map: `for k, v in m { ... }`. Both names are read borrows, the order is not specified, and `m` cannot change in the loop (`E0302`). Write `_` for a name that is not needed.
  - Any other type that has the method `fn iter()`: the loop calls `iter` once, and then `mut fn next() -> T | None` of its result until that gives `none`. Only `none` ends the loop, so with `T | IoErr | None` the variable is a `T | IoErr`. In `for i, x in e`, `i` counts from 0. The body has no name for the iterator.
  - Collecting: for each value that `for` takes except a range (a value with `iter`, a list, an array, a slice, a string or a map), `e.toList` gives a `List[T]` of the elements, `e.toMap` a `Map[K, V]` of elements `(K, V)` (the last value of a key stays), and `e.toString` a `String` of strings, bytes (`u8`) or characters (`u32`, with `std.text`). So `s.chars.toList` and its part `list[1..<3]` both go back with `toString`. The elements of a map are `(K, V)`, and those of a string are bytes. An iterator hands its elements over; the others keep theirs and give copies, as `clone` does. A `Str` is copied to a `String`, so `"a,b".split(",").toList` is a `List[String]`. Other borrows cannot be collected (`E0201`), and like a loop, these need a name for a value that the iterator borrows (`E0305` for `f().split(",").toList` when `f` gives a `String`). A method or a function of the program with the same name comes first.
  - Elements that can be changed: when the elements are or contain a `mut []T` or a `view` with a `mut` field, the loop is written `for mut p in e` or `for i, mut p in e`, and the body can write through `p`. Without `mut` that is an error, and so is `mut` for other elements (`E0201`). `p` itself never changes (`E0303`), and it cannot leave the body of a loop over an iterator. `_` needs no `mut`.

    ```silica
    type Countdown = (from: u32, step: u32)

    impl Countdown {
        fn iter() -> Countdown = self
        mut fn next() -> u32 | None {
            if from < step { return none }
            from -= step
            from
        }
    }
    ```

    An iterator that borrows is a tuple with names, since a `struct` cannot hold a `Str` or a slice. What `next` takes out of an iterator that holds only plain data and read borrows borrows from the same owner, not from the iterator, so `last = line` can keep it after the loop. The borrow lasts for the loop, so the container cannot change in it (`E0302`), and `for x in make()` is `E0305` if the iterator borrows from the temporary value.
  - 3-clause: `for var i = 0; i < n; i += 1 { ... }`
  - Supports `break` and `continue`, plus labeled loops (`outer: for ... { break outer }`, `continue outer`).
- **Tuples, Unions & Error Propagation**:
  - Destructuring: `let (hi, lo) = cpu.mulU32(a, b)`, indexing `t.0`, `t.1`, and named tuple fields `(index: u32, doubled: u32)` accessible via `.index` or `.0`. A tuple converts by position to one without names, and back; two tuples whose names or order differ do not convert (`E0201`). `let (h, w) = size()` with `fn size() (w: u32, h: u32)` warns (`W0203`).
  - The result of a generic declaration must keep its cases apart: `pop` on a `List[u32 | None]` is an error, since `none` could be the element or the end of the list. The same goes for `T | None` and `T | IoErr` when `T` has that member already. Wrap the element in a `struct` (e.g., `struct Entry { v: u32 | None }`, `List[Entry]`).
  - Unions: `T | E` (a member, or a union whose members are all in the target, converts by itself; not for a `mut` argument, and not inside `List` and other types), `x is Pattern` (with `&&` binding propagation into the RHS of `&&` and the `then` block: `if e is Binary{lhs, rhs} && lhs == rhs { ... }`; elsewhere the names live in the expression, as in `let big = o is v: u32 && v > 9`), `x is A | B`, `x is Error`, `None` type / `none` value, and `or` coalescing on any union containing `None` or `error` types (`A | B | None or fallback` yields `A | B`; diverging RHS `or return ...`, `or break`, `or continue`, and `or os.exit(code)` are supported, as well as failure binding `expr or e => ArmBody` where `e` has the union of stripped `None`/`error` members).
  - **Niche optimization**: `T | None` automatically omits the tag byte for `u1..u7`, `u9..u15`, `u17..u31`, `u33..u63`, `bool`, `Ptr[T]`, and `fn(...)` (e.g., `sizeOf(u31 | None) == 4`, `sizeOf(bool | None) == 1`, `sizeOf(Ptr[T] | None) == 8`).
  - Error types: Declare them with `error enum IoErr { NotFound, Denied }` and `error struct ParseErr { line: u32, msg: String }` (`error` is a contextual top-level keyword). `type AppErr = IoErr | ParseErr` groups them, and a smaller group goes to a larger one by itself. Test or match all error members at once with `x is Error` or `e: Error =>`. Handle or propagate errors in one expression with `parse(s) or e => return e` (or `or e => { log(e); fallback }`), and `None` with `find(k) or return none`. There is no `?` or `??` operator (`E0101`).
- **Unified `if` (statement or expression; boolean, pattern/value, or tagless)**:
  - Simple boolean form: `if cond { ... } else if cond2 { ... } else { ... }`.
  - Pattern / value / union-type form (when the first arm inside `{ ... }` has `=>`): supports integers, characters, strings (`"auto" | "break" => ...`), and constants, ranges of them (`1..=5`, `'a'..='z'`, `0..<LIMIT`), multi-pattern `|` lists (`1 | 2 => 10`), single-line comma-separated arms (`if n { 1 | 2 => 10, 3 => 20, _ => 0 }`), `Enum.Variant` or `.Variant`, struct destructuring (`Binary{lhs, rhs} =>`, `Binary{lhs: l} =>`), tuple patterns (`(a: u32, b: u32) =>`), union type arms (`T =>`, `v: T =>`, `A | B =>`, `pkg.T =>`, `[4]u8 =>`, `buf: [4]u8 =>`), `none`, `bits(...)` patterns, pattern guards (`pat if cond => ...`), and `_ =>` (default/catch-all, narrowing the scrutinee to remaining uncovered members). Multi-statement arm bodies (or `let`/`var`/`for`/`defer`) use `{ ... }`.
  - `if mut value { ... }` lets the names of the patterns change the parts of the value in place. The value must be a variable or a part of one (`m[k]` of a map too), of a union, struct or tuple type, that may change (`E0303`):
    ```silica
    if mut shape {
        Circle{r} => r += 1        // changes `shape`
        b Box => b.name.push("!")
        none => {}
    }
    ```
  - Tagless conditional form: `if { cond1 => val1, cond2 => val2, _ => val3 }`.
  - `bits(...)` patterns check total width (`E0401`), unreachable/shadowed arms (`E0409`), and exhaustiveness (`E0410`):
    ```silica
    if op {
        bits(00, dst u3, 110) => ...
        bits(01, dst u3, src u3) => ...
        bits(10_000, src u3) => ...
        bits(11, _ u6) => ...
    }
    ```
  - A field of `bits(...)` has a type, or only a number of bits. With a type, the variable has that type, and a signed type extends the sign. With a number, the variable has the type of the matched value, so that later arithmetic needs no conversion.
  - `let bits(...)` takes the fields of an integer without a branch. It has only named fields and ignored ones (`_: 5`), and they must cover the whole integer (`E0401`). `var bits(...)` gives variables that can change.
    ```silica
    let bits(op 6, rs 5, rt 5, imm i16) = ins   // ins is u32: op, rs and rt are u32, imm is i16
    ```
- **`inline if`**: Makes a constant of a runtime value. `inline if x { ... }` gives each integer in its patterns an arm of its own with a copy of the body, and `x` is a constant in that copy, so it can be a constant argument. In the `_ =>` arm, `x` keeps its runtime value. `x` must be the name of a variable, and there can be up to 256 values:
    ```silica
    inline if format {
        0..=15 => unpackLoop[format](src)   // 16 instances of `unpackLoop`
        _ => unknown(format)
    }
    ```

## 7. Ownership, Borrowing & `view`s

Parameters default to immutable borrow. Writable borrows require `mut` at both declaration and call site; ownership transfer uses `move`. This includes slices, so that a call shows each argument that it can change:

```silica
fn append(mut dst: List[String], move item: String) {
    dst.push(move item)
}

fn fill(mut dst: []u32, value: u32) {      // `dst` is a `mut []u32`
    for i in 0..<dst.len { dst[i] = value }
}

fill(mut buf, 0)                         // `buf` is a `var` array, and the call changes it
fill(mut buf[4..<8], 1)
```

A slice parameter that changes its elements is written `mut s: []T`. The type `mut []T` stays for results, tuples, `let` and function pointers. A method receiver needs no `mut` at the call.

A `let` variable, a parameter without `mut` or `move`, a loop variable, and a name that a pattern binds cannot change (`E0303`). This covers assignment to the variable or to a part of it, a `mut` argument, a call of a `mut fn`, `&mut`, and a `mut []T` slice of an array. What a pointer, a slice or a `view` gives access to follows the mode of that pointer, slice or `view`, so `s[0] = 1` is right for a parameter `mut s: []T`.

- Any type transitively owning `List[T]`, `Map[K, V]`, or `String` is Move and receives a generated `slc_drop_*` function called automatically in reverse scope order on block exit, `return`, `break`, and `continue`.
- **`defer`**: `defer expr` or `defer { ... }` schedules arbitrary cleanup at the end of the enclosing block in exact LIFO order interleaved with automatic `drop`s (runs on normal exit, `return`, `break`, and `continue`; `return` is forbidden inside `defer`).
- **Temporary values**: A value that owns memory needs a name before a part of it is read. Write `let a = f()` and then `a[0].len`, as `f()[0].len` is `E0305`. A slice of a temporary value is `E0305` too. Methods and arguments take a temporary value as it is, as in `f().len`, and parts of plain data are fine, as in `position().x`.
- **Copy, borrow or `move`**: The size of a type does not change what code means.

  | Type | `let c = s` | `var c = s`, `x = s`, `P{a: s}`, `[s]` |
  |---|---|---|
  | Plain data: owns no memory and is not `@noncopy` | copy | copy |
  | Any other type | borrow | `move s` or `s.clone` (`E0305`) |

  - `move` can be left out when a function returns a variable of its own, also in a tuple (`return (a, b)`), and when a block gives a variable declared in it.
  - `or` takes the value out of its operand without `move` (when binding `x or e => ...` on an existing variable, `e` borrows `x` unless written `move x or e => ...`, matching `if` pattern bindings: `x` cannot be overwritten or moved before the last use of `e` (`E0302`), and a `Str` taken from `e` cannot escape (`E0301`). The same holds for a place behind a raw pointer, as in `p.res or e => ...`; only a temporary operand or `move` makes `e` owned, so `parse(s) or e => return e` still propagates the error).
  - The compiler leaves out the copy of `let c = s` if `s` does not change while `c` is in use. A copy of more than 64 bytes that stays gives a warning (`W0204`); write `s.clone` if it is intended.
- **Map elements**: `m[k]` reads and `m[k] = v` writes. There is no `get` or `set`. `Map[K, V].withCap(n)` makes a map that takes `n` keys without growing.
  - `m[k]` is a `V | None`, and `none` means that the map has no such key. It never stops the program, unlike `xs[i]` of a list.
  - `m[k] = v` adds the key or replaces its value. It only reads `k`, which stays usable, and a new key is copied into the map, so the map never borrows from `k`. `m[move k] = v` gives the map the `String` itself. A value that is a variable owning memory needs `move`, as in any assignment: `m[name] = move xs`.
  - `m[k] += 1` is an error, since there may be no value to add to: write `m[k] = (m[k] or 0) + 1`. `m[k] = none` does not remove a key: use `m.remove(k)`.
  - `if mut m[k] { v: V => ..., none => ... }` changes the value in the map in place. It does not work when `V` is a union or a `T | None`.
  - When `V` owns memory the map keeps the value, and `m[k]` borrows from `m`: `let g = m[k]`, `if m[k] { v: V => ..., none => ... }` and a read argument are fine, and `m` cannot change while the result is in use (`E0302`). To store it, to return it, or to use it with `or`, clone it in an arm or take it with `m.remove(k)` (`E0305`).

  ```silica
  counts[word] = (counts[word] or 0) + 1
  if !lines.has(word) { lines[word] = List[u32].new }
  if mut lines[word] { l: List[u32] => l.push(n), none => {} }
  ```
- **`toString`**: It always gives a `String`. A `toString` of your own with another result is an error (`E0201`).
- **Explicit copies**: These methods copy plain data:
  - `value.clone` copies an array or a struct: `saved = regs.clone`.
  - `list.clone` copies a `List[T]` into a new one, and `map.clone` a `Map[K, V]`. `T` and `V` are plain data, `String`, or such a list or map.
  - `dst.copyFrom(src)` copies an array or a slice over another: `b[0..<n].copyFrom(a[4..<4 + n])`. The lengths must be equal. This is checked at compile time for two arrays and otherwise at run time, in release builds too.
  - `s.copyWithin(from, to, count)` copies elements inside one array or slice. The ranges may overlap, and their bounds are always checked.
- **Local borrows**: `let x = place` borrows a value that is not plain data for reading, a variable too, without moving it; `let x = mut place` creates a second-class mutable local borrow (NLL-tracked, non-escaping) to mutate a nested field or collection element (`let p = mut items[i]; p.x += 1`). `var x = mut place` is forbidden (`E0101`). A value that owns memory cannot leave the borrow: after `let s = p.name`, `return s` and `list.push(s)` are `E0305`; write `s.clone`, or `let s = move p.name`.
- **Ranges**: `x[a..<b]` of an array, a slice or a `List[T]` is a slice, and of a `Str` or a `String` a `Str` of the bytes `a..<b`, which may cut a character. Nothing is copied. For a `List` and a string, release builds check the bounds too; for an array and a slice only debug builds do. A slice that changes its elements is `mut xs[a..<b]` as an argument, and `let s = mut xs[a..<b]` or `let s: mut []T = xs[a..<b]` as a variable.
- **Implicit slice & `Str` borrows**: Fixed arrays `[N]T` convert implicitly to `[]T` (and `mut []T` when mutable) at call sites and bindings. Owned `String` borrows implicitly as `Str` (or explicitly via `.asStr`).
- **Second-class borrows**: `Str`, slices (`[]T`, `mut []T`) and `view`s cannot be stored in a `struct` or `enum` field, a `List`, a `Map` or an `Own` (`E0301`), not even a literal; store a `String`. They can be in a local variable, a tuple, an array, `T | None` and a constant (`const NAMES: [2]Str = ["a", "b"]`).
  - The owner cannot change or move while the borrow is in use (`E0302`): after `let v = o.asStr`, `o.push("x")` is an error if `v` is used later. The result of a call borrows each argument that it can come from, as in `let v = trim(o)`.
  - A function can return a `Str` that is a literal or comes from its arguments, but not one of a local `String` (`E0301`).
  - A temporary value lives until the end of the expression that uses it. So `g(f(name()))` is right, where `name` gives a `String` and `f` a `Str` of it, and so are `f(name()) == "x"` and `f(name()).len`. A borrow that would outlive the expression is `E0305`: `let v: Str = f(name())`, a result, a name that a pattern binds, and the value of a `for`. The value of a block and a `view` cannot borrow a temporary value either.
- **Names that a pattern binds** act like `let`, also after `is`. Plain data is copied. A part that owns memory is borrowed, so the matched value cannot change before the last use of the name (`E0302`). A guard cannot change the matched value. With `if mut value`, each name is a mutable borrow of its part, plain data too, as with `let x = mut place`.
- **Last-use borrow release (NLL)**: Local borrows (including tuple bindings from `splitAt` / `splitAtMut`) end after their last use in the enclosing block, allowing subsequent mutations of the owner without extra `{ ... }` scopes.
- **Single-receiver borrow returns**: Methods (`fn` / `mut fn`, and free functions with at most one borrowed parameter) may return `[]T`, `mut []T`, or a `view`, and any function may return a `Str` (e.g., `mut fn cpuBus() CpuBus = self`). Returning a borrow derived from a local variable or with an ambiguous origin is rejected (`E0301`).
- **Disjoint slicing, swapping & endian reinterpret views**:
  - `s.splitAt(mid)` -> `([]T, []T)` and `s.splitAtMut(mid)` -> `(mut []T, mut []T)` split an array or slice at `mid` (bounds-checked in release builds too); the two halves from `splitAtMut` are tracked as disjoint from each other while overlapping `s`.
  - `s.swapAt(i, j)` swaps two elements of an array, a slice or a `List` in place (works for any `T`, including Move and `@linear` types; bounds-checked in release builds too).
  - Byte containers (`[N]u8`, `[]u8`, `mut []u8`) provide `.asU16le`, `.asU16be`, `.asU32le`, `.asU32be`, `.asU64le`, `.asU64be` (and signed `i16..i64` plus `...Mut` variants) returning packed, `may_alias` endian slices (`len = byteLen / sizeof(E)`) with zero UB and full borrow tracking.
- **Partial move & refill**: Moving out a single field (`let x = move s.field`) leaves sibling fields usable, and plain assignment (`s.field = newVal`) refills the moved field so the whole struct becomes usable again.
- **`@linear` resources**: A `@linear` struct (implies `@noncopy`) must be explicitly consumed (`move`) on every non-diverging path before leaving scope, returning, `break`, `continue`, or overwriting; discarding with `_` or as an expression statement is also rejected (`E0315`). A `move fn` method on a `@linear` struct consumes `self` (provided its fields are not `@linear`).
- Overlapping mutable+mutable or mutable+immutable borrows/views are rejected (`E0302`). A number, `bool`, raw pointer or enum without payload that a call takes as a copy may come from a `mut self` receiver, as in `push(last)`. It is read before the call. A later argument cannot change the owner of a `Str`, a slice or a list element that comes before it: `f(s, g(mut s))` is an error when `f` takes a `Str`.

## 8. Low-Level & FFI Features

- **Raw pointers**: `ptr->field`, `*ptr`, and `ptr[i]` require `unsafe` (`E0308`). `.` never auto-dereferences raw pointers.
- **Inline assembly**: `asm("template", in("reg") x, out("reg") y)` inside `unsafe`.
- **Tail-call dispatch**: `@interp` functions use `become callee(args...)` to guarantee tail calls (`__attribute__((preserve_none))` + `__attribute__((musttail))` under Clang C23; plain `return` under `--portable-c`). `become` forbids escaping local borrows or skipping live drops (`E0306`).
- **C / Flutter / Wasm exports**: `@repr(c)`, `@export(C)`, `@export(flutter)`, `@export(wasm)`, and `extern "C" { fn ... }`.
- **WebAssembly targets**: `--target=wasm32` (`wasm32-unknown-unknown`) emits freestanding reactor C with `SLC_WASM_FREESTANDING`, SIMD128, tail calls (`return_call`), and exported `slc_alloc`/`slc_free`. `--target=wasm32-webgpu` adds the GPU commands of `std.gpu` and writes the host `<out>.webgpu.mjs` next to the output. `--target=wasm32-wasi` (`wasm32-wasip1`) targets WASI. A link needs `wasm-ld`, and `std.thread` is not available on these targets. Use `--target-cpu <cpu>` to pass `-march=<cpu>` (native) or `-mcpu=<cpu>` (`wasm32*`).
- **Debug runtime checks (`--debug`)**: Enables `-O0 -g` by default, `file:line` diagnostics, bounds checks (fixed array, slice, slice range, SIMD `load`/`store` on slices), integer `/` & `%` zero-division and signed overflow checks (while `+`, `-`, `*`, `<<`, `>>` remain wrapping), `NULL` checks on raw pointer operations in `unsafe`, unreachable traps, `debugAssert` / `debugAssertEq`, and ASan+UBSan on native non-shared non-Windows executables (on Windows, `-DSLC_DEBUG` runtime checks are enabled without `-fsanitize=address,undefined`).
- **Bounds checking policy**: Constant out-of-bounds array indices (`[4]T` indexed by `9`) and constant invalid slice bounds (`a[2..<9]`, `a[3..<1]`) are rejected at compile time (`E0201`). Dynamic fixed-array and slice bounds checks run under `--debug` only (omitted in release builds for zero overhead); `List[T]`, `readU*le` / `writeU*le`, `copyFrom` and `copyWithin` always check bounds.
- **Compound shift assignments, attributes, and layout queries**: `<<=` and `>>=` compound assignments follow the same wrapping/masked shift rules as `<<` and `>>`. Unknown `@attr` attributes and invalid `@inline` arguments are compile-time errors (`E0201`); supported function attributes include `@inline` / `@inline(always)` / `@inline(never)`, `@interp`, `@cc(...)`, and `@export(...)`. `@inline` and its arguments pass the request on to the C compiler, and `@inline(always)` is only a hint in a debug build. Fixed array lengths accept compile-time constant integer expressions (`[N * 2]T`). `offsetOf(StructType, field)` returns the C field byte offset (`usize`).
- **GPU & WebGPU (`std.gpu`)**: Import `std.gpu` to access `gpu.*` handles (`Device`, `Buffer[T]`, `Ring[T]`, `Lease[T]`, `ParamRing[T]`, `ReadbackRing[T]`, `MappedRead[T]`, `Texture`, `Sampler`, `Surface`, `KernelSet`, `Encoder`, `ComputePass`, `DirtyPages`) as well as backend-independent zero-dependency adapters (`MappedRing[T]`, `MappedLease[T]`, `MappedParamRing[T]`, `CmdTape`). Structs annotated with `@repr(c) @gpuLayout(storage | uniform)` are verified byte-for-byte against WGSL layout (`E0501`). Built-ins `sizeOf(T)`, `offsetOf(T, field)`, and `unsafe { sliceFromRaw(ptr, count) }` support zero-copy staging buffers, and `slc bindgen --wgsl` emits matching WGSL structs and `bitstruct : u32` accessors. Use `--target=wasm32-webgpu` to emit the command-tape backend with a sibling `.webgpu.mjs` bridge.

### Threads (`std.thread`)

`import std.thread` adds threads that talk through queues. A program without this import contains no thread code.

```silica
import std.thread

fn deviceMain(move rx: thread.PipeReceiver[ToDevice], move tx: thread.PipeSender[FromDevice]) {
    var pipe = move rx
    var out = move tx
    for {
        let m = pipe.recv() or break      // waits; `none` when the sender is gone
        if m {
            Data => feed(pipe.data)        // the bytes that came with the message
            Mark{n} => out.send(Reached{n})
        }
    }
}

let (toDevice, rx) = thread.Pipe[ToDevice].new(4096, 1 << 20)
let (tx, fromDevice) = thread.Pipe[FromDevice].new(256, 0)
let h = spawn deviceMain(move rx, move tx)
```

- **`spawn f(args)`** runs a direct call of a function or a method on a new thread and gives a `thread.JoinHandle[R]`, or a `thread.Handle` when the function has no result. `join()` waits and takes the result. Dropping the handle waits too, so a thread never outlives it. The handle must be bound (`E0314`). `spawn` is a word with this meaning only in front of another name.
- **`thread.scope { ... }`** opens a lexical parallel scope where `spawn` may borrow outer variables (`[]T`, `mut []T`, `view`, read/`mut` parameters) because all handles created inside the scope cannot escape it (`E0310`) and are joined before the block exits. Conflicting mutable borrows across scoped `spawn` calls or the main thread are rejected (`E0302`).
- **Arguments** of an unscoped `spawn` are values of the thread: a parameter is either Copy or `move` (`E0311`). Slices and views cannot go to an unscoped thread (`E0310`). A raw pointer needs an `unsafe` block around the `spawn`, or a struct with `@unsafeSend` around the pointer (`E0313`). A struct with `@nonsend` stays on its thread.
- **`thread.Pipe[T].new(count, bytes)`** gives the two ends of a queue with one sender and one receiver. It holds `count` messages, and `bytes` bytes for the data that comes with them. `T` is plain data (`E0310`).
  - `send(v)` and `sendWith(v, data)` wait while the pipe is full, and return `false` when the receiver is gone. `trySend` and `trySendWith` return `false` instead of waiting.
  - `recv()` waits for a message, and returns `none` when the sender is gone and the pipe is empty. `tryRecv()` returns `none` instead of waiting.
  - `data` is the data of the last message. It is a borrow of the receiver, so it cannot be used after the next `recv`. The place of a message is free again only at the next `recv`.
  - The program stops when the data of one message is larger than `bytes`.
- **`thread.Latch[T].new(v)`** gives the two ends of a place for one value, which a new one replaces. `send(v)` never waits. `load` reads the present value, which stays. `recv()` waits for a value that this receiver has not got yet, so it can miss values in between. `share()` makes another receiver.
- **End**: dropping or closing an end ends the other one. `close()` is needed when the handle of the thread is dropped before the end of the pipe, because the thread would wait for a message and the handle for the thread.

A thread that waits looks at the queue for a short time and then sleeps.

## 9. Built-in Helpers & Diagnostic Codes

### `os.*` & Runtime Helpers

- `os.argc`, `os.argv(i)`
- `os.readFile(path)` (`String | None`), `os.writeFile(path, content)` (`bool`)
- `os.readLine()` (`String | None`) reads the next line of the standard input without its line ending, and gives `none` at the end
- `os.readBytes(n)` (`String | None`) reads the next `n` bytes of the standard input. It gives fewer at the end, and then `none`
- `os.flush()` writes the buffered standard output, for a program that answers another one
- `os.exec(cmd)` (`i32`), `os.execArgs(args: List[String])` (`i32`)
- `os.print(s)`, `os.println(s)`, `os.eprint(s)`, `os.eprintln(s)`, `os.exit(code)`
- `os.isDir(path)` (`bool`), `os.listDir(path)` (`List[String] | None`, sorted, excluding `.` and `..`)
- `os.removeFile(path)` (`bool`), `os.mkdirAll(path)` (`bool`), `os.pid` (`u64`)
- `os.exePath()` (`String`) gives the path of the running program with `/` between its parts, or an empty string when the system does not tell it
- Runtime helpers: `printU64`, `printI64`, `printHex`, `assertEq` (polymorphic: integers, `bool`, `enum`, `Str`/`String`), `assertTrue`, `debugAssert` (eliminated in release), `debugAssertEq` (polymorphic, eliminated in release)

### Diagnostic Error Codes

| Code | Meaning |
| :--- | :--- |
| `E0101` | Syntax / parse error (including unparenthesized nested cascade RHS) |
| `E0199` | Valid syntax that the self-hosted compiler does not implement yet |
| `E0201` | Name resolution, type error, implicit integer conversion, endian arithmetic, field/0-arg method collision, unknown `@attr`, or constant out-of-bounds array/slice bounds |
| `E0205` | `bitstruct` bit-width mismatch, gap, overlap, or out-of-range bit index |
| `E0206` | Invalid `view` target, missing/duplicate field, or invalid sub-view |
| `E0301` | Second-class borrow (`Str`, `[]T`, `mut []T`, `view`) stored in a `struct`/`enum` field or a collection, or outliving its owner, escaping capturing closure, dangling local borrow return, or ambiguous borrow return origin |
| `E0302` | Borrow / `view` / `thread.scope` disjoint-path exclusivity violation |
| `E0305` | Ownership / use-after-move violation, or a value that owns memory moves out of a place that is only borrowed (a read parameter, a `[]T`, or a pattern binding of a value without `move`) |
| `E0306` | `become` (`musttail`) local borrow escape or live un-dropped owned value |
| `E0308` | `unsafe` boundary violation (`->`, `*p`, `p[i]`, `extern "C"`, `asm(...)`, or a `bitcast` involving a pointer/`bool`/`enum`/union/`Str`/slice outside `unsafe`) |
| `E0310` | A borrow, a `@nonsend` type, a value that owns memory where another thread or a pipe would get it, or a scoped thread handle escaping `thread.scope` |
| `E0311` | An argument of an unscoped `spawn` that the thread would borrow instead of own |
| `E0313` | A raw pointer that goes to another thread outside `unsafe` |
| `E0314` | The handle of `spawn` is not bound |
| `E0315` | Unconsumed, discarded, or overwritten `@linear` value |
| `E0401` | `bits(...)` pattern width mismatch vs scrutinee width |
| `E0409` | Unreachable arm (shadowed by preceding arms, or a repeated value) |
| `E0410` | Non-exhaustive branching `if` (missing concrete value, or missing `_ =>` on a tagless form used as a value) |
| `E0412` | Expression statement without effect, or a dropped value that may be an `error` |
| `E0501` | `@gpuLayout(storage|uniform)` or `@gpuPod` host/WGSL layout mismatch or disallowed field type |
