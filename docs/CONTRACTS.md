# Silica v0.2 Shared Compiler Contracts

This file is the single source of truth shared across all packages of the `silica` Go module (`/home/reki/.gemini/antigravity-cli/scratch/silica`). Do NOT modify this file unless explicitly instructed by the coordinator.

## 1. File & Module Structure
- Go module: `silica` (Go 1.24+, stdlib only, zero external dependencies)
- Backend: `/usr/bin/clang -std=c23` (Clang 21.1.8 with `__attribute__((preserve_none))`, `__attribute__((musttail))`, `ext_vector_type(N)`, `__builtin_add_overflow`, `__builtin_bswap*`, inline asm, `-shared -fPIC`)
- Source extension: `.slc`

## 2. Core Design Principles (v0.2 Simplified Syntax)
- **No `<...>` anywhere in syntax** (no generic parameter lists, no turbofish, no `Own<T>`, no `vec<T, N>`).
- **No `@` in expressions** (`@` is strictly for declaration attributes like `@export(flutter)`, `@interp`, `@noncopy`, `@savestate`, `@repr(c)`).
- **No colons in bindings/fields/params/`bitstruct`/`bits(...)`** (`name Type`). Colons `:` appear only in `case ...:`, `Struct{field: val}`, and `bitstruct Name : Backing`.
- **Parser-side ASI (optional semicolons)**: `lexer.Token.AfterNL` is `true` whenever whitespace/comments since the previous token contained at least one `\n`. Statements terminate on `;` or `AfterNL == true`, except a following `..` (`TokenDotDot`) or `.` (`TokenDot`) continues the preceding expression across the newline. A leading `(` on a new line starts a new statement (never a call on the previous line). Explicit `;` remains accepted.
- **Default two's-complement wrapping arithmetic**: `+`, `-`, `*`, `<<`, `>>`, `+=`, `-=`, etc. always wrap modulo $2^W$ (shifts mask amount by `W-1` for `W >= 1`, unsigned `>>` is logical, signed `>>` is arithmetic). `+%`, `-%`, `*%`, `<<%`, `>>%`, `+|`, `-|`, `+%=`, `-%=` are removed. Saturating arithmetic uses `sat_add(a, b)` / `sat_sub(a, b)`.
- **No integer bit-slice `x[15:8]`**: `[]` is exclusively for arrays, slices, and raw pointers.
- **Raw pointer field access uses `->`**: `ptr->field` (no automatic dereference on `.`). `ptr->field`, `*ptr`, and `ptr[i]` all require `unsafe` (`E0308`).
- **UFCS + zero-arg call paren omission**: Any 0-arg function/method/conversion may omit `()` (e.g., `rel.i8.i16`, `x.clz`, `gb_create`). `&f` takes a function pointer without calling `f`. A struct/bitstruct/view cannot declare both a field and a 0-arg method with the same name (`E0201`).
- **Dart-style `..` cascade**: Precedence sits immediately above assignment `=`. Steps are `..field = expr` (or compound assign), `..[idx] = expr`, and `..method(args)` / `..method`. Unparenthesized nested cascades on the RHS of a cascade step are forbidden (`E0101`). On an LValue target, steps mutate in place; on an RValue target, steps mutate a temporary and evaluate to that value.
- **Unified `switch` (statement, expression, tagged, tagless) + `if` expression + implicit return**: Trailing expression of a block (function body, `if`/`else`, `unsafe`, `switch` arm) is the block's value in non-`void` contexts. Single-expression functions support `fn name(params) RetType = expr`.

## 3. Grammar EBNF (Silica v0.2)

