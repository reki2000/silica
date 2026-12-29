# Migration Guide: Silica v0.7 to v0.8

This guide covers all breaking changes, behavioral updates, and new features between **v0.7.0** and **v0.8**.

---

## 1. Breaking Changes

### 1.1 Built-in Functions, Methods, and Attributes Renamed to `camelCase`

All built-in functions, stdlib/container methods, and multi-word attributes moved from `snake_case` to `camelCase` for consistency with user-defined identifiers.

| v0.7 (`snake_case`) | v0.8 (`camelCase`) |
| :--- | :--- |
| `size_of(T)`, `offset_of(S, f)` | `sizeOf(T)`, `offsetOf(S, f)` |
| `assert_eq(a, b)`, `assert_true(b)` | `assertEq(a, b)`, `assertTrue(b)` |
| `debug_assert(b)`, `debug_assert_eq(a, b)` | `debugAssert(b)`, `debugAssertEq(a, b)` |
| `print_u64(n)`, `print_i64(n)`, `print_hex(n)` | `printU64(n)`, `printI64(n)`, `printHex(n)` |
| `sat_add`, `sat_sub`, `bits.carry_at` | `satAdd`, `satSub`, `bits.carryAt` |
| `slice_from_raw(p, n)` | `sliceFromRaw(p, n)` |
| `is_empty`, `byte_at`, `as_bytes`, `as_slice`, `with_cap` | `isEmpty`, `byteAt`, `asBytes`, `asSlice`, `withCap` |
| `push_str`, `push_string`, `push_byte`, `push_u64` | `pushStr`, `pushString`, `pushByte`, `pushU64` (or unified `.push(...)`) |
| `read_u16le`..`write_u32be`, `as_u16le`..`as_u64be_mut` | `readU16le`..`writeU32be`, `asU16le`..`asU64beMut` |
| `split_at`, `split_at_mut`, `swap_at`, `copy_from`, `copy_within` | `splitAt`, `splitAtMut`, `swapAt`, `copyFrom`, `copyWithin` |
| `os.read_file`, `os.write_file`, `os.read_line`, `os.exec_args` | `os.readFile`, `os.writeFile`, `os.readLine`, `os.execArgs` |
| `math.is_nan`, `math.is_inf`, `v.to_f32x4`, `v.pack_u16_sat` | `math.isNaN`, `math.isInf`, `v.toF32x4`, `v.packU16Sat` |
| `alu.add_u8`..`alu.sub_i64` | `alu.addU8`..`alu.subI64` |
| `@gpu_layout(...)`, `@unsafe_send` | `@gpuLayout(...)`, `@unsafeSend` |

### 1.2 Payload `enum` Variants and `error X {}` Removed (`E0101`)

`enum` now declares **constant / tag enumerations only** (with an optional backing integer type `enum Color: u8 { ... }`). Variants with payloads such as `enum Expr { Add(u32, u32) }` are rejected with `E0101`.

Replace payload enums with **`struct`s + a transparent `type` union alias** and **`struct` destructuring patterns**:

**Before (v0.7):**
```silica
enum Expr {
    Lit(i64)
    Add(usize, usize)
    Empty
}

fn eval(e Expr) i64 {
    if e {
        .Lit(v) => v
        .Add(lhs, rhs) => (lhs + rhs).i64
        .Empty => 0
    }
}

let x = Expr.Add(1, 2)
```

**After (v0.8):**
```silica
struct Lit { val: i64 }
struct Add { lhs: usize, rhs: usize }
struct Empty {}

type Expr = Lit | Add | Empty

fn eval(e: Expr) i64 {
    if e {
        Lit{val} => val
        Add{lhs, rhs} => (lhs + rhs).i64
        Empty => 0
    }
}

let x: Expr = Add{lhs: 1, rhs: 2}
```

`impl Expr { fn eval() ... }` stays as it is when all members are structs of the package. With other members, `None` included, use a free function: `fn eval(e: Expr) ...`, which can be called as `x.eval()` too. To change a payload in place, write `if mut e { Lit{val} => val += 1, _ => {} }`.

`error X { ... }` is now `error enum X { ... }`. An error that carries data is an `error struct`:

```silica
error enum IoErr { NotFound, Denied }
error struct ParseErr { line: u32, msg: String }
type AppErr = IoErr | ParseErr
```

A union converts by itself to a larger one, so `u32 | ParseErr` can be returned as `u32 | AppErr`.

### 1.3 `var x = mut place` Is Forbidden (`E0101`)

Local mutable borrows must use `let`:

```silica
let p = mut items[i]   // OK: mutable local borrow (NLL-tracked)
var p = mut items[i]   // Error E0101: use `let` for a mutable local borrow
var v = move items[i]  // OK: moves ownership into a mutable variable
```

### 1.4 `mut` on Slice Arguments (`E0101`, `E0201`)

A call shows each argument that it can change, slices and whole arrays too:

