# AGENTS.md

Instructions for AI coding agents working in this repository.

## Writing Silica (`.slc`) Code
- Read [`docs/LLM_GUIDE.md`](docs/LLM_GUIDE.md) first (~3.5k tokens) for a compact language reference.
- For `std.thread` or `std.gpu` APIs, inspect [`stdlib/thread/thread.slc`](stdlib/thread/thread.slc) or [`stdlib/gpu/gpu.slc`](stdlib/gpu/gpu.slc) directly.
- Validate any `.slc` changes with `./bin/slc check <path>` and format with `./bin/slc fmt <path>`.

## Compiler & Repository Rules
- **Self-hosting fixed point**: Whenever you edit `self/`, run `make CC=clang bootstrap` (and `make CC=gcc bootstrap` when available) to verify `bin/s2_port.c == bin/s3_port.c` with 0 C warnings. Do not update `bootstrap/slc_boot.c` on routine commits; only run `make update-bootstrap` when `self/` starts relying on newly added compiler features or at release milestones.
- **Tests**: Run `make test` (and `make test-selfhost-debug` for ASan/UBSan + bounds checks) before finishing.
- **Naming**: Types, enum/error variants, and generic type parameters must start with uppercase ASCII; `package`/`import` segments must be strict `snake_case`; functions, methods, fields, variables, attributes, and built-in and stdlib APIs use `camelCase` (constants use `UPPER_CASE`; C symbols such as `slc_*` keep their C names).