```ebnf
File          := "package" Ident ImportDecl* TopDecl* EOF
ImportDecl    := "import" Ident ("." Ident)* ";"?
TopDecl       := Attr* ("pub")? (StructDecl | EnumDecl | BitStructDecl | ViewDecl | InterfaceDecl | ImplDecl | FnDecl | ExternBlock)

Attr          := "@" Ident ("(" ArgList? ")")?
                 // Declaration attrs: @repr(c), @savestate, @noncopy, @export(C), @export(flutter),
                 // @export("C"), @export("flutter"), @interp, @cc(interp), @cc(c)

StructDecl    := "struct" Ident "{" (FieldDecl ("," | NL | ";")?)* "}"
FieldDecl     := Ident Type

EnumDecl      := "enum" Ident "{" (EnumVariant ("," | NL | ";")?)* "}"
EnumVariant   := Ident ("=" IntLit)?

BitStructDecl := "bitstruct" Ident ":" Type "{" (BitField ("," | NL | ";")?)* "}"
BitField      := (Ident | "_") Type ("[" IntLit (":" IntLit)? "]")? ("=" IntLit)?
                 // If [msb:lsb] is omitted on all fields (or per field), pack automatically from MSB (W-1) down to LSB (0).
                 // Total width must cover [W-1:0] completely with no overlaps or gaps (E0205).
                 // `= 0` (or literal) marks a fixed normalized value (used on `_` padding fields).

ViewDecl      := "view" Ident "of" Ident "{" (ViewField ("," | NL | ";")?)* "}"
ViewField     := ("mut")? Ident ("as" Ident)?
                 // `field` (immutable), `mut field` (mutable), `mut sub as SubView`

InterfaceDecl := "interface" Ident "{" FnSig* "}"
FnSig         := "fn" Ident "(" ParamList? ")" Type? ";"?

ImplDecl      := "impl" (Ident "for")? Ident "{" FnDecl* "}"

FnDecl        := ("unsafe")? "fn" Ident "(" ParamList? ")" Type? (Block | "=" Expr ";"?)
ParamList     := Param ("," Param)* ","?
Param         := ("mut")? "self" (Type)?
               | ("mut" | "move")? Ident Type
                 // Omitted mode is immutable borrow (read-only).
                 // Note: if parameter type is an Interface (e.g. `bus Bus` or `mut bus Bus`),
                 // an implicit generic type parameter is synthesized per interface param and
                 // monomorphized automatically at every call site (including unique view projection).
                 // Return type is omitted (`void`) when followed directly by `{`, `=`, `;`, or newline.

ExternBlock   := "extern" StringLit "{" FnSig* "}"
```

### Type Syntax
```ebnf
Type := "void" | "bool" | "usize" | "isize" | "f32" | "f64"
      | "u1".."u64" | "i2".."i64"
      | "u16le" | "u16be" | "u32le" | "u32be" | "u64le" | "u64be"
      | "u8x16" | "u16x8" | "u32x4" | "u64x2"
      | "i8x16" | "i16x8" | "i32x4" | "i64x2"
      | "f32x4" | "f64x2"
      | "[" IntLit "]" Type              // fixed array, e.g. [16]u8, [65536]u8
      | "mut" "[" "]" Type               // mutable slice (second-class)
      | "[" "]" Type                     // immutable slice (second-class)
      | "*" "const" Type                 // raw const pointer
      | "*" "mut" Type                   // raw mut pointer
      | "Own" "[" Type "]"               // unique heap-owned value (Move, auto-dropped)
      | Ident                            // struct / enum / bitstruct / view / interface
```

### Statements & Expressions
```ebnf
Block     := "{" Stmt* "}"               // In expression/non-void context, trailing ExprStmt becomes TailExpr
Stmt      := LetStmt | VarStmt | ReturnStmt | BecomeStmt | BreakStmt | ContinueStmt
           | WhileStmt | AssignOrExprStmt
LetStmt   := "let" Ident Type? "=" Expr ";"?
VarStmt   := "var" Ident Type? ("=" Expr)? ";"?
ReturnStmt := "return" (same_line Expr)? ";"?
BecomeStmt := "become" CallExpr ";"?
BreakStmt  := "break" ";"?
ContinueStmt := "continue" ";"?
WhileStmt := "while" Expr Block
AssignOrExprStmt := Expr (AssignOp Expr)? ";"?
AssignOp  := "=" | "+=" | "-=" | "|=" | "&=" | "^="
```

Expression constructs (precedence high to low):
- Primary: `IntLit`, `FloatLit`, `StringLit`, `CharLit`, `true`, `false`, `Ident`, `self`, `(Expr)`, `Block`, `StructLit` (`Name { field: expr, ... }`), `ArrayLit` (`[e1, e2, ...]`), `IfExpr`, `SwitchExpr`, `UnsafeExpr` (`unsafe { ... }`), `AsmExpr` (`asm("template", in("reg") x, out("reg") y)` — also accept `asm!(...)`? No, v0.2 drops `!` in expressions; use `asm(...)`).
  - Note: Inside `if` / `while` / `switch` conditions/scrutinees, `Ident { ... }` is NOT parsed as a struct literal.
- Postfix (note: `.` and `..` continue across newlines; `(` does NOT continue across newlines):
  - Call: `callee(arg, mut arg2, move arg3)` (calling a 0-arg function/method/conversion omits `()`).
  - Field / 0-arg method / UFCS / conversion: `expr.ident`
  - Method / UFCS call: `expr.ident(args...)`
  - Raw pointer field access (`unsafe` required `E0308`): `expr->field`
  - Index (array, slice, or raw pointer; any unsigned integer allowed): `expr[idx]`
  - Array slice: `expr[lo:hi]` (only on arrays/slices; NOT on integers!)
- Unary prefix: `-`, `!`, `~`, `&`, `&mut`, `*`
  - `&f` on a function name takes the function pointer without calling `f`.
- Binary infix:
  1. `*`, `/`, `%`
  2. `+`, `-`
  3. `<<`, `>>`
  4. `&`
  5. `^`
  6. `|`
  7. `==`, `!=`, `<`, `<=`, `>`, `>=`
  8. `&&`
  9. `||`
- Cascade (`..`, precedence immediately above `=`):
  - `target CascadeStep+`
  - `CascadeStep := ".." Ident AssignOp Expr | ".." "[" Expr "]" AssignOp Expr | ".." Ident ("(" CallArgs? ")")?`
  - RHS of a cascade assignment step parses at assignment/or-level without consuming another unparenthesized `..`.

### Unified `switch` Syntax
```ebnf
SwitchExpr := "switch" Expr? "{" SwitchArm* "}"
              // If Expr is omitted (`switch { ... }`), it is a tagless switch where each case takes bool expressions.
SwitchArm  := "case" CaseItem ("," CaseItem)* ":" Stmt*
            | "default" ":" Stmt*
CaseItem   := BitPattern          // tagged only: bits(seg1, seg2, ...)
            | IntLit ("..=" IntLit)?
            | Ident "." Ident     // Enum.Variant
            | Expr                // tagless bool condition (or const expr)
BitPattern := "bits" "(" BitSeg ("," BitSeg)* ","? ")"
BitSeg     := BitsPatternRaw      // raw adjacent tokens containing only '0', '1', '?', '_' (e.g. 01, 10_000, 01??, 000)
            | "_" IntType         // wildcard segment with explicit width (e.g. _ u4)
            | Ident IntType       // bound field segment (no colon! e.g. dst u3, imm i8)
```
Note: In `bits(...)`, NO special lexer mode is needed. The lexer emits `TokenIntLit` / `TokenQuestion` / `TokenUnderscore` / `TokenIdent` with exact `Span` and `Text`. The parser merges adjacent (no intervening whitespace/newline, `prev.Span.End == cur.Span.Start`) `TokenIntLit` / `TokenQuestion` / `TokenUnderscore` tokens (for example `01` + `?` + `?` -> `"01??"`).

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
  - `alu.add(a, b, cin)` / `a.alu_add(b, cin)`
  - `alu.sub(a, b, bin)` / `a.alu_sub(b, bin)`
- **Bit helpers**:
  - `bits.concat(a, b, ...)`
  - `bits.rol(x, n)` / `x.rol(n)`
  - `bits.ror(x, n)` / `x.ror(n)`
  - `bits.rcl(x, c)` / `x.rcl(c)`
  - `bits.rcr(x, c)` / `x.rcr(c)`
  - `bits.clz(x)` / `x.clz`
  - `bits.popcnt(x)` / `x.popcnt`
  - `bits.rev(x)` / `x.rev`
  - `bits.carry_at(bit, a, b, cin)`
  - `bits.extract(x, hi, lo)`
- **Saturating arithmetic**:
  - `sat_add(a, b)` / `a.sat_add(b)`
  - `sat_sub(a, b)` / `a.sat_sub(b)`
- **SIMD** (`u8x16`, `u16x8`, `u32x4`, `u64x2`, `i8x16`, `i16x8`, `i32x4`, `i64x2`, `f32x4`, `f64x2`):
  - `u8x16.splat(v)`, `u8x16.load(arr)`, `v.store(mut arr)`, `lut.swizzle_dyn(idx)`, elementwise `&`, `|`, `^`, `+`, `-`, `*`.
- **Safe runtime helpers** (prefix or UFCS):
  - `print_u64(v)` / `v.print_u64`
  - `print_i64(v)` / `v.print_i64`
  - `print_hex(v)` / `v.print_hex`
  - `assert_eq(got, want)` / `got.assert_eq(want)`
  - `assert_true(cond)` / `cond.assert_true`
- **UFCS resolution order for `x.f(args...)` / `x.f`**:
  1. Direct struct/bitstruct/view field (`bitstruct.raw` included; field vs 0-arg method collision is `E0201`).
  2. Type conversion (when 0 args and `f` is a numeric/endian type name or `native`).
  3. Method defined via `impl ... for TypeOf(x)`.
  4. Built-in UFCS helper (`alu_add`, `alu_sub`, `rol`, `ror`, `rcl`, `rcr`, `clz`, `popcnt`, `rev`, `sat_add`, `sat_sub`, `print_u64`, `print_i64`, `print_hex`, `assert_eq`, `assert_true`, `store`, `swizzle_dyn`).
  5. Free function `f(x, args...)` in the same package.

## 4. Diagnostic Error Code Contract (unchanged)
- `E0101`: Syntax / parse error (including unparenthesized nested cascade RHS)
- `E0201`: Name resolution / type error / implicit integer conversion forbidden / direct arithmetic on endian type / field vs 0-arg method collision
- `E0205`: `bitstruct` bit-width shortfall, gap, overlap, or out-of-range bit index
- `E0206`: `view` target invalid, missing field, duplicate field, or invalid sub-view
- `E0301`: Second-class borrow violation (`[]T`, `mut []T`, or `view` stored in `struct`/`enum` field)
- `E0302`: Borrow / `view` disjoint-path exclusivity violation (mutable+mutable or mutable+immutable overlap)
- `E0305`: Ownership / use-after-move violation
- `E0306`: `become` (musttail) local borrow escape or live un-dropped `Own[T]` violation
- `E0308`: `unsafe` boundary violation (raw pointer `->` / `*p` / `p[i]`, `extern "C"` call, or `asm(...)` outside `unsafe`)
- `E0401`: `bits(...)` bit-pattern total width mismatch vs scrutinee width
- `E0409`: `bits(...)` unreachable arm (shadowed by union of preceding patterns)
- `E0410`: `switch` non-exhaustive (concrete uncovered value in binary and hex, or tagless `switch` in value position without `default:`)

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

All v0.2 syntax, error codes, and package contracts remain 100% intact. v0.3 adds the following features:

### 6.1 Top-Level Constants & Everyday Control Flow
- **Constants**: `const NAME Type = expr` (scalars and `[N]T` constant arrays). Constants are read-only and never moved.
- **`for` loops** (no conflict with `..` cascade; `in` remains a contextual identifier):
  - Half-open range: `for i in lo..<hi { ... }` (`TokenDotDotLT` `..<`)
  - Inclusive range: `for i in lo..=hi { ... }` (`TokenDotDotEq` `..=`)
  - Collection: `for x in coll { ... }` and `for i, x in coll { ... }` (`[N]T`, `[]T`, `mut []T`, `List[T]`, `String`)
  - 3-clause loop: `for var i = 0; i < n; i += 1 { ... }`
- **`else if` chains**: `if c1 { ... } else if c2 { ... } else { ... }`.
- **Multi-line comma `case` arms**: newlines and comments are permitted immediately after `,` inside a `switch` `case` item list:
  ```silica
  case 0x12, // COP2
       0x18, // VFPU0
       0x3f: // sync
  ```
- **Single-bit test**: `x.bit(n) bool` (constant or runtime `n`; lowers to `(((x >> maskShift(n)) & 1) != 0)`).
- **Floating-point math** (`f32`/`f64`, UFCS and `math.*` namespace, C23 `<math.h>` + `-lm` when linking executables/shared libs, NOT on `-S`):
  - `sqrt`, `abs`, `floor`, `ceil`, `trunc`, `round`, `is_nan`, `is_inf`, `clamp(lo, hi)`.
- **Unaligned endian read/write** (on `[N]u8`, `[]u8`, `mut []u8`, `List[u8]`, via `memcpy` + `__builtin_bswap*`):
  - `read_u16le(off)`, `read_u32le(off)`, `read_u16be(off)`, `read_u32be(off)`
  - `write_u16le(off, v)`, `write_u32le(off, v)`, `write_u16be(off, v)`, `write_u32be(off, v)`

### 6.2 Tuples, Optionals (`?T`), and Tagged Sum Types (`enum`)
- **Tuples**:
  - Type: `(T1, T2, ...)` (second-class if any element is second-class -> `E0301`; Move if any element is Move).
  - Literal: `(e1, e2, ...)`.
  - Destructuring: `let (a, b) = expr` / `var (a, b) = expr`.
  - Indexing: `t.0`, `t.1`, ...
- **Optionals (`?T`)**:
  - Type: `?T` (`TokenQuestion` prefix; second-class if `T` is second-class -> `E0301`; Move if `T` is Move).
  - Values: `some(expr)` and `none` (`TokenNone`, adapts to expected `?T`).
  - Coalesce: `opt ?? fallback` (`TokenQuestionQuestion`, right-associative, precedence below `||` and above `..`).
  - Pattern binding: `if let v = opt { ... } [else { ... }]`, and `switch opt { case some(v): ... case none: ... }` (exhaustive).
  - Helpers: `opt.is_some` (`bool`), `opt.is_none` (`bool`), `opt.unwrap` (`T`, prints to stderr and exits 1 on `none`).
- **Tagged `enum` (sum types with payloads)**:
  ```silica
  enum Expr {
      IntLit(u64)
      Binary(u8, u32, u32)
      Empty
  }
  ```
  - Construction: `Expr.IntLit(42)`, `Expr.Binary(op, l, r)`, `Expr.Empty`.
  - Matching: `switch e { case Expr.IntLit(v): ... case Expr.Binary(op, l, r): ... case Expr.Empty: ... }` (`_` wildcard allowed; exhaustive variant checking emits `E0410`).
  - C-style payload-free `enum` with optional `= int` values remains fully supported.

### 6.3 User-Defined Generics (`[T]`), Owned Collections, and Recursive `drop`
- **Generics** (always `[T]` brackets, zero `<...>`):
  - `struct Arena[T] { ... }`, `impl Arena[T] { ... }`, `fn swap[T](mut a T, mut b T)`.
  - Monomorphized on demand in `internal/hir/mono.go`.
  - `List[Expr].new` and `Map[String, u64].new` supported via associated calls on bracketed type expressions.
- **`List[T]`** (Move, heap-backed, recursive `drop`):
  - `List[T].new`, `List[T].with_cap(n)`
  - `push(val)` (moves `val` if Move), `pop` (`?T`), `len` (`usize`), `is_empty` (`bool`), `clear`, `list[i]` / `list[i] = v` (bounds-checked), `as_slice` (`[]T`).
- **`Map[K, V]`** (Move, open-addressing hash map, integer keys `u8..u64`/`i8..i64`/`usize` and `String` keys, recursive `drop`):
  - `Map[K, V].new`, `set(k, v)`, `get(k)` (`?V`), `has(k)` (`bool`), `remove(k)` (`?V`), `len` (`usize`), `clear`.
- **`String`** (Move, owned UTF-8 with internal NUL terminator) & **`Str`** (Copy, immutable string literal view):
  - `String.new`, `String.from(lit)`, `"lit".to_string`, `String.from_slice(s, lo, hi)`, `s.clone`
  - `push_byte(b u8)`, `push_str(lit)`, `push_string(other)`, `push_u64(n)`, `push_i64(n)`, `push_hex(n)`, `clear`
  - `len` (`usize`), `is_empty` (`bool`), `byte_at(i usize)` (`u8`), `as_bytes` (`[]u8`), `cstr` (`*const u8`), `eq(other)`, `eq_str(lit)`
  - `==` and `!=` supported directly between `String` and `Str` (any combination).
- **Recursive deterministic `drop`**:
  - Any type where `prog.NeedsDrop(t)` is true (`Own[T]`, `List[T]`, `Map[K, V]`, `String`, or any `struct`/`enum`/`?T`/tuple transitively containing one) is Move and gets a generated `slc_drop_<Mangled>(T* p)` that frees recursively and zeroes `*p`.
  - Owned locals are dropped in reverse scope order on scope exit and before `return` (moving out or returning a local marks it moved / skips dropping it so double-free and use-after-free cannot occur).

### 6.4 Multi-File Packages & Split `impl`
- `hir.CheckFiles(files []*ast.File, diags *span.DiagBag) *Program` merges all top-level declarations and split `impl` blocks across files belonging to the same `package` (mismatch emits `E0201`). `hir.Check(file, diags)` wraps `CheckFiles`.
- CLI (`slc check/build/run/bindgen <file.slc | dir>`) accepts either a single `.slc` file or a directory (loads all `*.slc` sorted lexicographically). `slc run <target> [-O0|-O2] [-- args...]` forwards trailing args to the compiled binary.

### 6.5 Minimal `std.os` Built-ins (Safe, no `unsafe` required)
- `os.argc` (`usize`), `os.argv(i usize)` (`String`)
- `os.read_file(path)` (`?String`), `os.write_file(path, content)` (`bool`) — accept `String` or `Str`
- `os.exec(cmd)` (`i32`), `os.exec_args(args List[String])` (`i32` via POSIX `fork`/`execvp`/`waitpid`)
- `os.print(s)`, `os.println(s)`, `os.eprint(s)`, `os.eprintln(s)` — accept `String` or `Str`
- `os.exit(code i32)`
- `os.is_dir(path)` (`bool`)
- `os.list_dir(path)` (`?List[String]`, lexicographically sorted entry names excluding `.` and `..`)
- `os.remove_file(path)` (`bool`)
- `os.mkdir_all(path)` (`bool`)
- `os.pid` / `os.pid()` (`u64`)

### 6.6 Portable Bootstrap C Output (`--portable-c`)
- `slc build --portable-c` (typically combined with `--emit-c`) emits portable C suitable for compiling with both `clang` and `gcc` to bootstrap `bootstrap/slc_boot.c`.
- In `--portable-c` mode, Clang-only `__attribute__((preserve_none))` and `__attribute__((musttail))` are omitted (`become` lowers to a plain `return`), vector typedefs guard `ext_vector_type` vs GCC `vector_size` with a portable splat helper, and compiler-specific attributes/builtins/bswap/carry operations are wrapped in portable macros/fallbacks.
