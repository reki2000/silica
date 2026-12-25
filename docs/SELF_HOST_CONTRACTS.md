# Silica Stage 1 Self-Hosting Contracts (`self/`, `package slc`)

This document is the shared architecture contract for the self-hosted Silica compiler written in Silica v0.3.1 (`self/*.slc`, single package `package slc`).

## 1. Module Map

All compiler modules live in `self/` and share `package slc`:

| File | Wave | Responsibility |
| :--- | :---: | :--- |
| `self/span.slc` | 1 | `NO_ID`, `Span`, `SourceFile`, `SourceMap`, `Diag`, `DiagBag`, multi-span diagnostic renderer |
| `self/token.slc` | 1 | `TokKind` (mirrors `internal/lexer/token.go`), `Token` (Copy, zero heap alloc), `lookup_keyword`, `tok_text` |
| `self/lexer.slc` | 1 | Full Silica v0.2+v0.3 lexer (`after_nl` ASI, nested `/* */`, radices, float vs `..`/`..<`/`..=`, escapes, UTF-8, `E0101`) |
| `self/ast.slc` | 1 | Flat-Arena AST (`Ast`, `DeclNode`, `StmtNode`, `ExprNode`, `TypeNode`, auxiliary nodes, `u32_pool`, `strs`) |
| `self/main.slc` | 1 | CLI entry point (Wave 1: `--self-test`, `lex <file.slc \| dir>`; later waves: `check`, `build`, `run`, `bindgen`) |
| `self/parser.slc` | 2 | Recursive-descent + Pratt parser matching v0.2+v0.3 EBNF |
| `self/pat.slc` | 3 | 64-bit ternary hypercube solver (`E0401`/`E0409`/`E0410`), dense table & decision tree planner |
| `self/types.slc` | 4 | Type representation, interning, layout, `NeedsDrop`, `IsCopy`, `IsSecondClass` |
| `self/checker.slc` | 4 | Multi-file HIR lowering, split `impl`, generics `[T]`, UFCS, type checking |
| `self/borrowck.slc` | 5 | Second-class borrows, disjoint `view` paths, Move tracking, `become` & `unsafe` checks |
| `self/codegen.slc` | 6 | Deterministic C23 and `--portable-c` backend |
| `self/bindgen.slc` | 7 | C header, Dart FFI bindings, Flutter Native Assets `hook/build.dart` |

## 2. Flat-Arena Conventions

- **Sentinel ID**: `const NO_ID u32 = 0xFFFFFFFF` represents an absent optional child ID.
- **No recursive value structs**: Every AST/HIR/type node is a flat Copy `struct` referencing children by `u32` arena index into `List[T]` pools.
- **Variable-length child lists**: Because recursive-descent parsing constructs child nodes out of order, EVERY variable-length child list in `Ast` is collected into a local `List[u32]` of node/string IDs and committed contiguously into `u32_pool List[u32]` via `ast.commit_u32s(items) (start u32, len u32)`.
  - `AstFile`: `imports_start/len` (`strs` IDs of dotted paths), `decls_start/len` (`decls` IDs).
  - `AttrNode`: `args_start/len` (`exprs` IDs).
  - `DeclNode`: `attrs_start/len` (`attrs` IDs), `tparams_start/len` (`strs` IDs), `targs_start/len` (`types` IDs for `impl`), `items_start/len` (`fields`/`variants`/`bit_fields`/`view_fields`/`params`/`decls` IDs depending on `kind`).
  - `VariantNode`: `payloads_start/len` (`types` IDs).
  - `TypeNode`: `args_start/len` (`types` IDs for generic args or tuple elements).
  - `StmtNode` (`LetTuple`): `lhs_id` = names start, `extra_id` = names len (`strs` IDs in `u32_pool`).
  - `ExprNode`: `items_start/len` holds IDs into `call_args` (`Call`/`MethodCall`/`TypeAssoc`), `struct_inits` (`StructLit`), `exprs` (`ArrayLit`/`TupleLit`), `stmts` (`Block`), `arms` (`Switch`), `cascade_steps` (`Cascade`), or `asm_ops` (`Asm`); for `Asm`, `extra_id`/`rhs_id` hold option `strs` IDs.
  - `SwitchArmNode`: `items_start/len` (`case_items` IDs).
  - `CaseItemNode`: `segs_start/len` (`bit_segs` IDs for `BitPat`, or `strs` IDs for `EnumPat` bindings).
  - `CascadeStepNode`: `args_start/len` (`call_args` IDs).
