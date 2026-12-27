# Silica Stage 1 Self-Hosting Contracts (`self/`, `package slc`)

This document is the shared architecture contract for the self-hosted Silica compiler written in Silica (`self/*.slc`, single package `package slc`; see `self/version.slc` for the current version).

## 1. Module Map

All compiler modules live in `self/` and share `package slc`:

| File | Stage | Status | Responsibility |
| :--- | :---: | :---: | :--- |
| `self/span.slc` | 1 | Implemented | `NO_ID`, `Span`, `SourceFile`, `SourceMap`, `Diag`, `DiagBag`, multi-span diagnostic renderer |
| `self/token.slc` | 1 | Implemented | `TokKind` (mirrors `internal/lexer/token.go`), `Token` (Copy, zero heap alloc), `lookup_keyword`, `tok_text` |
| `self/lexer.slc` | 1 | Implemented | Full Silica lexer (`after_nl` ASI, nested `/* */`, radices, float vs `..`/`..<`/`..=`, escapes, UTF-8, `E0101`) |
| `self/ast.slc` | 1 | Implemented | Flat-Arena AST (`Ast`, `DeclNode`, `StmtNode`, `ExprNode`, `TypeNode`, auxiliary nodes, `u32_pool`, `strs`) |
| `self/parser.slc` | 1 | Implemented | Recursive-descent + Pratt parser for [GRAMMAR.md](GRAMMAR.md) |
| `self/types.slc` | 1 | Implemented | Type representation, interning, layout, `NeedsDrop`, `IsCopy`, `IsSecondClass` |
| `self/checker.slc` | 1 | Implemented | Multi-file HIR lowering, split `impl`, built-in generics (`List`, `Map`, `Own`), UFCS, type checking |
| `self/codegen.slc` | 1 | Implemented | Deterministic C23 and `--portable-c` backend |
| `self/main.slc` | 1 | Implemented | CLI entry point (`--self-test`, `lex`, `parse`, `check`, `build`, `run`) |
| `self/version.slc` | 1 | Implemented | `slc_version()`, the only place that holds the version. Stage 0 embeds this file. After a change, regenerate `bootstrap/slc_boot.c` |
| `self/pat.slc` | 2 | Planned | 64-bit ternary hypercube solver (`E0401`/`E0409`/`E0410`), dense table & decision tree planner (currently in Stage 0 Go compiler) |
| `self/borrowck.slc` | 2 | Planned | Second-class borrows, disjoint `view` paths, Move tracking, `become` & `unsafe` checks (currently in Stage 0 Go compiler) |
| `self/bindgen.slc` | 2 | Planned | C header, Dart FFI bindings, Flutter Native Assets `hook/build.dart` (currently in Stage 0 Go compiler) |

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
  - `CascadeStepNode`: `expr_id` is the place of an assignment, whose value is `rhs_id`, or the call. In it the target of the cascade is an `Ident` with the hidden name `CASCADE_TARGET`.
- **Strings**: Interned/appended into `strs List[String]`, referenced by `u32` ID (`NO_ID` for absent). Tokens store only `(file_id u32, start u32, end u32)` byte offsets into `SourceMap.files[file_id].src` (zero heap allocation per token).
- **Deterministic drop**: Owned containers (`List`, `String`, `Map`) live in top-level arena structs (`SourceMap`, `DiagBag`, `Ast`) and are freed deterministically on scope exit.

## 3. Byte-for-Byte Determinism Rule (Fixed-Point `slc1 == slc2`)

- **Never iterate `Map` buckets directly.** Whenever insertion order matters (types, symbols, constants, externs, functions, specializations), maintain a parallel insertion-ordered `List[...]` alongside any lookup `Map`.
- Directory loading uses `os.list_dir`, which returns entries sorted lexicographically (excluding `.` and `..`).

## 4. Stage 0 Compatibility Notes

