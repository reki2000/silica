# AGENTS.md

Instructions for AI coding agents working in this repository.

## Writing Silica (`.slc`) Code
- Read [`docs/LLM_GUIDE.md`](docs/LLM_GUIDE.md) first (~3.5k tokens) instead of loading the long design docs (`docs/CONCURRENCY.md`, `docs/GPU_STDLIB.md`).
- For `std.thread` or `std.gpu` APIs, inspect [`stdlib/thread/thread.slc`](stdlib/thread/thread.slc) or [`stdlib/gpu/gpu.slc`](stdlib/gpu/gpu.slc) directly.
- Validate any `.slc` changes with `./bin/slc check <path>` and format with `./bin/slc fmt <path>`.

## Compiler & Repository Rules
- **Zero Go**: The Go Stage 0 compiler has been removed. Do not add `.go` or `go.mod` files.
- **Self-hosting fixed point**: Whenever you edit `self/`, run `make CC=clang bootstrap` (and `make CC=gcc bootstrap` when available) to regenerate `bootstrap/slc_boot.c` and verify `bootstrap/slc_boot.c == bin/s1_port.c == bin/s2_port.c` with 0 C warnings.
- **Tests**: Run `make test` (and `make test-selfhost-debug` for ASan/UBSan + bounds checks) before finishing.
- **Naming**: Types, enum/error variants, and generic type parameters must start with uppercase ASCII; `package`/`import` segments must be strict `snake_case`; built-in and stdlib APIs use `camelCase`.