- **Strings**: Interned/appended into `strs List[String]`, referenced by `u32` ID (`NO_ID` for absent). Tokens store only `(file_id u32, start u32, end u32)` byte offsets into `SourceMap.files[file_id].src` (zero heap allocation per token).
- **Deterministic drop**: Owned containers (`List`, `String`, `Map`) live in top-level arena structs (`SourceMap`, `DiagBag`, `Ast`) and are freed deterministically on scope exit.

## 3. Byte-for-Byte Determinism Rule (Fixed-Point `slc1 == slc2`)

- **Never iterate `Map` buckets directly.** Whenever insertion order matters (types, symbols, constants, externs, functions, specializations), maintain a parallel insertion-ordered `List[...]` alongside any lookup `Map`.
- Directory loading uses `os.list_dir`, which returns entries sorted lexicographically (excluding `.` and `..`).

## 4. Stage 0 Compatibility Notes

- Avoid `for x in list` over non-Copy element types (`String`, structs containing `List`/`String`); use `for i in 0..<list.len` and index `list[i]` directly.
- Every `switch` over an `enum` must be exhaustive (cover all variants or include `default:`).
- Pass `mut` at call sites for mutable non-`self` parameters, and `move` when transferring owned locals into `move` parameters or `List.push`.
- Bootstrap artifact target (later waves): `slc1 build --emit-c --portable-c self -o bootstrap/slc_boot.c` must compile cleanly under both `clang` and `gcc`.

## 5. Wave 1 Public API

- `self/span.slc`:
  - `const NO_ID u32 = 0xFFFFFFFF`
  - `struct Span { file_id u32, start u32, end u32 }`
  - `struct SourceFile { path String, src String, line_starts List[u32] }`
  - `struct SourceMap { files List[SourceFile] }`
  - `pub fn new_source_map() SourceMap`
  - `impl SourceMap`: `add_file(mut self, move path String, move src String) u32`, `line_col(self, file_id u32, offset u32) (u32, u32)`, `line_text(self, file_id u32, line u32) String`
  - `struct Diag { code String, msg String, sp Span, is_warn bool }`
  - `struct DiagBag { items List[Diag], err_count u32 }`
  - `pub fn new_diag_bag() DiagBag`
  - `impl DiagBag`: `error(mut self, code Str, sp Span, move msg String)`, `error_str(mut self, code Str, sp Span, msg Str)`, `warn(mut self, code Str, sp Span, move msg String)`, `has_errors(self) bool`, `render_all(self, sm SourceMap) String`
- `self/token.slc`:
  - `enum TokKind` (all literals, 34 keywords, delimiters, operators; `asm`, `bits`, `in`, `some` remain `TokKind.Ident`)
  - `struct Token { kind TokKind, file_id u32, start u32, end u32, after_nl bool }`
  - `pub fn tok_span(tok Token) Span`
  - `pub fn tok_text(sm SourceMap, tok Token) String`
  - `pub fn lookup_keyword(s String) TokKind`
  - `pub fn tok_kind_name(k TokKind) Str`
- `self/lexer.slc`:
  - `pub fn tokenize_file(file_id u32, src String, mut toks List[Token], mut diags DiagBag)`
- `self/ast.slc`:
  - `struct Ast` holding `files`, `decls`, `stmts`, `exprs`, `types`, `params`, `fields`, `variants`, `bit_fields`, `view_fields`, `attrs`, `arms`, `case_items`, `bit_segs`, `cascade_steps`, `call_args`, `struct_inits`, `u32_pool`, `strs`
  - `pub fn new_ast() Ast` and `add_*` / `push_u32` / `intern_str` methods
- `self/main.slc`:
  - `pub fn main()` supporting `--self-test` and `lex <file.slc | dir>`
