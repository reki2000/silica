# Silica Shared Compiler Contracts

This file is the single source of truth shared across all packages of the `silica` Go module (repository root).

## 1. File & Module Structure
- Go module: `silica` (Go 1.24+, stdlib only, zero external dependencies)
- Backend: `/usr/bin/clang -std=c23` (Clang 21.1.8 with `__attribute__((preserve_none))`, `__attribute__((musttail))`, `ext_vector_type(N)`, `__builtin_add_overflow`, `__builtin_bswap*`, inline asm, `-shared -fPIC`)
- Source extension: `.slc`

## 2. Core Design Principles (v0.2 Simplified Syntax)
- **No `<...>` anywhere in syntax** (no generic parameter lists, no turbofish, no `Own<T>`, no `vec<T, N>`).
- **No `@` in expressions** (`@` is strictly for declaration attributes like `@export(flutter)`, `@interp`, `@noncopy`, `@state`, `@linear`, `@repr(c)`).
- **No colons in bindings/fields/params/`bitstruct`/`bits(...)`** (`name Type`). Colons `:` appear only in `Struct{field: val}` and `bitstruct Name : Backing`.
- **Parser-side ASI (optional semicolons)**: `lexer.Token.AfterNL` is `true` whenever whitespace or comments since the previous token contained a `\n`. A statement ends at `;` or such a newline. A line that starts with `.`, `..`, `->`, or a binary operator that cannot start an expression continues the previous one. See [GRAMMAR.md](GRAMMAR.md#2-lines).
- **Default two's-complement wrapping arithmetic**: `+`, `-`, `*`, `<<`, `>>`, `+=`, `-=`, etc. always wrap modulo $2^W$ (shifts mask amount by `W-1` for `W >= 1`, unsigned `>>` is logical, signed `>>` is arithmetic). `+%`, `-%`, `*%`, `<<%`, `>>%`, `+|`, `-|`, `+%=`, `-%=` are removed. Saturating arithmetic uses `satAdd(a, b)` / `satSub(a, b)`.
- **No integer bit-slice `x[15:8]`**: `[]` is exclusively for arrays, slices, and raw pointers.
- **Raw pointer field access uses `->`**: `ptr->field` (no automatic dereference on `.`). `ptr->field`, `*ptr`, and `ptr[i]` all require `unsafe` (`E0308`).
- **UFCS + omitted `()`**: `()` may be left out of a conversion (`rel.i8.i16`), of a method that only reads its receiver (`x.clz`, `list.len`), and of a function reached through a type or a built-in namespace (`List[u8].new`, `os.argc`). Every other call needs `()`: free functions, methods with `mut self` or `move self`, and `list.pop()` (`E0201`). `&f` takes a function pointer of the type `fn(T1, mut T2) R`, and `p(...)` calls it. A struct/bitstruct/view cannot declare both a field and a 0-arg method with the same name (`E0201`).
- **Dart-style `..` cascade**: Precedence sits immediately above assignment `=`. Steps are `..field = expr` (or compound assign), `..[idx] = expr`, and `..method(args)` / `..method`. Unparenthesized nested cascades on the RHS of a cascade step are forbidden (`E0101`). On an LValue target the cascade must be a statement of its own (`E0201` otherwise), and its steps mutate in place. On an RValue target, steps mutate a temporary and evaluate to that value.
- **One branch construct, `if` (boolean, `if x { pat => val, _ => val }`, `if { cond => val, _ => val }`) + implicit return**: Trailing expression of a block (function body, `if`/`else`, `unsafe`, branch arm) is the block's value in non-`void` contexts. Single-expression functions support `fn name(params) RetType = expr`.

## 3. Grammar and Built-ins

The grammar is in [GRAMMAR.md](GRAMMAR.md).

### Conversions, UFCS, and Built-ins (no `@`, no `<...>`)
- **Explicit numeric/endian conversions** (postfix `x.u8` / `x.i16` / `x.native` OR prefix `u8(x)` / `i16(x)`):
  - Shrinking integer: truncates low bits.
  - Same-width integer (signed<->unsigned): two's-complement bit reinterpret.
  - Widening integer: zero-extends if source is unsigned, sign-extends if source is signed. (So `rel.i8.i16` reinterprets `u8` as `i8`, then sign-extends to `i16`!)
  - Endian `.native()` / `.native` converts `u16be`/`u32le`/etc. to host integer; `x.u16be` / `u16be(x)` / `u16be.from(x)` converts host integer to endian type.
  - Direct arithmetic on endian types remains `E0201`.
  - Implicit conversion between two distinct typed integers remains `E0201` (except unsigned int indexing `[i]` and untyped int literals).
- **Pointer/bit reinterpret**: `bitcast(DstType, src)` (e.g., `bitcast(*mut GameBoy, ptr)`).
- **ALU flags** (materializes `AluFlags_u8` etc. `{ val T, c u1, v u1, z u1, n u1, h u1 }`):
  - `alu.add(a, b, cin)` / `a.aluAdd(b, cin)`
  - `alu.sub(a, b, bin)` / `a.aluSub(b, bin)`
- **Bit helpers**:
  - `bits.concat(a, b, ...)`
  - `bits.rol(x, n)` / `x.rol(n)`
  - `bits.ror(x, n)` / `x.ror(n)`
  - `bits.rcl(x, c)` / `x.rcl(c)`
  - `bits.rcr(x, c)` / `x.rcr(c)`
  - `bits.clz(x)` / `x.clz`
  - `bits.popcnt(x)` / `x.popcnt`
  - `bits.rev(x)` / `x.rev`
  - `bits.carryAt(bit, a, b, cin)`
  - `bits.extract(x, hi, lo)`
- **Saturating arithmetic**:
  - `satAdd(a, b)` / `a.satAdd(b)`
  - `satSub(a, b)` / `a.satSub(b)`
- **SIMD** (`u8x16`, `u16x8`, `u32x4`, `u64x2`, `i8x16`, `i16x8`, `i32x4`, `i64x2`, `f32x4`, `f64x2`):
  - `u8x16.splat(v)`, `u8x16.load(arr)`, `v.store(mut arr)`, `lut.swizzleDyn(idx)`, elementwise `&`, `|`, `^`, `+`, `-`, `*`.
- **Safe runtime helpers** (prefix or UFCS):
  - `printU64(v)` / `v.printU64`
  - `printI64(v)` / `v.printI64`
  - `printHex(v)` / `v.printHex`
  - `assertEq(got, want)` / `got.assertEq(want)`
  - `assertTrue(cond)` / `cond.assertTrue`
- **UFCS resolution order for `x.f(args...)` / `x.f`**:
  1. Direct struct/bitstruct/view field (`bitstruct.raw` included; field vs 0-arg method collision is `E0201`).
  2. Type conversion (when 0 args and `f` is a numeric/endian type name or `native`).
  3. Method defined via `impl ... for TypeOf(x)`.
  4. Built-in UFCS helper (`aluAdd`, `aluSub`, `rol`, `ror`, `rcl`, `rcr`, `clz`, `popcnt`, `rev`, `satAdd`, `satSub`, `printU64`, `printI64`, `printHex`, `assertEq`, `assertTrue`, `store`, `swizzleDyn`).
  5. Free function `f(x, args...)` in the same package.

### Names in brackets, discarded values, and enum shorthand
- `X[A, B]` is an index, a generic type, or explicit type arguments. `hir` decides by name resolution. Parsers do not look at the case of a name.
- Constant generic parameters (`struct Ring[T, N usize]`, `fn texel[PSM u32](...)`) take constant expressions and are part of the monomorphized name.
- `.Variant` and `.Variant(args)` take the enum from the expected type: a declared type, a parameter, a return type, the other side of `==`/`!=`, or a scrutinee.
- An expression statement without effect is `E0412`. So is one that drops a union with an `error` member. `let _ = expr` discards a value on purpose. A dropped `T | None` is allowed.
- Branch arms accept integers, characters, and constants, alone or as `lo..=hi` / `lo..<hi`, joined by `|`.

## 4. Diagnostic Code Contract
- `E0199`: Stage 1 only. The syntax is valid, but the self-hosted compiler does not implement it yet.
- `E0101`: Syntax / parse error (including unparenthesized nested cascade RHS)
- `E0201`: Name resolution / type error / implicit integer conversion forbidden / direct arithmetic on endian type / field vs 0-arg method collision
- `E0205`: `bitstruct` bit-width shortfall, gap, overlap, or out-of-range bit index
- `E0206`: `view` target invalid, missing field, duplicate field, or invalid sub-view
- `E0301`: Second-class borrow violation (`[]T`, `mut []T`, or `view` stored in `struct`/`enum` field, escaping capturing closure, dangling local borrow return, or ambiguous borrow return origin)
- `E0302`: Borrow / `view` / `thread.scope` disjoint-path exclusivity violation (mutable+mutable or mutable+immutable overlap)
- `E0303`: Change of a `let` variable, a parameter without `mut`, a loop variable, or a pattern binding
- `E0305`: Ownership / use-after-move violation / part of a temporary value that owns memory, as in `f()[0].len` / slice of a temporary value
- `E0306`: `become` (musttail) local borrow escape or live un-dropped `Own[T]` violation
- `E0308`: `unsafe` boundary violation (raw pointer `->` / `*p` / `p[i]`, `extern "C"` call, or `asm(...)` outside `unsafe`)
- `E0310`: Value that cannot go to another thread (a borrow in unscoped `spawn`, a `@nonsend` type, an owner of memory in a pipe or a latch, or a scoped thread handle escaping `thread.scope`)
- `E0311`: Argument of unscoped `spawn` that the thread would borrow
- `E0313`: Raw pointer that goes to another thread outside `unsafe`
- `E0314`: Handle of `spawn` that is not bound
- `E0315`: Unconsumed, discarded, or overwritten `@linear` value
- `E0401`: `bits(...)` bit-pattern total width mismatch vs scrutinee width
- `E0409`: `bits(...)` unreachable arm (shadowed by union of preceding patterns)
- `E0410`: branching `if` non-exhaustive (concrete uncovered value in binary and hex, or a tagless form in value position without `_ =>`)
- `E0412`: Expression statement without effect, or a dropped value that may be an error

## 5. Package API Contracts (unchanged for `span`, `pat`, `bindgen`)
- `internal/span`: unchanged.
- `internal/pat`: unchanged.
- `internal/bindgen`: unchanged.
- `examples/sm83/sm83.slc` exports (`@export(flutter)`):
  - `gb_create() *mut GameBoy`
  - `gb_destroy(gb *mut GameBoy)`
  - `gb_load_rom(gb *mut GameBoy, data *const u8, len usize)`
  - `gb_step(gb *mut GameBoy) u32`
  - `gb_get_a(gb *const GameBoy) u8`
  - `gb_get_pc(gb *const GameBoy) u16`
  - `gb_get_flags(gb *const GameBoy) u8`
  - `gb_colorize_row(indices *const u8, palette *const u32, out_rgba *mut u32)`


---

## 6. Silica v0.3 Extensions (PSP-Scale Cores & Stage 1 Self-Hosting)

v0.3 adds the following features. [GRAMMAR.md](GRAMMAR.md) has the current syntax.

### 6.1 Top-Level Constants & Everyday Control Flow
- **Constants**: `const NAME Type = expr` (scalars and `[N]T` constant arrays). Constants are read-only and never moved.
- **`for` loops** (no conflict with `..` cascade; `in` remains a contextual identifier):
  - Half-open range: `for i in lo..<hi { ... }` (`TokenDotDotLT` `..<`)
  - Inclusive range: `for i in lo..=hi { ... }` (`TokenDotDotEq` `..=`)
  - Collection: `for x in coll { ... }` and `for i, x in coll { ... }` (`[N]T`, `[]T`, `mut []T`, `List[T]`, `String`)
  - 3-clause loop: `for var i = 0; i < n; i += 1 { ... }`
- **`else if` chains**: `if c1 { ... } else if c2 { ... } else { ... }`.
- **Multi-line `|` pattern arms**: newlines and comments are permitted immediately after `|` inside a pattern list:
  ```silica
  0x12 | // COP2
       0x18 | // VFPU0
       0x3f => // sync
  ```
- **Single-bit test**: `x.bit(n) bool` (constant or runtime `n`; lowers to `(((x >> maskShift(n)) & 1) != 0)`).
- **Floating-point math** (`f32`/`f64`, UFCS and `math.*` namespace, C23 `<math.h>` + `-lm` when linking executables/shared libs, NOT on `-S`):
  - `sqrt`, `abs`, `floor`, `ceil`, `trunc`, `round`, `isNaN`, `isInf`, `clamp(lo, hi)`.
- **Unaligned endian read/write** (on `[N]u8`, `[]u8`, `mut []u8`, `List[u8]`, via `memcpy` + `__builtin_bswap*`):
  - `read_u16le(off)`, `read_u32le(off)`, `read_u16be(off)`, `read_u32be(off)`
  - `write_u16le(off, v)`, `write_u32le(off, v)`, `write_u16be(off, v)`, `write_u32be(off, v)`

### 6.2 Tuples, Optionals (`T | None`), and Tagged Sum Types (`enum`)
- **Tuples**:
  - Type: `(T1, T2, ...)` (second-class if any element is second-class -> `E0301`; Move if any element is Move).
  - Literal: `(e1, e2, ...)`.
  - Destructuring: `let (a, b) = expr` / `var (a, b) = expr`.
  - Indexing: `t.0`, `t.1`, ...
- **Optionals (`T | None`)**:
  - Type: `T | None` (second-class if `T` is second-class -> `E0301`; Move if `T` is Move).
  - Values: `none` (`TokenNone`, adapts to the expected type) or a `T`, which becomes a `T | None` where one is expected.
  - Coalesce: `opt ?? fallback` (`TokenQuestionQuestion`, right-associative, precedence below `||` and above `..`).
  - Matching: `if opt != none { ... }` narrows `opt`, and `if opt { v T => ..., none => ... }` is exhaustive.
  - Failure: `opt ?? return e` or `opt ?? os.exit(1)`. `os.exit` does not return, so it needs no value.
- **Tagged `enum` (sum types with payloads)**:
  ```silica
  enum Expr {
      IntLit(u64)
      Binary(u8, u32, u32)
      Empty
  }
  ```
  - Construction: `Expr.IntLit(42)`, `Expr.Binary(op, l, r)`, `Expr.Empty`.
  - Matching: `if e { Expr.IntLit(v) => ..., Expr.Binary(op, l, r) => ..., Expr.Empty => ... }` (`_` wildcard allowed; exhaustive variant checking emits `E0410`).
  - C-style payload-free `enum` with optional `= int` values remains fully supported.

### 6.3 User-Defined Generics (`[T]`), Owned Collections, and Recursive `drop`
- **Generics** (always `[T]` brackets, zero `<...>`):
  - `struct Arena[T] { ... }`, `impl Arena[T] { ... }`, `fn swap[T](mut a T, mut b T)`.
  - Monomorphized on demand in `internal/hir/mono.go`.
  - `List[Expr].new` and `Map[String, u64].new` supported via associated calls on bracketed type expressions.
- **`List[T]`** (Move, heap-backed, recursive `drop`):
  - `List[T].new`, `List[T].withCap(n)`
  - `push(val)` (moves `val` if Move), `pop()` (`T | None`), `len` (`usize`), `isEmpty` (`bool`), `clear`, `list[i]` / `list[i] = v` (bounds-checked), `asSlice` (`[]T`).
- **`Map[K, V]`** (Move, open-addressing hash map, integer keys `u8..u64`/`i8..i64`/`usize` and `String` keys, recursive `drop`):
  - `Map[K, V].new`, `set(k, v)`, `get(k)` (`V | None`), `has(k)` (`bool`), `remove(k)` (`V | None`), `len` (`usize`), `clear`.
- **`String`** (Move, owned UTF-8 with internal NUL terminator) & **`Str`** (Copy, immutable string literal view):
  - `String.new`, `String.from(lit)`, `"lit".toString`, `String.fromSlice(s, lo, hi)`, `s.clone`
  - `pushByte(b u8)`, `pushStr(lit)`, `pushString(other)`, `pushU64(n)`, `pushI64(n)`, `pushHex(n)`, `clear`
  - `len` (`usize`), `isEmpty` (`bool`), `byteAt(i usize)` (`u8`), `asBytes` (`[]u8`), `cstr` (`*const u8`), `eq(other)`, `eqStr(lit)`
  - `==` and `!=` supported directly between `String` and `Str` (any combination).
- **Recursive deterministic `drop`**:
  - Any type where `prog.NeedsDrop(t)` is true (`Own[T]`, `List[T]`, `Map[K, V]`, `String`, or any `struct`/`enum`/union/tuple transitively containing one) is Move and gets a generated `slc_drop_<Mangled>(T* p)` that frees recursively and zeroes `*p`.
  - Owned locals are dropped in reverse scope order on scope exit and before `return` (moving out or returning a local marks it moved / skips dropping it so double-free and use-after-free cannot occur).

### 6.4 Multi-File Packages & Split `impl`
- `hir.CheckFiles(files []*ast.File, diags *span.DiagBag) *Program` merges all top-level declarations and split `impl` blocks across files belonging to the same `package` (mismatch emits `E0201`). `hir.Check(file, diags)` wraps `CheckFiles`.
- `driver.loadPackages` reads the packages that a program imports. `hir.LinkPackages(pkgs, diags)` turns them into the files of one package: a top-level name of the package `jit` becomes `jit__Name`, and each use of a name is resolved in the scope of its file. The checker sees plain names only. Diagnostics show `jit__Name` as `jit.Name`.
- CLI (`slc check/build/run/bindgen <file.slc | dir>`) accepts either a single `.slc` file or a directory (loads all `*.slc` sorted lexicographically). `slc run <target> [-O0|-O2] [-- args...]` forwards trailing args to the compiled binary. `slc fmt <file.slc | dir>...` (Stage 0) formats files in place and has no options.

### 6.5 Minimal `std.os` Built-ins (Safe, no `unsafe` required)
- `os.argc` (`usize`), `os.argv(i usize)` (`String`)
- `os.readLine()` (`String | None`)
- `os.readFile(path)` (`String | None`), `os.writeFile(path, content)` (`bool`) — accept `String` or `Str`
- `os.exec(cmd)` (`i32`), `os.execArgs(args List[String])` (`i32` via POSIX `fork`/`execvp`/`waitpid`)
- `os.print(s)`, `os.println(s)`, `os.eprint(s)`, `os.eprintln(s)` — accept `String` or `Str`
- `os.exit(code i32)`
- `os.isDir(path)` (`bool`)
- `os.listDir(path)` (`List[String] | None`, lexicographically sorted entry names excluding `.` and `..`)
- `os.removeFile(path)` (`bool`)
- `os.mkdirAll(path)` (`bool`)
- `os.pid` / `os.pid()` (`u64`)
- `os.exePath()` (`String`)

### 6.6 Portable Bootstrap C Output (`--portable-c`)
- `slc build --portable-c` (typically combined with `--emit-c`) emits portable C suitable for compiling with both `clang` and `gcc` to bootstrap `bootstrap/slc_boot.c`.
- In `--portable-c` mode, Clang-only `__attribute__((preserve_none))` and `__attribute__((musttail))` are omitted (`become` lowers to a plain `return`), vector typedefs guard `ext_vector_type` vs GCC `vector_size` with a portable splat helper, and compiler-specific attributes/builtins/bswap/carry operations are wrapped in portable macros/fallbacks.

### 6.7 v0.6 Extensions
- **Implicit `self` in `impl` and `interface` methods**: `fn` (immutable `self`), `mut fn` (`mut self`), `move fn` (`move self`), and `static fn` (associated function without `self`; `static` is contextual). Explicit `self` in parameter lists and `mut`/`move`/`static` outside `impl`/`interface` are `E0101`.
- **Implicit `self.` field & method access**: Non-`static` `impl` methods resolve unqualified `self` fields and methods after locals/params; shadowing a `self` member emits warning `W0201`.
- **Inferred array length (`[_]T`)**: Supported in `const`, `let`, and `var` with an initializer (including nested `[_][_]T`); rejected elsewhere (`E0201`).
- **`@state` serialization**: Replaces `@savestate`; enforces compile-time serializability (`E0201`) and generates `state_size()`, `save_state(dst mut []u8) usize | StateErr`, and `load_state(src []u8) usize | StateErr` in deterministic little-endian format without struct padding.
- **Last-use borrow release (NLL)**: Local borrows (including tuple bindings from `splitAt` / `splitAtMut`) expire after their last use in the enclosing block; re-assigning a borrow variable recomputes its last use.
- **Disjoint slicing, swapping & endian reinterpret views**: `splitAt(mid)`, `splitAtMut(mid)`, `swapAt(i, j)` (all bounds-checked in release builds too), and `.as_u16le`..`.as_i64be` (plus `_mut()`) on byte slices/arrays backed by `packed, may_alias` endian structs.
- **Single-receiver borrow returns**: Methods (`fn` / `mut fn`, and free functions with at most one borrowed parameter) may return `[]T`, `mut []T`, or a `view` (`E0301` on local escape or ambiguous origin).
- **Field-level partial move & refill**: Plain `=` assignment to a moved field refills it without requiring the whole struct to be reassigned.
- **`@linear` resources**: `@linear` structs (implying `@noncopy`) must be consumed (`move`) on every non-diverging path (`E0315`); a `move fn` method on a `@linear` struct consumes `self` when its fields are not `@linear`.
- **Second-class closures**: Non-capturing `|...| ...` / `|| ...` lower to plain `fn(...) R` pointers; capturing closures are second-class (`E0301` if escaping) and specialize direct calls with a stack environment struct.
- **Scoped parallel borrowing (`thread.scope`)**: `thread.scope { ... }` permits `spawn` to borrow outer variables (`[]T`, `mut []T`, `view`, read/`mut` params) while forbidding handle escape (`E0310`) and enforcing cross-thread disjointness (`E0302`).

### 6.8 v0.7 Extensions
- **Removal of `case` keyword & `=>` / `_ =>` unified `if` arm syntax**: `case` is no longer a keyword (it is now an ordinary identifier), and `else:` is replaced by `_ =>` (keeping `else` exclusively for boolean `if ... { ... } else { ... }`). Branching `if` arms use `pat => expr` (single expression/assignment/jump), `pat => { ... }` (multi-statement or declaration block), or `_ => ...`. Multiple patterns in a single arm are separated by `|` (`1 | 2 => 10`), and arms are separated by `,`, `;`, or a newline (`if n { 1 | 2 => 10, 3 => 20, _ => 0 }`, `if { x < 0 => -1, x > 0 => 1, _ => 0 }`).