```silica
fn fill(mut dst: []u32, src: []u32) { dst.copyFrom(src) }   // was: dst mut []u32
fill(mut b[4..<8], a[0..<4])                              // was: fill(b[4..<8], a[0..<4])
s.saveState(mut buf)                                      // was: s.saveState(buf)
```

The array must be a `var` variable or a `mut` parameter (`E0303`). `mut []T` stays for results, tuples, `let` and function pointers.

### 1.5 `Str` Is a Second-Class Borrow (`E0301`, `E0302`, `E0305`)

A `Str` cannot be stored in a `struct`, `enum`, `List`, `Map` or `Own`, and it cannot outlive the `String` that it shows:

| Before | Now |
| :--- | :--- |
| `struct Config { label: Str }`, `label: "x"` | `struct Config { label: String }`, `label: "x".toString` |
| `Map[Str, u64]` | `Map[String, u64]` |
| `let v = o.asStr; o.push("x"); use(v)` | use `v` before the change, or `let v = o.clone` |
| returning a `Str` of a local `String` | return the `String` |
| `let v: Str = name()` with `fn name() String` | `let s = name()`, then `s` or `s.asStr` |

A temporary `String` lives until the end of its expression, so `size(trim(name()))` needs no change.

`gpu.DeviceConfig` and `gpu.TextureConfig` have `String` labels for this reason.

### 1.6 Borrowed Values Stay Where They Are (`E0302`, `E0305`)

- After `let s = p.name`, which borrows, `s` cannot be returned or stored. Write `s.clone` or `let s = move p.name`.
- A name that a pattern binds borrows the matched value. An arm cannot replace that value before the last use of the name, and a guard cannot change it.

- A block, an `if` or an `or` that gives an owned value moves it, also in an argument: after `f(if c { s } else { t })`, `s` cannot be used.

### 1.7 Results That Lose a Case (`E0201`)

`pop`, `get` and `remove` are errors when the element already has `None`, and so is each generic `T | None` or `T | E` whose `T` has that member. The result could not tell the cases apart. Put the element in a tuple with one name:

```silica
var l = List[(v: u32 | None)].new      // was: List[u32 | None]
l.push((v: none))
if l.pop() { e: (v: u32 | None) => use(e.v), none => {} }
```

### 1.8 Warning `W0202` on Redundant Literal Conversions

Because integers now widen implicitly where no value changes, redundant literal casts such as `x & (1.u32 << n)` (where `x` is already `u32`) emit `W0202`. Remove the suffix (`x & (1 << n)`).

### 1.9 Struct Parameters Passed by Value in `extern "C"` and `@export` Functions

Read-only struct parameters in `extern "C"` and `@export` functions are now passed by value to match the C ABI (instead of as `const T*`). Taking a Silica function pointer (`&f`) to an exported function that takes a struct by value is rejected (`E0201`).

### 1.10 A Colon Between a Name and Its Type (`E0101`)

| Before | Now |
| :--- | :--- |
| `const N u32 = 4`, `let a Str = s` | `const N: u32 = 4`, `let a: Str = s` |
| `struct P { x f32 }`, `bitstruct F : u8 { z u1 }` | `struct P { x: f32 }`, `bitstruct F: u8 { z: u1 }` |
| `fn f[T, N usize](mut a [N]T) u32` | `fn f[T, N: usize](mut a: [N]T) u32` |
| `v u32 => v`, `x is v u32` | `v: u32 => v`, `x is v: u32` |
| `(w u32, h u32)`, `\|x u32\| x + 1` | `(w: u32, h: u32)`, `\|x: u32\| x + 1` |
| `bits(op 6, imm i16)` | `bits(op: 6, imm: i16)` |

A return type, and the type of a tuple element without a name, have no colon. `slc fmt <dir>` adds the colons to each file of the directory (not of the ones below it) that has no other syntax error, so correct the other `E0101` errors first.

### 1.11 `?` and `??` Replaced by `or` (`E0101`)

| Before | Now |
| :--- | :--- |
| `let x = opt ?? defaultVal` | `let x = opt or defaultVal` |
| `let v = find(k)?` (`T \| None`) | `let v = find(k) or return none` |
| `let v = parse(s)?` (`T \| ParseErr`) | `let v = parse(s) or e => return e` |

`or` strips `None` and `error` members from its left-hand side; `or e => ArmBody` binds the failure value (or union of failure members) to `e`. Each way out of a function now shows `return`.

---

## 2. New Features & Recommended Idioms

### 2.1 Six Orthogonal String Literal Forms & Multiline Dedent

Silica v0.8 supports 6 string literal forms:

| Form | Escapes | Interpolation | Multiline / Dedent |
| :--- | :---: | :---: | :---: |
| `"..."` | Yes | No | Single-line |
| `r"..."` | No | No | Single-line |
| `f"..."` | Yes | `{expr}` | Single-line |
| `"""..."""` | Yes | No | Multiline (dedented if newline follows `"""`) |
| `r"""..."""` | No | No | Multiline (dedented if newline follows `"""`) |
| `f"""..."""` | Yes | `{expr}` | Multiline (dedented if newline follows `"""`) |

