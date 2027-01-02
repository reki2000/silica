# Silica Grammar

This is the only grammar of Silica (`.slc`). The other documents describe meaning and link here for syntax. The parser in `self/parser.slc` must accept the programs in `tests/syntax/ok.txt` and reject those in `tests/syntax/err.txt` (verified by `scripts/test-selfhost.sh`).

Notation: `"x"` is a token, `A?` is optional, `A*` is zero or more, `A % B` is one or more `A` separated by `B`. A trailing separator is allowed in every comma list.

A `:` always stands between a name and what belongs to it: a type, a value, or a number of bits. A type without a name, such as the result of a function, has none. Without the `:` the compiler reports `E0101`, and `slc fmt` puts it in.

## 1. Tokens

```ebnf
Ident     := [A-Za-z_][A-Za-z0-9_]*           // `_` alone is a separate token
IntLit    := decimal | "0x" hex | "0o" octal | "0b" binary     // `_` may separate digits
FloatLit  := digits "." digits Exponent? | digits Exponent
StringLit := '"' ... '"' | 'r"' ... '"'         // escapes: \n \r \t \0 \\ \" \' \xHH \u{H...}; `r"..."` is raw (no escapes)
           | '"""' ... '"""' | 'r"""' ... '"""' // multiline; dedents when newline follows opening `"""`
FString   := 'f"' ... '"' | 'f"""' ... '"""'    // `{expr}`, `{expr:spec}`, `{{`, `}}`
CharLit   := "'" ( char | escape ) "'"            // the code point of one character
Comment   := "//" ... newline | "/*" ... "*/"  // block comments nest
```

- A decimal literal has no leading zero: `010` is an error, and octal is `0o10`.
- In an `FString`, a `:` outside `( )` and `[ ]` starts the format of the value: `f"{f((a: 1)):4}"`.
- **Keywords**: `package` `import` `pub` `struct` `enum` `type` `bitstruct` `interface` `impl` `for` `fn` `unsafe` `extern` `let` `var` `return` `become` `if` `else` `break` `continue` `defer` `move` `mut` `const` `self` `true` `false` `none` `or`.
- **Contextual words** are ordinary identifiers elsewhere: `view` `of` `as` `error` `static` `in` `is` `not` `bits` `asm` `bitcast` `sizeOf` `offsetOf`.
- A **member name** may be any identifier or keyword: `x.if`, `S{for: 1}`.

```ebnf
Member := Ident | keyword
```

## 2. Lines

A statement ends at `;`, at a newline, or before the `}` or arm that closes its block. These rules decide whether a new line continues the expression before it:

| The new line starts with | Result |
| :--- | :--- |
| `.` `..` | continues |
| A binary operator that cannot start an expression: `+` `*` `/` `%` `<<` `>>` `&` `^` `\|` `==` `!=` `<` `<=` `>` `>=` `&&` `\|\|` `or` `..<` `..=` | continues |
| `-` | starts a new statement, because `-` is also a prefix operator |
| `(` `[` `{` `is` | starts a new statement |

Inside `( )` and `[ ]`, every binary operator continues the expression. To split a line at `-`, put the operator at the end of the line. If such a line is a new statement without effect, the compiler reports `E0412` and names the operator.

## 3. Declarations

`Sep` between members is `,`, `;`, or a newline.

```ebnf
File          := "package" Ident ";"? Import* TopDecl*
Import        := "import" Ident % "." ";"?
TopDecl       := Attr* "pub"? ( Const | Struct | Enum | TypeAlias | BitStruct | View
                              | Interface | Impl | Fn | Extern )
Attr          := "@" Ident ( "(" Expr % "," ")" )?

Const         := "const" Ident ":" Type "=" Expr
Struct        := "error"? "struct" Ident TypeParams? "{" ( Member ":" Type ( "=" Expr )? ) % Sep "}"
Enum          := "error"? "enum" Ident ( ":" Type )? "{" Variant % Sep "}"
TypeAlias     := "type" Ident TypeParams? "=" Type
Variant       := Member ( "=" "-"? IntLit )?
BitStruct     := "bitstruct" Ident ":" Type "{" BitField % Sep "}"
BitField      := ( Member | "_" ) ":" Type ( "[" IntLit ( ":" IntLit )? "]" )? ( "=" IntLit )?
View          := "view" Ident "of" Ident "{" ( "mut"? Member ( "as" Ident )? ) % Sep "}"
Interface     := "interface" Ident "{" MethodSig* "}"
Extern        := "extern" StringLit "{" FnSig* "}"
Impl          := "impl" TypeParams? ( Ident ( "." Ident )? "for" )? Ident TypeArgs? "{" ( Attr* "pub"? MethodFn )* "}"

MethodQual    := "mut" | "move" | "static"
MethodSig     := MethodQual? "fn" Ident Params ( "->" Type )?
MethodFn      := "unsafe"? MethodQual? "fn" Ident TypeParams? Params ( "->" Type )? ( Block | "=" Expr )

FnSig         := "fn" Ident Params ( "->" Type )?
Fn            := "unsafe"? "fn" Ident TypeParams? Params ( "->" Type )? ( Block | "=" Expr )
TypeParams    := "[" ( Ident ( ":" Type )? ) % "," "]"  // `T` is a type, `N: usize` a constant
Params        := "(" ( Param % "," )? ")"
Param         := ( "mut" | "move" )? Ident ":" Type
```

Attributes are not allowed on `const`.

**Naming rules** (enforced by the parser with `E0101`):
- **Type declarations, enum variants, and generic type parameters** must start with an uppercase ASCII letter (`A`–`Z`): `struct`, `enum`, `bitstruct`, `view`, `interface`, enum/error variants, and type parameters in `[T, ...]` (const generic parameters like `N: usize` are exempt).
- **Package names** (in `package` and each `import` path segment) must be strict `snake_case`: start with a lowercase ASCII letter (`a`–`z`), contain only `a`–`z`, `0`–`9`, and `_`, with no trailing `_` and no consecutive `__`.

## 4. Types

```ebnf
Type      := TypeAtom % "|"
TypeAtom  := Ident ( "." Ident )? TypeArgs?
           | "[" ( Expr | "_" ) "]" TypeAtom             // array; constant length, or `_` inferred from initializer
           | "mut"? "[" "]" TypeAtom                     // slice
           | "mut"? "Ptr" "[" Type "]"                   // non-NULL raw pointer (`Ptr[T] | None` for nullable)
           | "fn" "(" ( ( "mut" | "move" )? Type ) % "," ")" ( "->" TypeAtom )?  // function pointer; `mut []T` / `mut Ptr[T]` are types
           | "(" Type ")"                                // grouping: `[](u32 | None)`
           | "(" ( ( Ident ":" )? Type ) "," ( ( Ident ":" )? Type ) % "," ")"  // tuple (2+ elements, optionally named)
TypeArgs  := "[" ( Type | Expr ) % "," "]"
```

## 5. Statements

```ebnf
Block     := "{" Stmt* "}"                               // the last expression is the value
Stmt      := "let" Ident ( ":" Type )? "=" "mut"? Expr           // `let x = mut place` is a local mutable borrow; `var x = mut ...` is E0101
           | "var" Ident ( ":" Type )? "=" Expr
           | "var" Ident ":" Type
           | ( "let" | "var" ) "(" ( Ident | "_" ) % "," ")" "=" Expr
           | ( "let" | "var" ) "bits" "(" BitSeg % "," ")" "=" Expr   // fields only
           | Expr AssignOp Expr
           | "return" Expr? | "break" Ident? | "continue" Ident?
           | "become" Expr                               // a call
           | "defer" ( Block | Expr )
           | For
           | Expr
AssignOp  := "=" | "+=" | "-=" | "|=" | "&=" | "^=" | "<<=" | ">>="
For       := ( Ident ":" )? "for" ( Cond | ( Name "," )? "mut"? Name "in" Cond | Simple? ";" Cond? ";" Simple? )? Block
Name      := Ident | "_"
Simple    := let or var statement | Cond ( AssignOp Cond )?
Cond      := Expr                                        // without a bare struct literal
```

In a `Cond`, `Name {` starts the block that follows. Put a struct literal there in parentheses.

## 6. Expressions

From the loosest to the tightest binding:

```ebnf
Expr      := Range Step*
Step      := ".." ( Member AssignOp Coalesce | "[" Expr "]" AssignOp Coalesce | Member CallArgs? )
Range     := Coalesce ( ( "..<" | "..=" ) Coalesce )?
Coalesce  := Binary ( "or" ( ( Ident | "_" ) "=>" ArmBody | Coalesce ) )?
```

| Level | Binary operators (left-associative) |
| :---: | :--- |
| 1 | `\|\|` |
| 2 | `&&` |
| 3 | `==` `!=` `<` `<=` `>` `>=`, `is Pattern`, `is not Type` |
| 4 | `\|` |
| 5 | `^` |
| 6 | `&` |
| 7 | `<<` `>>` |
| 8 | `+` `-` |
| 9 | `*` `/` `%` |

```ebnf
Unary     := ( "-" | "!" | "~" | "move" ) Unary | Postfix
Postfix   := Primary ( CallArgs
                     | "." ( Member | IntLit )           // field, pointer field, method, `.asPtr`/`.asMutPtr`, or tuple element
                     | "[" Expr "]"                      // index (or pointer deref `p[0]`)
                     | "[" Coalesce? "..<" Coalesce? "]" // slice
                     | TypeArgs )*                       // explicit type arguments
CallArgs  := "(" ( ( "mut" | "move" )? Expr ) % "," ")"

Primary   := IntLit | FloatLit | StringLit | FString | CharLit | "true" | "false" | "none" | "self"
           | Ident
           | "spawn" Postfix                             // when an Ident follows on the same line
           | "thread" "." "scope" Block                  // lexical scoped parallel block
           | Closure
           | "." Member CallArgs?                        // `.Variant` of the expected enum
           | "(" Expr ")"                                // grouping
           | "(" ( ( Ident ":" )? Expr ) "," ( ( Ident ":" )? Expr ) % "," ")"  // tuple (2+ elements, optionally named)
           | "[" ( Expr % "," )? "]"
           | "[" Expr ";" Expr "]"                       // array of a repeated value; constant length
           | StructLit | Block | If
           | "unsafe" Block

Closure      := "fn" "(" ( ClosureParam % "," )? ")" ( Block | "=>" Expr )
ClosureParam := ( "mut" | "move" )? Ident ( ":" Type )?
           | "return" Expr? | "break" | "continue"       // for example after `or`
           | "bitcast" "(" Type "," Expr ")" | "sizeOf" "(" Type ")"
           | "offsetOf" "(" Type "," Member ")"
           | "asm" "(" StringLit ( "," AsmOperand )* ")"
StructLit := Ident ( "." Ident )? "{" ( ( Member ( ":" Expr )? ) % Sep )? "}"
AsmOperand := ( "in" | "out" | "inout" | "lateout" ) "(" StringLit ")" Expr
            | "options" "(" Ident % "," ")"
```

`X[A]` has the same syntax for an index and for a type argument. The checker decides from what the names mean, never from their case. `X[..=n]` is not a slice, because slices are half-open.

## 7. Branches

```ebnf
If        := "if" Cond Block ( "else" ( If | Block ) )?
           | ( "inline"? "if" | "if" "mut" ) Cond "{" ( Pattern % "|" ( "if" Expr )? "=>" ArmBody ) % Sep DefaultArm? "}"
           | "if" "{" ( Expr % "," "=>" ArmBody ) % Sep DefaultArm? "}"
DefaultArm := "_" "=>" ArmBody
ArmBody   := Block | Expr | Expr AssignOp Expr | "return" Expr? | "break" Ident? | "continue" Ident? | "become" Expr | /* empty before `,`, `;`, `}` */

Pattern   := "_" | "none" | StringLit
           | Bound ( ( "..=" | "..<" ) Bound )?
           | ( Ident ( "." Ident )? )? "." Member                  // `E.V`, `.V`
           | Ident ( "." Ident )? "{" ( ( Member ( ":" ( Ident | "_" ) )? ) % Sep )? "}"  // `S{a, b: x}` (unmentioned fields ignored)
           | "(" ( Pattern % "," )? ")"                            // tuple pattern
           | ( Ident ":" )? TypeAtom                               // `T` or `v: T`
           | "bits" "(" BitSeg % "," ")"
Bound     := "-"? IntLit | CharLit | Ident ( "." Ident )?          // `Ident` is a constant
BitSeg    := bits of `0` `1` `?` `_` | ( Ident | "_" ) ":" ( Type | IntLit )   // `IntLit` is a number of bits
```

The arm form is chosen when `{` immediately follows `if` (tagless), or when the first item inside `{ ... }` has a top-level `=>`. Arms are separated by `,`, `;`, or a newline; `_ => ...` is the catch-all/default arm (and narrows the scrutinee to remaining uncovered union members). Multi-statement arm bodies (or `let`/`var`/`for`/`defer`) are wrapped in `{ ... }`. `inline` is a keyword only before an `if` on the same line. In a pattern, a lone name is a type if a type of that name exists, and otherwise a constant.

## 8. Formatter

`slc fmt <file.slc | dir>...` rewrites files in place. It has no options, so there is one format:

- Four spaces for each level. Branch arms and `_ =>` are one level deeper than their `if`. A continued line has one more level.
- One space around binary operators, none inside brackets, and at most one blank line in a row.
- Trailing `//` comments on neighbouring lines align.
- Line breaks stay where the author put them, and a `;` at the end of a line goes away unless it discards a value.

A file with a syntax error stays unchanged, and the command exits with an error. The one error that it corrects is a missing `:` between a name and its type.
