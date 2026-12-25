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