- Avoid `for x in list` over non-Copy element types (`String`, structs containing `List`/`String`); use `for i in 0..<list.len` and index `list[i]` directly.
- Every branching `if x { ... }` over an `enum` must be exhaustive (cover all variants or include `else:`).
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
  - `enum TokKind` (all literals, keywords, delimiters, operators; contextual words such as `view`, `of`, `as`, `in` remain `TokKind.Ident`)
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
  - `pub fn main()` supporting `--self-test`, `lex`, `parse`, `check`, `build`, and `run`

## 6. Wave 3 Public API (`types.slc` & `checker.slc`)

Wave 3 lowers `Ast` into an interned `TypeArena` and deterministic declaration/side-tables in `CheckedProg` so Wave 4 (`codegen.slc`) can emit C directly without re-inferring types or re-resolving names.

- `self/types.slc`:
  - Pre-registered `TypeId` constants (`u32`): `TY_ERROR=0`, `TY_VOID=1`, `TY_BOOL=2`, `TY_U8=3`, `TY_U16=4`, `TY_U32=5`, `TY_U64=6`, `TY_I8=7`, `TY_I16=8`, `TY_I32=9`, `TY_I64=10`, `TY_USIZE=11`, `TY_ISIZE=12`, `TY_F32=13`, `TY_F64=14`, `TY_STR=15`, `TY_STRING=16`, `TY_UNTYPED_INT=17`, `TY_UNTYPED_FLOAT=18`, `TY_UNTYPED_OPT=19`.
  - `enum TyKind` and Copy `struct TypeInfo`.
  - `struct TypeArena` with insertion-ordered `infos`, `mangles`, `elem_pool`, `drop_cache`, and lookup-only `intern Map[String, u32]` (canonical mangle -> `TypeId`, so type equality is `t1 == t2`).
- `self/checker.slc`:
  - Declaration tables (insertion-ordered; `Map`s are lookup-only and never iterated):
    - `structs List[StructInfo]` + `struct_fields List[ResolvedField]` + `struct_map Map[String, u32]`
    - `enums List[EnumInfo]` + `enum_variants List[ResolvedVariant]` + `enum_map Map[String, u32]`
    - `bitstructs List[BitStructInfo]` + `bit_fields List[ResolvedBitField]` + `bitstruct_map Map[String, u32]`
    - `consts List[ConstInfo]` + `const_map Map[String, u32]`
    - `funcs List[FuncInfo]` + `func_params List[ResolvedParam]` + `fn_map Map[String, u32]` + `method_map Map[String, u32]`
  - Side-tables indexed 1-to-1 with `Ast`:
    - `expr_types List[u32]`: concrete resolved `TypeId` for every `Ast.exprs[i]` (untyped literals stamped via `coerce_expr`).
    - `expr_res List[ExprRes]`: resolution kind (`ResKind`) + `target_id`, `aux_id`, `is_ufcs`.
    - `stmt_types List[u32]`, `stmt_aux List[u32]` (`ForIn` iter kind `0=range_excl, 1=range_incl, 2=array, 3=slice, 4=list, 5=string`; `LetTuple` elem `TypeId` list start in `CheckedProg.u32_pool`).
    - `case_res List[CaseRes]` (`enum_id`, `variant_id`, binding `TypeId` slice in `CheckedProg.u32_pool`).
  - `ResKind` op codes:
    - `ListOp`: `0=new, 1=with_cap, 2=push, 3=pop, 4=len, 5=is_empty, 6=clear, 7=as_slice` (`aux_id = list_tid`)
    - `MapOp`: `0=new, 1=set, 2=get, 3=has, 4=remove, 5=len, 6=clear` (`aux_id = map_tid`)
    - `StringOp`: `0=new, 1=from, 2=to_string, 3=from_slice, 4=clone, 5=push_byte, 6=push_str, 7=push_string, 8=push_u64, 9=push_i64, 10=push_hex, 11=len, 12=is_empty, 13=byte_at, 14=as_bytes, 15=cstr, 16=eq, 17=eq_str, 18=clear`
    - `OsOp`: `0=argc, 1=argv, 2=read_file, 3=write_file, 4=exec, 5=exec_args, 6=print, 7=println, 8=eprint, 9=eprintln, 10=exit, 11=is_dir, 12=list_dir, 13=remove_file, 14=mkdir_all, 15=pid`
    - `RuntimeOp`: `0=print_u64, 1=print_i64, 2=print_hex, 3=assert_eq, 4=assert_true, 5=debug_assert_eq, 6=debug_assert`
    - `MathOp`: `0=sqrt, 1=abs, 2=floor, 3=ceil, 4=trunc, 5=round, 6=is_nan, 7=is_inf, 8=clamp`
    - `EndianMemOp`: `0=read_u16le, 1=read_u32le, 2=read_u16be, 3=read_u32be, 4=write_u16le, 5=write_u32le, 6=write_u16be, 7=write_u32be`
  - `pub fn check_files(sm SourceMap, ast Ast, mut diags DiagBag) CheckedProg`