When a newline immediately follows the opening `"""`, the opening newline is stripped, the leading whitespace of the first non-blank line defines the base indentation to strip from all lines (less indentation is `E0101`), and a whitespace-only closing `"""` line (with its preceding newline) is stripped. If text appears on the same line as the opening `"""` (`"""keep  spaces"""`), no dedent is applied.

### 2.2 Unified `String.push(...)` & Zero-Allocation `f"..."` Fusion

`String.push(...)` accepts `Str`, `String`, `u8` (e.g. `' '`), or `f"..."`. Calling `out.push(f"...")` (or `out.pushString(f"...")`) fuses formatting directly into `&out` with **zero temporary heap allocation**. The result is the same as with a string that is made first, so a part that reads `out`, or that can leave the function (`or return`), makes a temporary string:

```silica
var out = String.new
out.push("item ")
out.push(f"#{idx:04x} = {name}\n")   // writes straight into `out`
```

### 2.3 Single-Element Local Borrows & `String` → `Str` View

- `let x = place` borrows a value that owns memory (or is `@noncopy`) for reading, also when the place is a variable: after `let t = s`, `s` still has the value. Write `let t = move s` to take it over.
- `var x = s`, `x = s`, `P{a: s}` and `[s]` with such a value need `move s` or `s.clone` (`E0305`). `return s` of a variable of the function does not.
- Arrays and structs over 64 bytes of plain data are copied, as smaller ones are, and no longer move. The compiler leaves out a copy that nobody can notice, and warns about the other ones over 64 bytes (`W0204`; write `.clone` if the copy is intended).
- `let x = mut place` creates an NLL-tracked, non-escaping mutable local borrow (`let p = mut items[i]; p.x += 1`).
- `String` borrows implicitly as `Str` (or explicitly via `.asStr`), and is borrow-tracked (section 1.5).

### 2.4 `struct` / `bitstruct` Defaults and `..` / `..base` Literals

```silica
struct Config {
    host: String = "localhost".toString
    port: u16 = 8080
}

let c1 = Config{..}                // all defaults
let c2 = Config{port: 9000, ..}    // override port, default host
let c3 = Config{port: 9001, ..c2}  // copy/move unspecified fields from c2
```

Named `bitstruct` fields also support `= IntLit` defaults alongside `..` and `..base`.

### 2.5 Pattern Matching Enhancements

- **String literal patterns**: `if tok { "auto" | "break" => 1, _ => 0 }`.
- **Struct destructuring**: `Add{lhs, rhs} => ...`, `Add{lhs: l, ..} => ...`.
- **Tuple patterns & guards**: `if (a, b) { (x: u32, y: u32) if x == y => x, _ => 0 }`.
- **`expr is Pattern` + `&&` binding propagation**:
  ```silica
  if expr is Add{lhs, rhs} && lhs == rhs {
      // `lhs` and `rhs` are in scope here
  }
  ```

### 2.6 `type` Aliases, `enum: BackingType`, Named Tuples & Niche Optimization

- **Transparent `type` aliases**: `type Expr = Lit | Add`, `type Result[T] = T | IoErr`.
- **`enum` backing integer types**: `enum Color: u8 { Red = 1, Green = 2 }` (`sizeOf(Color) == 1`).
- **Named tuples**: `fn find(k: u32) (index: u32, val: u32) | None` — access via `.index` / `.val` or `.0` / `.1`, and values are written `(index: 1, val: 2)`. A tuple without names converts to one with names and back; tuples with different names do not.
- **Automatic niche optimization**: `T | None` omits the tag byte for `u1..u7`, `u9..u15`, `u17..u31`, `u33..u63`, `bool`, `Own[T]`, and `fn(...)`. Prefer `u31 | None` (4 bytes) over magic sentinel constants like `NO_ID = 0xFFFFFFFF`.

### 2.7 Other Post-v0.7 Additions Included in v0.8

- **Labeled `for` loops**: `outer: for ... { break outer }`, `continue outer`.
- **Polymorphic `assertEq` / `debugAssertEq`**: works on integers, `bool`, `enum`, and `Str`/`String`.
- **Implicit `[N]T` → `[]T` / `mut []T`** slice conversion at call sites and bindings.
- **Implicit integer widening**: `u8` → `u32`, `i32` → `i64`, `u32` → `usize`, etc., except on potentially wrapping expressions (`+`, `-`, `*`, `<<`, `~`, unary `-`).
- **Bit destructuring (`let bits(...)`)**: `let bits(op: 6, rs: 5, rt: 5, imm: i16) = ins`.
- **Compile-time specialization (`inline if`)**: `inline if format { 0..=15 => unpack[format](src), _ => ... }`.
- **Array fill literals**: `[0; 256]`.
- **Const generic method arguments**: `list.pick[3](x)` and generic numeric conversions `x.T` / `T(x)`.
- **`@inline` / `@inline(always)` / `@inline(never)`**: passed directly to the C compiler.
- **`self.` style**: implicit `self.` is preferred in concise `impl` blocks, while explicit `self.` is allowed and encouraged in large `impl` blocks.