## 7. Wave 4 (`codegen.slc`, CLI `build`/`run`, and Zero-Go Bootstrap)

- `self/codegen.slc`:
  - `pub fn emit_c(sm SourceMap, ast Ast, mut prog CheckedProg, portable bool) String`
  - `pub fn emit_c_ex(sm SourceMap, ast Ast, mut prog CheckedProg, portable bool, debug bool) String`
  - `pub fn emit_c_opts(sm SourceMap, ast Ast, mut prog CheckedProg, portable bool, debug bool, target String) String`
  - Fully deterministic: walks `TypeId`s (`0..<prog.types.infos.len`) and declaration lists in exact insertion order; never iterates `Map` buckets.
  - Emits C23, `--portable-c`, `--debug` (with `file:line` checks), and freestanding `wasm32` (`SLC_WASM_FREESTANDING` + `SLC_EXPORT_WASM`) output.
  - Optimization parity with Stage 0: `{ T val; bool has; }` Option layout, `SLC_UNLIKELY` + `SLC_COLD` out-of-line failure helpers, and `SLC_ASSUME` for non-exported sub-width integer parameters in release builds.
  - Precomputes `drop_flags` once, uses unique numbered local C names to avoid shadowing collisions, drops owned locals in reverse scope order on exit/`return`/`break`/`continue`, wraps owned read-only rvalues in temporary-cleanup statement expressions, and uses `slc_take_*` on owned local lvalue moves.
- `self/main.slc`:
  - `slc build <file.slc | dir> [-o out] [--target native|wasm32|wasm32-wasi] [--target-cpu <cpu>] [--shared] [--emit-c] [--emit-asm] [--portable-c] [--debug] [-O0|-O1|-O2|-O3]`
  - `slc run <file.slc | dir> [--target-cpu <cpu>] [--debug] [-O0|-O2] [-- args...]`
- Zero-Go Bootstrap (`bootstrap/slc_boot.c` + `Makefile`):
  - `bootstrap/slc_boot.c` is frozen from the verified fixed-point `--portable-c` output (`slc1 == slc2`).
  - `make bootstrap` (with default `CC=clang` or `CC=gcc`) compiles `bin/slc0` directly from `bootstrap/slc_boot.c`, builds `bin/slc1` and `bin/slc2`, and verifies byte-for-byte convergence without Go.

## 8. Language Coverage

The Stage 1 parser accepts the whole grammar. For syntax that the checker or code generator does not implement, it reports `E0199` ("not supported by the self-hosted compiler yet"):

- user-defined generics, constant generic parameters, and explicit type arguments
- unions other than `T | None`, `pop`/`get`/`remove` on a collection of `T | None`, `error` declarations, `is`, and postfix `?`
- `defer`, f-strings, and `return`/`break`/`continue` as expressions
- function pointer types, calls through function pointers, and closures (`|...| ...` / `|| ...`)
- `size_of`, `offset_of`, array lengths other than a literal (including `[_]T`), qualified type names, `import`, `spawn`, and `thread.scope`

`self/*.slc` therefore uses the rest of the language only. `tests/syntax/` holds programs that both parsers accept or reject, and `syntax_core.slc`, `optional.slc`, `copy.slc`, `arrays.slc`, `array_values.slc`, `evaluation_order.slc` and `loop_exits.slc` in `tests/run/` must print the same result with both compilers.
