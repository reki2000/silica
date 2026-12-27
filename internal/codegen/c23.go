// Package codegen lowers typed Silica HIR programs into Clang 21 C23 source code,
// extracts bindgen ExportModules for @export symbols, and invokes Clang to build
// native executables, shared libraries, or assembly.
package codegen

import (
	"fmt"
	"sort"
	"strings"

	"silica/internal/hir"
	"silica/internal/pat"
	"silica/internal/span"
	"silica/self"
)

type localInfo struct {
	name       string
	cName      string
	typ        *hir.Type
	isPtrParam bool // param or borrowed local passed as T* or const T*
	isConstPtr bool
	isView     bool
	isArrayPtr bool // param or temp of type [N]E passed as E* or const E*
	isOwned    bool       // owned local needing slc_drop_* at scope exit (idempotent zeroing)
	deferBody  *hir.Block // non-nil for a deferred cleanup block in this scope
}

type scope struct {
	savedLocals map[string]*localInfo // previous bindings (nil if newly introduced)
	owned       []*localInfo          // owned locals declared in this scope, in decl order
	isLoop      bool
	isArm       bool   // the body of an arm, which can be inside a C switch
	breakLabel  string // of a loop with a break inside an arm
}

type vecKey struct {
	mangle string
	typ    *hir.Type
}

type sliceKey struct {
	mangle string
	typ    *hir.Type
}

type tupleKey struct {
	mangle string
	typ    *hir.Type
}

type unionKey struct {
	mangle string
	typ    *hir.Type
}

type listKey struct {
	mangle string
	typ    *hir.Type
}

type mapKey struct {
	mangle string
	typ    *hir.Type
}

type aluKey struct {
	mangle string
	op     string // "add" or "sub"
	typ    *hir.Type
}

type bitcastKey struct {
	name string
	src  *hir.Type
	dst  *hir.Type
}

type satKey struct {
	name string
	op   string // "add" or "sub"
	typ  *hir.Type
}

type bitOpKey struct {
	name string
	op   string // "rol", "ror", "rcl", "rcr", "clz", "popcnt", "rev"
	typ  *hir.Type
}

type dropKey struct {
	mangle string
	typ    *hir.Type
}

type emitter struct {
	prog   *hir.Program
	buf    strings.Builder
	indent int
	tempID int

	scopes []*scope
	locals map[string]*localInfo
	curFn  *hir.FuncDef

	// arrays that C passes by value, which need a struct around them
	usedArrayVals map[string]*hir.Type

	// the functions that threads run, which go behind the declarations of the functions
	spawnDefs strings.Builder
	spawnID   int

	usedVecs     map[string]vecKey
	vecOrder     []string
	usedSlices   map[string]sliceKey
	sliceOrder   []string
	usedTuples   map[string]tupleKey
	tupleOrder   []string
	usedUnions   map[string]unionKey
	unionOrder   []string
	usedLists    map[string]listKey
	listOrder    []string
	usedMaps     map[string]mapKey
	mapOrder     []string
	usedAlu      map[string]aluKey
	aluOrder     []string
	usedBitcasts map[string]bitcastKey
	bitcastOrder []string
	usedSat      map[string]satKey
	satOrder     []string
	usedBitOps   map[string]bitOpKey
	bitOpOrder   []string
	usedSwizzle  map[string]vecKey
	swizzleOrder []string
	usedVecOps   map[string]vecKey
	usedDrops    map[string]dropKey
	dropOrder    []string

	usedOsRead    bool
	usedOsExecArg bool
	usedOsListDir bool

	portable bool
	debug    bool
	target   string
	sm       *span.SourceMap
	hasMain  bool
	mainCode bool // `main` returns the exit code
}

// standardLibcSkip lists C standard library functions already declared by the
// headers emitted at the top of generated C23 code. Re-declaring them with
// Silica's pointer types (e.g. uint8_t* vs void*) causes conflicting-type errors.
var standardLibcSkip = map[string]bool{
	"calloc":   true,
	"malloc":   true,
	"realloc":  true,
	"free":     true,
	"memcpy":   true,
	"memset":   true,
	"memmove":  true,
	"memcmp":   true,
	"exit":     true,
	"abort":    true,
	"printf":   true,
	"fprintf":  true,
	"snprintf": true,
	"puts":     true,
	"putchar":  true,
	"strlen":   true,
	"strcmp":   true,
}

// EmitOptions controls C code generation mode.
type EmitOptions struct {
	PortableC bool
	Debug     bool
	Target    string
	SourceMap *span.SourceMap
}

// EmitC23 lowers a typed HIR program into standalone C23 source compatible with
// Clang 21 (`-std=c23 -Wall -Wextra -Werror`).
func EmitC23(prog *hir.Program) (string, error) {
	return EmitC(prog, EmitOptions{})
}

// EmitC lowers a typed HIR program into standalone C source using opts.
func EmitC(prog *hir.Program, opts EmitOptions) (string, error) {
	if prog == nil {
		return "", fmt.Errorf("codegen: nil HIR program")
	}

	e := &emitter{
		prog:          prog,
		locals:        make(map[string]*localInfo),
		usedArrayVals: make(map[string]*hir.Type),
		usedVecs:      make(map[string]vecKey),
		usedSlices:    make(map[string]sliceKey),
		usedTuples:    make(map[string]tupleKey),
		usedUnions:      make(map[string]unionKey),
		usedLists:     make(map[string]listKey),
		usedMaps:      make(map[string]mapKey),
		usedAlu:       make(map[string]aluKey),
		usedBitcasts:  make(map[string]bitcastKey),
		usedSat:       make(map[string]satKey),
		usedBitOps:    make(map[string]bitOpKey),
		usedSwizzle:   make(map[string]vecKey),
		usedVecOps:    make(map[string]vecKey),
		usedDrops:     make(map[string]dropKey),
		portable:      opts.PortableC,
		debug:         opts.Debug,
		target:        opts.Target,
		sm:            opts.SourceMap,
	}

	for _, fn := range prog.Funcs {
		if !fn.IsMethod && fn.MangledName == "main" {
			e.hasMain = true
			e.mainCode = fn.ReturnType != nil && fn.ReturnType.IsInt()
			break
		}
	}

	e.collectProgramTypes()

	e.emitPreamble()
	e.emitEndianTypes()
	e.emitPayloadFreeEnums()
	e.emitBitStructs()
	e.emitTypeForwardDecls()
	e.emitVecTypes()
	e.emitSliceTypes()
	e.emitListAndMapStructs()
	if err := e.emitValueTypeDefs(); err != nil {
		return "", err
	}
	arrayVals := e.buf.Len()
	e.emitDropAndTakeForwardDecls()
	e.emitStringRuntime()
	if e.prog.UsesGpu {
		e.emitGpuDropForwardDecls()
	}
	if e.prog.UsesThreads {
		e.emitThreadDropForwardDecls()
	}
	e.emitDropAndTakeDefs()
	e.emitUnionTakeHelpers()
	e.emitListAndMapHelpers()
	e.emitOsRuntime()
	if e.prog.UsesGpu {
		e.emitGpuRuntime()
	}
	if e.prog.UsesThreads {
		e.emitThreadRuntime()
	}
	e.emitStateHelpers()
	e.emitAluHelpers()
	e.emitSatHelpers()
	e.emitBitOpHelpers()
	e.emitBitcastHelpers()
	// before the constants, which can hold function pointers
	e.emitExternDecls()
	e.emitFuncForwardDecls()
	spawns := e.buf.Len()
	e.emitConsts()
	if err := e.emitFuncDefs(); err != nil {
		return "", err
	}
	e.emitMainWrapper()

	out := e.buf.String()
	return out[:arrayVals] + e.arrayValDefs() + out[arrayVals:spawns] + e.spawnDefs.String() + out[spawns:], nil
}

// valType returns the C type that carries a value of type t in a parameter or a result. C
// has no array values, so an array is in a struct with the member `v`.
func (e *emitter) valType(t *hir.Type) string {
	if t == nil || t.Kind != hir.TypeArray {
		return e.cType(t)
	}
	e.usedArrayVals[typeMangle(t)] = t
	return "slc_val_" + typeMangle(t)
}

func (e *emitter) valDecl(t *hir.Type, name string) string {
	if t == nil || t.Kind != hir.TypeArray {
		return e.cDecl(t, name)
	}
	return e.valType(t) + " " + name
}

func (e *emitter) arrayValDefs() string {
	names := make([]string, 0, len(e.usedArrayVals))
	for name := range e.usedArrayVals {
		names = append(names, name)
	}
	sort.Strings(names)
	var b strings.Builder
	for _, name := range names {
		fmt.Fprintf(&b, "typedef struct { %s; } slc_val_%s;\n", e.cDecl(e.usedArrayVals[name], "v"), name)
	}
	return b.String()
}

// emitArrayVal renders ex as a value of valType.
func (e *emitter) emitArrayVal(t *hir.Type, ex hir.Expr) string {
	if c, ok := ex.(*hir.CallExpr); ok {
		return e.emitCall(c)
	}
	ct := e.valType(t)
	if al, ok := ex.(*hir.ArrayLitExpr); ok && isBraceInit(al) {
		return fmt.Sprintf("((%s){ .v = %s })", ct, e.emitArrayBraceInit(al))
	}
	tmp := e.nextTemp("val")
	fill := e.captureStmts(func() { e.emitAssignValueExpr(tmp+".v", ex) })
	return fmt.Sprintf("({ %s %s = {0}; %s %s; })", ct, tmp, fill, tmp)
}

func (e *emitter) nextTemp(prefix string) string {
	e.tempID++
	return fmt.Sprintf("__%s_%d", prefix, e.tempID)
}

func (e *emitter) writef(format string, args ...any) {
	fmt.Fprintf(&e.buf, format, args...)
}

func (e *emitter) linef(format string, args ...any) {
	for i := 0; i < e.indent; i++ {
		e.buf.WriteString("    ")
	}
	fmt.Fprintf(&e.buf, format, args...)
	e.buf.WriteByte('\n')
}

func (e *emitter) spanLoc(sp span.Span) (string, int) {
	if e.sm == nil || sp.File == 0 {
		return "<unknown>", 0
	}
	line, _ := e.sm.LineCol(sp.File, sp.Start)
	return e.sm.FileName(sp.File), line
}

func (e *emitter) cLocArgs(sp span.Span) string {
	file, line := e.spanLoc(sp)
	return fmt.Sprintf("%s, %d", escapeCString(file), line)
}

func (e *emitter) isWasmFreestanding() bool {
	return e.target == "wasm32" || e.target == "wasm32-webgpu"
}

func (e *emitter) emitPreamble() {
	if e.portable {
		e.buf.WriteString("// Code generated by Silica " + self.Version + " compiler (--portable-c bootstrap mode).\n")
	} else {
		e.buf.WriteString("// Code generated by Silica " + self.Version + " compiler (C23 backend).\n")
	}
	if e.debug {
		e.buf.WriteString("#ifndef SLC_DEBUG\n#define SLC_DEBUG 1\n#endif\n")
		if e.prog.UsesGpu {
			e.buf.WriteString("#ifndef SLC_GPU_DEBUG\n#define SLC_GPU_DEBUG 1\n#endif\n")
		}
	}
	if e.target == "wasm32-webgpu" {
		e.buf.WriteString("#ifndef SLC_GPU_WASM\n#define SLC_GPU_WASM 1\n#endif\n")
	}
	if e.isWasmFreestanding() {
		e.buf.WriteString("#ifndef SLC_WASM_FREESTANDING\n#define SLC_WASM_FREESTANDING 1\n#endif\n#ifndef SLC_WASM_REACTOR\n#define SLC_WASM_REACTOR 1\n#endif\n")
		e.buf.WriteString(`#include <stdint.h>
#include <stdbool.h>
#include <stddef.h>

#define SLC_UNUSED __attribute__((unused))
#define SLC_NORETURN __attribute__((noreturn))
#define SLC_UNLIKELY(x) __builtin_expect(!!(x), 0)
#define SLC_COLD __attribute__((noinline, cold, noreturn))
#define SLC_ALWAYS_INLINE __attribute__((always_inline))
#define SLC_NOINLINE __attribute__((noinline))
#define SLC_UNREACHABLE() __builtin_trap()
#define SLC_PRESERVE_NONE
#define SLC_EXPORT __attribute__((visibility("default")))
#define SLC_EXPORT_WASM(name) __attribute__((export_name(name)))
#define SLC_WASM_IMPORT(mod, name) __attribute__((import_module(mod), import_name(name)))
#ifdef SLC_DEBUG
#define SLC_ASSUME(x) ((void)0)
#else
#define SLC_ASSUME(x) __builtin_assume(x)
#endif
#define SLC_BSWAP16(x) __builtin_bswap16(x)
#define SLC_BSWAP32(x) __builtin_bswap32(x)
#define SLC_BSWAP64(x) __builtin_bswap64(x)

SLC_WASM_IMPORT("env", "slc_write_stdout") extern void slc_wasm_write_stdout(const uint8_t* ptr, size_t len);
SLC_WASM_IMPORT("env", "slc_write_stderr") extern void slc_wasm_write_stderr(const uint8_t* ptr, size_t len);
SLC_WASM_IMPORT("env", "slc_exit") extern void slc_wasm_exit(int32_t code);

static inline SLC_UNUSED void* slc_wasm_memcpy(void* dst, const void* src, size_t n) {
    unsigned char* d = (unsigned char*)dst;
    const unsigned char* s = (const unsigned char*)src;
    for (size_t i = 0; i < n; i++) d[i] = s[i];
    return dst;
}
static inline SLC_UNUSED void* slc_wasm_memmove(void* dst, const void* src, size_t n) {
    unsigned char* d = (unsigned char*)dst;
    const unsigned char* s = (const unsigned char*)src;
    if (d < s) {
        for (size_t i = 0; i < n; i++) d[i] = s[i];
    } else if (d > s) {
        for (size_t i = n; i > 0; i--) d[i - 1] = s[i - 1];
    }
    return dst;
}
static inline SLC_UNUSED void* slc_wasm_memset(void* dst, int val, size_t n) {
    unsigned char* d = (unsigned char*)dst;
    unsigned char v = (unsigned char)val;
    for (size_t i = 0; i < n; i++) d[i] = v;
    return dst;
}
static inline SLC_UNUSED int slc_wasm_memcmp(const void* a, const void* b, size_t n) {
    const unsigned char* pa = (const unsigned char*)a;
    const unsigned char* pb = (const unsigned char*)b;
    for (size_t i = 0; i < n; i++) {
        if (pa[i] != pb[i]) return (int)pa[i] - (int)pb[i];
    }
    return 0;
}
static inline SLC_UNUSED size_t slc_wasm_strlen(const char* s) {
    size_t n = 0;
    while (s[n] != '\0') n++;
    return n;
}
static inline SLC_UNUSED int slc_wasm_strcmp(const char* a, const char* b) {
    size_t i = 0;
    while (a[i] != '\0' && a[i] == b[i]) i++;
    return (int)(unsigned char)a[i] - (int)(unsigned char)b[i];
}
#define memcpy slc_wasm_memcpy
#define memmove slc_wasm_memmove
#define memset slc_wasm_memset
#define memcmp slc_wasm_memcmp
#define strlen slc_wasm_strlen
#define strcmp slc_wasm_strcmp

#define sqrtf(x) __builtin_sqrtf(x)
#define sqrt(x) __builtin_sqrt(x)
#define fabsf(x) __builtin_fabsf(x)
#define fabs(x) __builtin_fabs(x)
#define floorf(x) __builtin_floorf(x)
#define floor(x) __builtin_floor(x)
#define ceilf(x) __builtin_ceilf(x)
#define ceil(x) __builtin_ceil(x)
#define truncf(x) __builtin_truncf(x)
#define trunc(x) __builtin_trunc(x)
#define roundf(x) __builtin_roundf(x)
#define round(x) __builtin_round(x)
#define isnan(x) ((x) != (x))
#define isinf(x) __builtin_isinf(x)

extern unsigned char __heap_base;
typedef struct slc_wasm_blk {
    size_t size;
    size_t free_flag;
    struct slc_wasm_blk* next;
    size_t _pad;
} slc_wasm_blk;
static slc_wasm_blk* slc_wasm_free_head = NULL;
static size_t slc_wasm_heap_cur = 0;

static inline size_t slc_wasm_align16(size_t n) {
    return (n + 15U) & ~((size_t)15U);
}
static inline SLC_UNUSED void* slc_wasm_malloc(size_t n) {
    if (n == 0) n = 1;
    size_t need = slc_wasm_align16(n);
    slc_wasm_blk* prev = NULL;
    slc_wasm_blk* cur = slc_wasm_free_head;
    while (cur != NULL) {
        if (cur->free_flag && cur->size >= need) {
            cur->free_flag = 0;
            if (prev == NULL) slc_wasm_free_head = cur->next;
            else prev->next = cur->next;
            cur->next = NULL;
            return (void*)(cur + 1);
        }
        prev = cur;
        cur = cur->next;
    }
    if (slc_wasm_heap_cur == 0) {
        slc_wasm_heap_cur = slc_wasm_align16((size_t)(uintptr_t)&__heap_base);
    }
    size_t hdr = sizeof(slc_wasm_blk);
    size_t total = hdr + need;
    size_t mem_bytes = (size_t)__builtin_wasm_memory_size(0) * 65536U;
    if (slc_wasm_heap_cur + total > mem_bytes) {
        size_t missing = (slc_wasm_heap_cur + total) - mem_bytes;
        size_t pages = (missing + 65535U) / 65536U;
        if (__builtin_wasm_memory_grow(0, pages) == (size_t)-1) return NULL;
    }
    slc_wasm_blk* blk = (slc_wasm_blk*)(uintptr_t)slc_wasm_heap_cur;
    slc_wasm_heap_cur += total;
    blk->size = need;
    blk->free_flag = 0;
    blk->next = NULL;
    blk->_pad = 0;
    return (void*)(blk + 1);
}
static inline SLC_UNUSED void slc_wasm_free(void* p) {
    if (p == NULL) return;
    slc_wasm_blk* blk = ((slc_wasm_blk*)p) - 1;
    if (blk->free_flag) return;
    blk->free_flag = 1;
    blk->next = slc_wasm_free_head;
    slc_wasm_free_head = blk;
}
static inline SLC_UNUSED void* slc_wasm_calloc(size_t count, size_t size) {
    if (count != 0 && size > ((size_t)-1) / count) return NULL;
    size_t total = count * size;
    void* p = slc_wasm_malloc(total);
    if (p != NULL) slc_wasm_memset(p, 0, total);
    return p;
}
static inline SLC_UNUSED void* slc_wasm_realloc(void* p, size_t n) {
    if (p == NULL) return slc_wasm_malloc(n);
    if (n == 0) { slc_wasm_free(p); return NULL; }
    slc_wasm_blk* blk = ((slc_wasm_blk*)p) - 1;
    if (blk->size >= n) return p;
    void* np = slc_wasm_malloc(n);
    if (np == NULL) return NULL;
    slc_wasm_memcpy(np, p, blk->size);
    slc_wasm_free(p);
    return np;
}
#define malloc slc_wasm_malloc
#define calloc slc_wasm_calloc
#define realloc slc_wasm_realloc
#define free slc_wasm_free

SLC_EXPORT SLC_EXPORT_WASM("slc_alloc") void* slc_alloc(size_t n) { return slc_wasm_malloc(n); }
SLC_EXPORT SLC_EXPORT_WASM("slc_free") void slc_free(void* p) { slc_wasm_free(p); }

static inline SLC_UNUSED size_t slc_fmt_u64(char* buf, uint64_t v) {
    char tmp[24];
    size_t k = 0;
    if (v == 0) { buf[0] = '0'; return 1; }
    while (v > 0) { tmp[k++] = (char)('0' + (v % 10ULL)); v /= 10ULL; }
    for (size_t i = 0; i < k; i++) buf[i] = tmp[k - 1 - i];
    return k;
}
static inline SLC_UNUSED size_t slc_fmt_i64(char* buf, int64_t v) {
    if (v < 0) {
        buf[0] = '-';
        uint64_t mag = (uint64_t)(-(v + 1)) + 1ULL;
        return 1 + slc_fmt_u64(buf + 1, mag);
    }
    return slc_fmt_u64(buf, (uint64_t)v);
}
static inline SLC_UNUSED size_t slc_fmt_hex(char* buf, uint64_t v) {
    static const char hex[] = "0123456789abcdef";
    char tmp[24];
    size_t k = 0;
    buf[0] = '0'; buf[1] = 'x';
    if (v == 0) { buf[2] = '0'; return 3; }
    while (v > 0) { tmp[k++] = hex[v & 0xFU]; v >>= 4U; }
    for (size_t i = 0; i < k; i++) buf[2 + i] = tmp[k - 1 - i];
    return 2 + k;
}
static inline SLC_UNUSED void slc_wasm_err_cstr(const char* s) {
    slc_wasm_write_stderr((const uint8_t*)s, slc_wasm_strlen(s));
}
static inline SLC_UNUSED void slc_wasm_err_u64(uint64_t v) {
    char b[32];
    slc_wasm_write_stderr((const uint8_t*)b, slc_fmt_u64(b, v));
}
static inline SLC_UNUSED void slc_wasm_err_hex(uint64_t v) {
    char b[32];
    slc_wasm_write_stderr((const uint8_t*)b, slc_fmt_hex(b, v));
}
static inline SLC_UNUSED void slc_wasm_err_loc(const char* file, int line) {
    slc_wasm_err_cstr(file);
    slc_wasm_err_cstr(":");
    slc_wasm_err_u64((uint64_t)(line < 0 ? 0 : line));
    slc_wasm_err_cstr(": ");
}

static int slc_g_argc SLC_UNUSED = 0;
static char** slc_g_argv SLC_UNUSED = NULL;

typedef struct { const uint8_t* ptr; size_t len; } slc_str;
typedef struct { uint8_t* ptr; size_t len; size_t cap; } slc_string;

static inline SLC_UNUSED void slc_print_u64(uint64_t v) {
    char b[32];
    size_t n = slc_fmt_u64(b, v);
    b[n++] = '\n';
    slc_wasm_write_stdout((const uint8_t*)b, n);
}
static inline SLC_UNUSED void slc_print_i64(int64_t v) {
    char b[32];
    size_t n = slc_fmt_i64(b, v);
    b[n++] = '\n';
    slc_wasm_write_stdout((const uint8_t*)b, n);
}
static inline SLC_UNUSED void slc_print_hex(uint64_t v) {
    char b[32];
    size_t n = slc_fmt_hex(b, v);
    b[n++] = '\n';
    slc_wasm_write_stdout((const uint8_t*)b, n);
}

static SLC_UNUSED SLC_COLD void slc_assert_eq_fail(uint64_t got, uint64_t want) {
    slc_wasm_err_cstr("assertion failed: got "); slc_wasm_err_u64(got);
    slc_wasm_err_cstr(" ("); slc_wasm_err_hex(got);
    slc_wasm_err_cstr("), want "); slc_wasm_err_u64(want);
    slc_wasm_err_cstr(" ("); slc_wasm_err_hex(want);
    slc_wasm_err_cstr(")\n");
    __builtin_trap();
}
static SLC_UNUSED SLC_COLD void slc_assert_true_fail(void) {
    slc_wasm_err_cstr("assertion failed: condition is false\n");
    __builtin_trap();
}
static SLC_UNUSED SLC_COLD void slc_bounds_fail(size_t off, size_t width, size_t len) {
    slc_wasm_err_cstr("bounds check failed: offset "); slc_wasm_err_u64((uint64_t)off);
    slc_wasm_err_cstr(" + "); slc_wasm_err_u64((uint64_t)width);
    slc_wasm_err_cstr(" > len "); slc_wasm_err_u64((uint64_t)len);
    slc_wasm_err_cstr("\n");
    __builtin_trap();
}
static SLC_UNUSED SLC_COLD void slc_copy_len_fail(size_t dst, size_t src) {
    slc_wasm_err_cstr("copy_from with different lengths: "); slc_wasm_err_u64((uint64_t)dst);
    slc_wasm_err_cstr(" from "); slc_wasm_err_u64((uint64_t)src);
    slc_wasm_err_cstr("\n");
    __builtin_trap();
}
static SLC_UNUSED SLC_COLD void slc_oom_fail(void) {
    slc_wasm_err_cstr("out of memory\n");
    __builtin_trap();
}
static SLC_UNUSED SLC_COLD void slc_str_oob_fail(size_t i, size_t len) {
    slc_wasm_err_cstr("string index out of bounds: "); slc_wasm_err_u64((uint64_t)i);
    slc_wasm_err_cstr(" >= "); slc_wasm_err_u64((uint64_t)len);
    slc_wasm_err_cstr("\n");
    __builtin_trap();
}
static SLC_UNUSED SLC_COLD void slc_str_slice_fail(size_t lo, size_t hi, size_t len) {
    slc_wasm_err_cstr("string slice bounds out of range: "); slc_wasm_err_u64((uint64_t)lo);
    slc_wasm_err_cstr(".."); slc_wasm_err_u64((uint64_t)hi);
    slc_wasm_err_cstr(" (len "); slc_wasm_err_u64((uint64_t)len);
    slc_wasm_err_cstr(")\n");
    __builtin_trap();
}
static SLC_UNUSED SLC_COLD void slc_list_oob_fail(size_t i, size_t len) {
    slc_wasm_err_cstr("list index out of bounds: "); slc_wasm_err_u64((uint64_t)i);
    slc_wasm_err_cstr(" >= "); slc_wasm_err_u64((uint64_t)len);
    slc_wasm_err_cstr("\n");
    __builtin_trap();
}
static SLC_UNUSED SLC_COLD void slc_argv_oob_fail(size_t i, size_t argc) {
    slc_wasm_err_cstr("os.argv index out of bounds: "); slc_wasm_err_u64((uint64_t)i);
    slc_wasm_err_cstr(" >= "); slc_wasm_err_u64((uint64_t)argc);
    slc_wasm_err_cstr("\n");
    __builtin_trap();
}
`)
	} else {
		e.buf.WriteString(`#if defined(_MSC_VER) && !defined(__clang__)
#error "Silica needs Clang on Windows: MSVC has no statement expressions and vector types"
#endif
#define _POSIX_C_SOURCE 200809L
#include <stdint.h>
#include <stdbool.h>
#include <stddef.h>
#include <stdlib.h>
#include <stdio.h>
#include <string.h>
#include <math.h>
#include <errno.h>
#if !defined(_WIN32) && !defined(__wasm__)
#include <dirent.h>
#include <sys/stat.h>
#include <sys/wait.h>
#include <unistd.h>
#endif
#if defined(__APPLE__)
#include <TargetConditionals.h>
#endif
#if defined(__SSSE3__)
#include <tmmintrin.h>
#endif

#if defined(__GNUC__) || defined(__clang__)
#define SLC_UNUSED __attribute__((unused))
#define SLC_NORETURN __attribute__((noreturn))
#define SLC_UNLIKELY(x) __builtin_expect(!!(x), 0)
#define SLC_COLD __attribute__((noinline, cold, noreturn))
#define SLC_ALWAYS_INLINE __attribute__((always_inline))
#define SLC_NOINLINE __attribute__((noinline))
#define SLC_UNREACHABLE() __builtin_unreachable()
#define SLC_BSWAP16(x) __builtin_bswap16(x)
#define SLC_BSWAP32(x) __builtin_bswap32(x)
#define SLC_BSWAP64(x) __builtin_bswap64(x)
#else
#define SLC_UNUSED
#define SLC_NORETURN _Noreturn
#define SLC_UNLIKELY(x) (x)
#define SLC_COLD _Noreturn
#define SLC_ALWAYS_INLINE
#define SLC_NOINLINE
#define SLC_UNREACHABLE() abort()
static inline uint16_t SLC_BSWAP16(uint16_t x) { return (uint16_t)((x << 8) | (x >> 8)); }
static inline uint32_t SLC_BSWAP32(uint32_t x) {
    return ((x & 0x000000FFU) << 24) | ((x & 0x0000FF00U) << 8) |
           ((x & 0x00FF0000U) >> 8) | ((x & 0xFF000000U) >> 24);
}
static inline uint64_t SLC_BSWAP64(uint64_t x) {
    return ((uint64_t)SLC_BSWAP32((uint32_t)x) << 32) | (uint64_t)SLC_BSWAP32((uint32_t)(x >> 32));
}
#endif
`)
		if e.portable {
			e.buf.WriteString("\n#define SLC_PRESERVE_NONE\n")
		} else {
			e.buf.WriteString(`
#if defined(__clang__) && !defined(__wasm__)
#define SLC_PRESERVE_NONE __attribute__((preserve_none))
#else
#define SLC_PRESERVE_NONE
#endif
`)
		}
		e.buf.WriteString(`
#ifdef SLC_DEBUG
#define SLC_ASSUME(x) ((void)0)
#elif defined(__clang__)
#define SLC_ASSUME(x) __builtin_assume(x)
#elif defined(__GNUC__)
#define SLC_ASSUME(x) do { if (!(x)) __builtin_unreachable(); } while (0)
#else
#define SLC_ASSUME(x) ((void)0)
#endif

// A Windows DLL exports only the functions that are marked with dllexport.
#if defined(_WIN32)
#define SLC_EXPORT __declspec(dllexport)
#elif defined(__GNUC__) || defined(__clang__)
#define SLC_EXPORT __attribute__((visibility("default")))
#else
#define SLC_EXPORT
#endif

#if defined(__wasm__)
#define SLC_EXPORT_WASM(name) __attribute__((export_name(name)))
#else
#define SLC_EXPORT_WASM(name)
#endif

static int slc_g_argc SLC_UNUSED = 0;
static char** slc_g_argv SLC_UNUSED = NULL;

typedef struct { const uint8_t* ptr; size_t len; } slc_str;
typedef struct { uint8_t* ptr; size_t len; size_t cap; } slc_string;

static inline __attribute__((unused)) void slc_print_u64(uint64_t v) {
    printf("%llu\n", (unsigned long long)v);
}

static inline __attribute__((unused)) void slc_print_i64(int64_t v) {
    printf("%lld\n", (long long)v);
}

static inline __attribute__((unused)) void slc_print_hex(uint64_t v) {
    printf("0x%llx\n", (unsigned long long)v);
}

static SLC_UNUSED SLC_COLD void slc_assert_eq_fail(uint64_t got, uint64_t want) {
    fprintf(stderr, "assertion failed: got %llu (0x%llx), want %llu (0x%llx)\n",
            (unsigned long long)got, (unsigned long long)got,
            (unsigned long long)want, (unsigned long long)want);
    exit(1);
}

static SLC_UNUSED SLC_COLD void slc_assert_true_fail(void) {
    fprintf(stderr, "assertion failed: condition is false\n");
    exit(1);
}

static SLC_UNUSED SLC_COLD void slc_bounds_fail(size_t off, size_t width, size_t len) {
    fprintf(stderr, "bounds check failed: offset %zu + %zu > len %zu\n", off, width, len);
    exit(1);
}

static SLC_UNUSED SLC_COLD void slc_copy_len_fail(size_t dst, size_t src) {
    fprintf(stderr, "copy_from with different lengths: %zu from %zu\n", dst, src);
    exit(1);
}

static SLC_UNUSED SLC_COLD void slc_oom_fail(void) {
    fprintf(stderr, "out of memory\n");
    exit(1);
}

static SLC_UNUSED SLC_COLD void slc_str_oob_fail(size_t i, size_t len) {
    fprintf(stderr, "string index out of bounds: %zu >= %zu\n", i, len);
    exit(1);
}

static SLC_UNUSED SLC_COLD void slc_str_slice_fail(size_t lo, size_t hi, size_t len) {
    fprintf(stderr, "string slice bounds out of range: %zu..%zu (len %zu)\n", lo, hi, len);
    exit(1);
}

static SLC_UNUSED SLC_COLD void slc_list_oob_fail(size_t i, size_t len) {
    fprintf(stderr, "list index out of bounds: %zu >= %zu\n", i, len);
    exit(1);
}


static SLC_UNUSED SLC_COLD void slc_argv_oob_fail(size_t i, size_t argc) {
    fprintf(stderr, "os.argv index out of bounds: %zu >= %zu\n", i, argc);
    exit(1);
}
`)
	}
	e.buf.WriteString(`
static inline __attribute__((unused)) void slc_assert_eq(uint64_t got, uint64_t want) {
    if (SLC_UNLIKELY(got != want)) slc_assert_eq_fail(got, want);
}

static inline __attribute__((unused)) void slc_assert_true(bool cond) {
    if (SLC_UNLIKELY(!cond)) slc_assert_true_fail();
}

static inline __attribute__((unused)) int64_t slc_sx(uint64_t val, unsigned bits) {
    if (bits == 0 || bits >= 64) {
        return (int64_t)val;
    }
    uint64_t mask = (1ULL << bits) - 1ULL;
    uint64_t v = val & mask;
    uint64_t sign = 1ULL << (bits - 1);
    return (int64_t)((v ^ sign) - sign);
}

static inline SLC_UNUSED uint8_t slc_carry_at_63(uint64_t a, uint64_t b, uint8_t cin) {
#if defined(__GNUC__) || defined(__clang__)
    uint64_t s1 = 0, s2 = 0;
    uint8_t c1 = (uint8_t)__builtin_add_overflow(a, b, &s1);
    uint8_t c2 = (uint8_t)__builtin_add_overflow(s1, (uint64_t)(cin & 1U), &s2);
    return (uint8_t)(c1 | c2);
#else
    uint64_t s1 = a + b;
    uint8_t c1 = (uint8_t)(s1 < a);
    uint64_t ci = (uint64_t)(cin & 1U);
    uint64_t s2 = s1 + ci;
    uint8_t c2 = (uint8_t)(s2 < s1);
    return (uint8_t)(c1 | c2);
#endif
}

static inline __attribute__((unused)) float slc_clamp_f32(float x, float lo, float hi) {
    return x < lo ? lo : (x > hi ? hi : x);
}

static inline __attribute__((unused)) double slc_clamp_f64(double x, double lo, double hi) {
    return x < lo ? lo : (x > hi ? hi : x);
}

static inline __attribute__((unused)) void slc_bounds_check(size_t off, size_t width, size_t len) {
    if (SLC_UNLIKELY(off > len || width > len - off)) slc_bounds_fail(off, width, len);
}

static inline __attribute__((unused)) void slc_copy_from(void* dst, size_t dst_len, const void* src, size_t src_len, size_t size) {
    if (SLC_UNLIKELY(dst_len != src_len)) slc_copy_len_fail(dst_len, src_len);
    if (src_len != 0) memmove(dst, src, src_len * size);
}

static inline __attribute__((unused)) void slc_copy_within(void* p, size_t len, size_t from, size_t to, size_t count, size_t size) {
    slc_bounds_check(from, count, len);
    slc_bounds_check(to, count, len);
    if (count != 0) memmove((uint8_t*)p + to * size, (const uint8_t*)p + from * size, count * size);
}

static inline __attribute__((unused)) void slc_split_check(size_t mid, size_t len) {
    slc_bounds_check(0, mid, len);
}

static inline __attribute__((unused)) void slc_swap_at(void* p, size_t len, size_t i, size_t j, size_t size) {
    slc_bounds_check(i, 1, len);
    slc_bounds_check(j, 1, len);
    if (i == j || size == 0) return;
    uint8_t* a = (uint8_t*)p + i * size;
    uint8_t* b = (uint8_t*)p + j * size;
    uint8_t tmp[64];
    size_t rem = size;
    while (rem > 0) {
        size_t chunk = rem < sizeof(tmp) ? rem : sizeof(tmp);
        memcpy(tmp, a, chunk);
        memcpy(a, b, chunk);
        memcpy(b, tmp, chunk);
        a += chunk;
        b += chunk;
        rem -= chunk;
    }
}

static inline __attribute__((unused)) uint16_t slc_read_u16le(const uint8_t* ptr, size_t len, size_t off) {
    slc_bounds_check(off, 2, len);
    uint16_t v = 0;
    memcpy(&v, ptr + off, 2);
#if defined(__BYTE_ORDER__) && __BYTE_ORDER__ == __ORDER_BIG_ENDIAN__
    v = SLC_BSWAP16(v);
#endif
    return v;
}

static inline __attribute__((unused)) uint32_t slc_read_u32le(const uint8_t* ptr, size_t len, size_t off) {
    slc_bounds_check(off, 4, len);
    uint32_t v = 0;
    memcpy(&v, ptr + off, 4);
#if defined(__BYTE_ORDER__) && __BYTE_ORDER__ == __ORDER_BIG_ENDIAN__
    v = SLC_BSWAP32(v);
#endif
    return v;
}

static inline __attribute__((unused)) uint16_t slc_read_u16be(const uint8_t* ptr, size_t len, size_t off) {
    slc_bounds_check(off, 2, len);
    uint16_t v = 0;
    memcpy(&v, ptr + off, 2);
#if defined(__BYTE_ORDER__) && __BYTE_ORDER__ == __ORDER_LITTLE_ENDIAN__
    v = SLC_BSWAP16(v);
#endif
    return v;
}

static inline __attribute__((unused)) uint32_t slc_read_u32be(const uint8_t* ptr, size_t len, size_t off) {
    slc_bounds_check(off, 4, len);
    uint32_t v = 0;
    memcpy(&v, ptr + off, 4);
#if defined(__BYTE_ORDER__) && __BYTE_ORDER__ == __ORDER_LITTLE_ENDIAN__
    v = SLC_BSWAP32(v);
#endif
    return v;
}

static inline __attribute__((unused)) void slc_write_u16le(uint8_t* ptr, size_t len, size_t off, uint16_t v) {
    slc_bounds_check(off, 2, len);
#if defined(__BYTE_ORDER__) && __BYTE_ORDER__ == __ORDER_BIG_ENDIAN__
    v = SLC_BSWAP16(v);
#endif
    memcpy(ptr + off, &v, 2);
}

static inline __attribute__((unused)) void slc_write_u32le(uint8_t* ptr, size_t len, size_t off, uint32_t v) {
    slc_bounds_check(off, 4, len);
#if defined(__BYTE_ORDER__) && __BYTE_ORDER__ == __ORDER_BIG_ENDIAN__
    v = SLC_BSWAP32(v);
#endif
    memcpy(ptr + off, &v, 4);
}

static inline __attribute__((unused)) void slc_write_u16be(uint8_t* ptr, size_t len, size_t off, uint16_t v) {
    slc_bounds_check(off, 2, len);
#if defined(__BYTE_ORDER__) && __BYTE_ORDER__ == __ORDER_LITTLE_ENDIAN__
    v = SLC_BSWAP16(v);
#endif
    memcpy(ptr + off, &v, 2);
}

static inline __attribute__((unused)) void slc_write_u32be(uint8_t* ptr, size_t len, size_t off, uint32_t v) {
    slc_bounds_check(off, 4, len);
#if defined(__BYTE_ORDER__) && __BYTE_ORDER__ == __ORDER_LITTLE_ENDIAN__
    v = SLC_BSWAP32(v);
#endif
    memcpy(ptr + off, &v, 4);
}

static inline __attribute__((unused)) uint64_t slc_hash_u64(uint64_t v) {
    uint64_t h = 14695981039346656037ULL;
    for (int i = 0; i < 8; i++) {
        h ^= (v >> (unsigned)(i * 8)) & 0xFFULL;
        h *= 1099511628211ULL;
    }
    return h;
}

static inline __attribute__((unused)) uint64_t slc_hash_str(slc_str s) {
    uint64_t h = 14695981039346656037ULL;
    for (size_t i = 0; i < s.len; i++) {
        h ^= (uint64_t)s.ptr[i];
        h *= 1099511628211ULL;
    }
    return h;
}

`)
	if e.debug {
		if e.isWasmFreestanding() {
			e.buf.WriteString(`static SLC_UNUSED SLC_COLD void slc_trap(const char* file, int line, const char* msg) {
    slc_wasm_err_loc(file, line);
    slc_wasm_err_cstr("runtime check failed: ");
    slc_wasm_err_cstr(msg);
    slc_wasm_err_cstr("\n");
    __builtin_trap();
}
#undef SLC_UNREACHABLE
#define SLC_UNREACHABLE() slc_trap(__FILE__, __LINE__, "entered unreachable code")
#define SLC_UNREACHABLE_AT(file, line) slc_trap((file), (line), "entered unreachable code")

static SLC_UNUSED SLC_COLD void slc_assert_eq_fail_loc(uint64_t got, uint64_t want, const char* file, int line) {
    slc_wasm_err_loc(file, line);
    slc_wasm_err_cstr("assertion failed: got "); slc_wasm_err_u64(got);
    slc_wasm_err_cstr(" ("); slc_wasm_err_hex(got);
    slc_wasm_err_cstr("), want "); slc_wasm_err_u64(want);
    slc_wasm_err_cstr(" ("); slc_wasm_err_hex(want);
    slc_wasm_err_cstr(")\n");
    __builtin_trap();
}
static SLC_UNUSED SLC_COLD void slc_assert_true_fail_loc(const char* file, int line) {
    slc_wasm_err_loc(file, line); slc_wasm_err_cstr("assertion failed: condition is false\n"); __builtin_trap();
}
static SLC_UNUSED SLC_COLD void slc_debug_assert_eq_fail_loc(uint64_t got, uint64_t want, const char* file, int line) {
    slc_wasm_err_loc(file, line);
    slc_wasm_err_cstr("debug_assert_eq failed: got "); slc_wasm_err_u64(got);
    slc_wasm_err_cstr(" ("); slc_wasm_err_hex(got);
    slc_wasm_err_cstr("), want "); slc_wasm_err_u64(want);
    slc_wasm_err_cstr(" ("); slc_wasm_err_hex(want);
    slc_wasm_err_cstr(")\n");
    __builtin_trap();
}
static SLC_UNUSED SLC_COLD void slc_debug_assert_fail_loc(const char* file, int line) {
    slc_wasm_err_loc(file, line); slc_wasm_err_cstr("debug_assert failed: condition is false\n"); __builtin_trap();
}
static SLC_UNUSED SLC_COLD void slc_index_oob_fail_loc(size_t idx, size_t len, const char* file, int line) {
    slc_wasm_err_loc(file, line); slc_wasm_err_cstr("index out of bounds: ");
    slc_wasm_err_u64((uint64_t)idx); slc_wasm_err_cstr(" >= "); slc_wasm_err_u64((uint64_t)len);
    slc_wasm_err_cstr("\n"); __builtin_trap();
}
static SLC_UNUSED SLC_COLD void slc_slice_range_fail_loc(size_t lo, size_t hi, size_t len, const char* file, int line) {
    slc_wasm_err_loc(file, line); slc_wasm_err_cstr("slice bounds out of range: ");
    slc_wasm_err_u64((uint64_t)lo); slc_wasm_err_cstr(".."); slc_wasm_err_u64((uint64_t)hi);
    slc_wasm_err_cstr(" (len "); slc_wasm_err_u64((uint64_t)len); slc_wasm_err_cstr(")\n"); __builtin_trap();
}
static SLC_UNUSED SLC_COLD void slc_bounds_fail_loc(size_t off, size_t width, size_t len, const char* file, int line) {
    slc_wasm_err_loc(file, line); slc_wasm_err_cstr("bounds check failed: offset ");
    slc_wasm_err_u64((uint64_t)off); slc_wasm_err_cstr(" + "); slc_wasm_err_u64((uint64_t)width);
    slc_wasm_err_cstr(" > len "); slc_wasm_err_u64((uint64_t)len); slc_wasm_err_cstr("\n"); __builtin_trap();
}
static SLC_UNUSED SLC_COLD void slc_nonnull_fail_loc(const char* what, const char* file, int line) {
    slc_wasm_err_loc(file, line); slc_wasm_err_cstr("null pointer error (");
    slc_wasm_err_cstr(what); slc_wasm_err_cstr(")\n"); __builtin_trap();
}
static SLC_UNUSED SLC_COLD void slc_list_oob_fail_loc(size_t i, size_t len, const char* file, int line) {
    slc_wasm_err_loc(file, line); slc_wasm_err_cstr("list index out of bounds: ");
    slc_wasm_err_u64((uint64_t)i); slc_wasm_err_cstr(" >= "); slc_wasm_err_u64((uint64_t)len);
    slc_wasm_err_cstr("\n"); __builtin_trap();
}
static SLC_UNUSED SLC_COLD void slc_str_oob_fail_loc(size_t i, size_t len, const char* file, int line) {
    slc_wasm_err_loc(file, line); slc_wasm_err_cstr("string index out of bounds: ");
    slc_wasm_err_u64((uint64_t)i); slc_wasm_err_cstr(" >= "); slc_wasm_err_u64((uint64_t)len);
    slc_wasm_err_cstr("\n"); __builtin_trap();
}
static SLC_UNUSED SLC_COLD void slc_str_slice_fail_loc(size_t lo, size_t hi, size_t len, const char* file, int line) {
    slc_wasm_err_loc(file, line); slc_wasm_err_cstr("string slice bounds out of range: ");
    slc_wasm_err_u64((uint64_t)lo); slc_wasm_err_cstr(".."); slc_wasm_err_u64((uint64_t)hi);
    slc_wasm_err_cstr(" (len "); slc_wasm_err_u64((uint64_t)len); slc_wasm_err_cstr(")\n"); __builtin_trap();
}
static SLC_UNUSED SLC_COLD void slc_argv_oob_fail_loc(size_t i, size_t argc, const char* file, int line) {
    slc_wasm_err_loc(file, line); slc_wasm_err_cstr("os.argv index out of bounds: ");
    slc_wasm_err_u64((uint64_t)i); slc_wasm_err_cstr(" >= "); slc_wasm_err_u64((uint64_t)argc);
    slc_wasm_err_cstr("\n"); __builtin_trap();
}
`)
		} else {
			e.buf.WriteString(`static inline SLC_UNUSED SLC_NORETURN void slc_trap_exit(void) {
    fflush(stderr);
#if !defined(_WIN32) && !defined(__wasm__)
    _exit(1);
#else
    exit(1);
#endif
}

static SLC_UNUSED SLC_COLD void slc_trap(const char* file, int line, const char* msg) {
    fprintf(stderr, "%s:%d: runtime check failed: %s\n", file, line, msg);
    slc_trap_exit();
}

#undef SLC_UNREACHABLE
#define SLC_UNREACHABLE() slc_trap(__FILE__, __LINE__, "entered unreachable code")
#define SLC_UNREACHABLE_AT(file, line) slc_trap((file), (line), "entered unreachable code")

static SLC_UNUSED SLC_COLD void slc_assert_eq_fail_loc(uint64_t got, uint64_t want, const char* file, int line) {
    fprintf(stderr, "%s:%d: assertion failed: got %llu (0x%llx), want %llu (0x%llx)\n",
            file, line,
            (unsigned long long)got, (unsigned long long)got,
            (unsigned long long)want, (unsigned long long)want);
    slc_trap_exit();
}
static SLC_UNUSED SLC_COLD void slc_assert_true_fail_loc(const char* file, int line) {
    fprintf(stderr, "%s:%d: assertion failed: condition is false\n", file, line);
    slc_trap_exit();
}
static SLC_UNUSED SLC_COLD void slc_debug_assert_eq_fail_loc(uint64_t got, uint64_t want, const char* file, int line) {
    fprintf(stderr, "%s:%d: debug_assert_eq failed: got %llu (0x%llx), want %llu (0x%llx)\n",
            file, line,
            (unsigned long long)got, (unsigned long long)got,
            (unsigned long long)want, (unsigned long long)want);
    slc_trap_exit();
}
static SLC_UNUSED SLC_COLD void slc_debug_assert_fail_loc(const char* file, int line) {
    fprintf(stderr, "%s:%d: debug_assert failed: condition is false\n", file, line);
    slc_trap_exit();
}
static SLC_UNUSED SLC_COLD void slc_index_oob_fail_loc(size_t idx, size_t len, const char* file, int line) {
    fprintf(stderr, "%s:%d: index out of bounds: %zu >= %zu\n", file, line, idx, len);
    slc_trap_exit();
}
static SLC_UNUSED SLC_COLD void slc_slice_range_fail_loc(size_t lo, size_t hi, size_t len, const char* file, int line) {
    fprintf(stderr, "%s:%d: slice bounds out of range: %zu..%zu (len %zu)\n", file, line, lo, hi, len);
    slc_trap_exit();
}
static SLC_UNUSED SLC_COLD void slc_bounds_fail_loc(size_t off, size_t width, size_t len, const char* file, int line) {
    fprintf(stderr, "%s:%d: bounds check failed: offset %zu + %zu > len %zu\n", file, line, off, width, len);
    slc_trap_exit();
}
static SLC_UNUSED SLC_COLD void slc_nonnull_fail_loc(const char* what, const char* file, int line) {
    fprintf(stderr, "%s:%d: null pointer error (%s)\n", file, line, what);
    slc_trap_exit();
}
static SLC_UNUSED SLC_COLD void slc_list_oob_fail_loc(size_t i, size_t len, const char* file, int line) {
    fprintf(stderr, "%s:%d: list index out of bounds: %zu >= %zu\n", file, line, i, len);
    slc_trap_exit();
}
static SLC_UNUSED SLC_COLD void slc_str_oob_fail_loc(size_t i, size_t len, const char* file, int line) {
    fprintf(stderr, "%s:%d: string index out of bounds: %zu >= %zu\n", file, line, i, len);
    slc_trap_exit();
}
static SLC_UNUSED SLC_COLD void slc_str_slice_fail_loc(size_t lo, size_t hi, size_t len, const char* file, int line) {
    fprintf(stderr, "%s:%d: string slice bounds out of range: %zu..%zu (len %zu)\n", file, line, lo, hi, len);
    slc_trap_exit();
}
static SLC_UNUSED SLC_COLD void slc_argv_oob_fail_loc(size_t i, size_t argc, const char* file, int line) {
    fprintf(stderr, "%s:%d: os.argv index out of bounds: %zu >= %zu\n", file, line, i, argc);
    slc_trap_exit();
}
`)
		}
		e.buf.WriteString(`
static inline SLC_UNUSED void slc_assert_eq_loc(uint64_t got, uint64_t want, const char* file, int line) {
    if (SLC_UNLIKELY(got != want)) slc_assert_eq_fail_loc(got, want, file, line);
}
static inline SLC_UNUSED void slc_assert_true_loc(bool cond, const char* file, int line) {
    if (SLC_UNLIKELY(!cond)) slc_assert_true_fail_loc(file, line);
}
static inline SLC_UNUSED void slc_debug_assert_eq_loc(uint64_t got, uint64_t want, const char* file, int line) {
    if (SLC_UNLIKELY(got != want)) slc_debug_assert_eq_fail_loc(got, want, file, line);
}
static inline SLC_UNUSED void slc_debug_assert_loc(bool cond, const char* file, int line) {
    if (SLC_UNLIKELY(!cond)) slc_debug_assert_fail_loc(file, line);
}
static inline SLC_UNUSED void slc_check_index(size_t idx, size_t len, const char* file, int line) {
    if (SLC_UNLIKELY(idx >= len)) slc_index_oob_fail_loc(idx, len, file, line);
}
static inline SLC_UNUSED void slc_check_slice_range(size_t lo, size_t hi, size_t len, const char* file, int line) {
    if (SLC_UNLIKELY(lo > hi || hi > len)) slc_slice_range_fail_loc(lo, hi, len, file, line);
}
static inline SLC_UNUSED void slc_bounds_check_loc(size_t off, size_t width, size_t len, const char* file, int line) {
    if (SLC_UNLIKELY(off > len || width > len - off)) slc_bounds_fail_loc(off, width, len, file, line);
}
static inline SLC_UNUSED const void* slc_check_nonnull_const(const void* p, const char* what, const char* file, int line) {
    if (SLC_UNLIKELY(p == NULL)) slc_nonnull_fail_loc(what, file, line);
    return p;
}
static inline SLC_UNUSED void* slc_check_nonnull_mut(void* p, const char* what, const char* file, int line) {
    if (SLC_UNLIKELY(p == NULL)) slc_nonnull_fail_loc(what, file, line);
    return p;
}
static inline SLC_UNUSED uint64_t slc_checked_udiv(uint64_t a, uint64_t b, const char* file, int line) {
    if (SLC_UNLIKELY(b == 0ULL)) slc_trap(file, line, "integer division by zero");
    return a / b;
}
static inline SLC_UNUSED uint64_t slc_checked_umod(uint64_t a, uint64_t b, const char* file, int line) {
    if (SLC_UNLIKELY(b == 0ULL)) slc_trap(file, line, "integer modulo by zero");
    return a % b;
}
static inline SLC_UNUSED int64_t slc_checked_sdiv(int64_t a, int64_t b, unsigned bits, const char* file, int line) {
    if (SLC_UNLIKELY(b == 0)) slc_trap(file, line, "integer division by zero");
    int64_t min_val = (bits == 0U || bits >= 64U) ? (-9223372036854775807LL - 1LL) : slc_sx(1ULL << (bits - 1U), bits);
    if (SLC_UNLIKELY(a == min_val && b == -1)) slc_trap(file, line, "signed integer division overflow");
    return a / b;
}
static inline SLC_UNUSED int64_t slc_checked_smod(int64_t a, int64_t b, unsigned bits, const char* file, int line) {
    if (SLC_UNLIKELY(b == 0)) slc_trap(file, line, "integer modulo by zero");
    int64_t min_val = (bits == 0U || bits >= 64U) ? (-9223372036854775807LL - 1LL) : slc_sx(1ULL << (bits - 1U), bits);
    if (SLC_UNLIKELY(a == min_val && b == -1)) slc_trap(file, line, "signed integer modulo overflow");
    return a % b;
}

static inline SLC_UNUSED uint16_t slc_read_u16le_loc(const uint8_t* ptr, size_t len, size_t off, const char* file, int line) {
    slc_bounds_check_loc(off, 2, len, file, line);
    uint16_t v = 0;
    memcpy(&v, ptr + off, 2);
#if defined(__BYTE_ORDER__) && __BYTE_ORDER__ == __ORDER_BIG_ENDIAN__
    v = SLC_BSWAP16(v);
#endif
    return v;
}

static inline SLC_UNUSED uint32_t slc_read_u32le_loc(const uint8_t* ptr, size_t len, size_t off, const char* file, int line) {
    slc_bounds_check_loc(off, 4, len, file, line);
    uint32_t v = 0;
    memcpy(&v, ptr + off, 4);
#if defined(__BYTE_ORDER__) && __BYTE_ORDER__ == __ORDER_BIG_ENDIAN__
    v = SLC_BSWAP32(v);
#endif
    return v;
}

static inline SLC_UNUSED uint16_t slc_read_u16be_loc(const uint8_t* ptr, size_t len, size_t off, const char* file, int line) {
    slc_bounds_check_loc(off, 2, len, file, line);
    uint16_t v = 0;
    memcpy(&v, ptr + off, 2);
#if defined(__BYTE_ORDER__) && __BYTE_ORDER__ == __ORDER_LITTLE_ENDIAN__
    v = SLC_BSWAP16(v);
#endif
    return v;
}

static inline SLC_UNUSED uint32_t slc_read_u32be_loc(const uint8_t* ptr, size_t len, size_t off, const char* file, int line) {
    slc_bounds_check_loc(off, 4, len, file, line);
    uint32_t v = 0;
    memcpy(&v, ptr + off, 4);
#if defined(__BYTE_ORDER__) && __BYTE_ORDER__ == __ORDER_LITTLE_ENDIAN__
    v = SLC_BSWAP32(v);
#endif
    return v;
}

static inline SLC_UNUSED void slc_write_u16le_loc(uint8_t* ptr, size_t len, size_t off, uint16_t v, const char* file, int line) {
    slc_bounds_check_loc(off, 2, len, file, line);
#if defined(__BYTE_ORDER__) && __BYTE_ORDER__ == __ORDER_BIG_ENDIAN__
    v = SLC_BSWAP16(v);
#endif
    memcpy(ptr + off, &v, 2);
}

static inline SLC_UNUSED void slc_write_u32le_loc(uint8_t* ptr, size_t len, size_t off, uint32_t v, const char* file, int line) {
    slc_bounds_check_loc(off, 4, len, file, line);
#if defined(__BYTE_ORDER__) && __BYTE_ORDER__ == __ORDER_BIG_ENDIAN__
    v = SLC_BSWAP32(v);
#endif
    memcpy(ptr + off, &v, 4);
}

static inline SLC_UNUSED void slc_write_u16be_loc(uint8_t* ptr, size_t len, size_t off, uint16_t v, const char* file, int line) {
    slc_bounds_check_loc(off, 2, len, file, line);
#if defined(__BYTE_ORDER__) && __BYTE_ORDER__ == __ORDER_LITTLE_ENDIAN__
    v = SLC_BSWAP16(v);
#endif
    memcpy(ptr + off, &v, 2);
}

static inline SLC_UNUSED void slc_write_u32be_loc(uint8_t* ptr, size_t len, size_t off, uint32_t v, const char* file, int line) {
    slc_bounds_check_loc(off, 4, len, file, line);
#if defined(__BYTE_ORDER__) && __BYTE_ORDER__ == __ORDER_LITTLE_ENDIAN__
    v = SLC_BSWAP32(v);
#endif
    memcpy(ptr + off, &v, 4);
}

`)
	}
}

func (e *emitter) emitEndianTypes() {
	type endianSpec struct {
		name   string
		bits   int
		signed bool
		big    bool
	}
	specs := []endianSpec{
		{"u16le", 16, false, false}, {"u16be", 16, false, true},
		{"u32le", 32, false, false}, {"u32be", 32, false, true},
		{"u64le", 64, false, false}, {"u64be", 64, false, true},
		{"i16le", 16, true, false}, {"i16be", 16, true, true},
		{"i32le", 32, true, false}, {"i32be", 32, true, true},
		{"i64le", 64, true, false}, {"i64be", 64, true, true},
	}
	for _, s := range specs {
		ut := fmt.Sprintf("uint%d_t", s.bits)
		nt := ut
		if s.signed {
			nt = fmt.Sprintf("int%d_t", s.bits)
		}
		sn := "slc_" + s.name
		e.writef("typedef struct __attribute__((packed, may_alias)) { %s raw; } %s;\n", ut, sn)
		if s.big {
			e.writef("#if defined(__BYTE_ORDER__) && __BYTE_ORDER__ == __ORDER_LITTLE_ENDIAN__\n")
			e.writef("static inline SLC_UNUSED %s %s_native(%s v) { return (%s)SLC_BSWAP%d(v.raw); }\n", nt, sn, sn, nt, s.bits)
			e.writef("static inline SLC_UNUSED %s %s_from(%s v) { %s r; r.raw = SLC_BSWAP%d((%s)v); return r; }\n", sn, sn, nt, sn, s.bits, ut)
			e.writef("#else\n")
			e.writef("static inline SLC_UNUSED %s %s_native(%s v) { return (%s)v.raw; }\n", nt, sn, sn, nt)
			e.writef("static inline SLC_UNUSED %s %s_from(%s v) { %s r; r.raw = (%s)v; return r; }\n", sn, sn, nt, sn, ut)
			e.writef("#endif\n")
		} else {
			e.writef("#if defined(__BYTE_ORDER__) && __BYTE_ORDER__ == __ORDER_BIG_ENDIAN__\n")
			e.writef("static inline SLC_UNUSED %s %s_native(%s v) { return (%s)SLC_BSWAP%d(v.raw); }\n", nt, sn, sn, nt, s.bits)
			e.writef("static inline SLC_UNUSED %s %s_from(%s v) { %s r; r.raw = SLC_BSWAP%d((%s)v); return r; }\n", sn, sn, nt, sn, s.bits, ut)
			e.writef("#else\n")
			e.writef("static inline SLC_UNUSED %s %s_native(%s v) { return (%s)v.raw; }\n", nt, sn, sn, nt)
			e.writef("static inline SLC_UNUSED %s %s_from(%s v) { %s r; r.raw = (%s)v; return r; }\n", sn, sn, nt, sn, ut)
			e.writef("#endif\n")
		}
	}
	e.buf.WriteByte('\n')
}

func (e *emitter) emitPayloadFreeEnums() {
	wrote := false
	for _, ename := range e.prog.EnumOrder {
		ed := e.prog.Enums[ename]
		if ed == nil || ed.HasPayloads {
			continue
		}
		e.writef("typedef int32_t %s;\n", ed.Name)
		if len(ed.Variants) > 0 {
			e.buf.WriteString("enum {\n")
			for _, v := range ed.Variants {
				e.writef("    %s_%s = %s,\n", ed.Name, v.Name, formatInt64(v.Value))
			}
			e.buf.WriteString("};\n")
		}
		wrote = true
	}
	if wrote {
		e.buf.WriteByte('\n')
	}
}

func (e *emitter) emitBitStructs() {
	for _, bsName := range e.prog.BitStructOrder {
		bs := e.prog.BitStructs[bsName]
		if bs == nil {
			continue
		}
		backing := e.cType(bs.UnderlyingType)
		e.writef("typedef struct { %s raw; } %s;\n", backing, bs.Name)

		normMask := pat.FullMask(bs.Width)
		fixedMask := bs.FixedMask & normMask
		fixedVal := bs.FixedVal & fixedMask

		for _, fname := range bs.Order {
			bf := bs.Fields[fname]
			if bf == nil {
				continue
			}
			ft := e.cType(bf.Type)
			fMask := pat.FullMask(bf.Width)
			if bf.Type.Signed {
				e.writef("static inline __attribute__((unused)) %s %s_get_%s(%s s) {\n", ft, bs.Name, bf.Name, bs.Name)
				e.writef("    return (%s)slc_sx(((uint64_t)s.raw >> %dU) & 0x%XULL, %dU);\n", ft, bf.LSB, fMask, bf.Width)
				e.writef("}\n")
			} else {
				e.writef("static inline __attribute__((unused)) %s %s_get_%s(%s s) {\n", ft, bs.Name, bf.Name, bs.Name)
				e.writef("    return (%s)(((uint64_t)s.raw >> %dU) & 0x%XULL);\n", ft, bf.LSB, fMask)
				e.writef("}\n")
			}
			clearMask := fMask << bf.LSB
			e.writef("static inline __attribute__((unused)) %s %s_set_%s(%s s, %s v) {\n", bs.Name, bs.Name, bf.Name, bs.Name, ft)
			e.writef("    uint64_t raw = (uint64_t)s.raw;\n")
			e.writef("    raw = (raw & ~0x%XULL) | (((uint64_t)v & 0x%XULL) << %dU);\n", clearMask, fMask, bf.LSB)
			if fixedMask != 0 {
				e.writef("    raw = (raw & ~0x%XULL) | 0x%XULL;\n", fixedMask, fixedVal)
			}
			e.writef("    s.raw = (%s)(raw & 0x%XULL);\n", backing, normMask)
			e.writef("    return s;\n")
			e.writef("}\n")
		}
		e.buf.WriteByte('\n')
	}
}

func (e *emitter) emitTypeForwardDecls() {
	wrote := false
	for _, sname := range e.prog.StructOrder {
		e.writef("typedef struct %s %s;\n", sname, sname)
		wrote = true
	}
	for _, ename := range e.prog.EnumOrder {
		ed := e.prog.Enums[ename]
		if ed != nil && ed.HasPayloads {
			e.writef("typedef struct %s %s;\n", ed.Name, ed.Name)
			wrote = true
		}
	}
	sort.Strings(e.tupleOrder)
	for _, k := range e.tupleOrder {
		tk := e.usedTuples[k]
		e.writef("typedef struct %s %s;\n", tk.mangle, tk.mangle)
		wrote = true
	}
	sort.Strings(e.unionOrder)
	for _, k := range e.unionOrder {
		uk := e.usedUnions[k]
		if _, isNiche := uk.typ.IsNicheOwnNone(); isNiche {
			continue
		}
		e.writef("typedef struct %s %s;\n", uk.mangle, uk.mangle)
		wrote = true
	}
	sort.Strings(e.listOrder)
	for _, k := range e.listOrder {
		lk := e.usedLists[k]
		e.writef("typedef struct %s %s;\n", lk.mangle, lk.mangle)
		wrote = true
	}
	sort.Strings(e.mapOrder)
	for _, k := range e.mapOrder {
		mk := e.usedMaps[k]
		e.writef("typedef struct %s %s;\n", mk.mangle, mk.mangle)
		wrote = true
	}
	for _, k := range e.unionOrder {
		uk := e.usedUnions[k]
		if ownT, isNiche := uk.typ.IsNicheOwnNone(); isNiche {
			e.writef("typedef %s;\n", e.cDecl(ownT, uk.mangle))
			wrote = true
		}
	}
	if wrote {
		e.buf.WriteByte('\n')
	}
}

func (e *emitter) emitVecTypes() {
	sort.Strings(e.vecOrder)
	// Loop 1: emit all vector typedefs first so helpers can reference mask/bits vectors.
	for _, key := range e.vecOrder {
		vk := e.usedVecs[key]
		vt := vk.typ
		et := e.cType(vt.Elem)
		vn := "slc_vec_" + vk.mangle
		if e.portable {
			e.writef("#if defined(__clang__)\n")
			e.writef("typedef %s %s __attribute__((ext_vector_type(%d)));\n", et, vn, vt.Len)
			e.writef("#else\n")
			e.writef("typedef %s %s __attribute__((vector_size(%d * sizeof(%s))));\n", et, vn, vt.Len, et)
			e.writef("#endif\n")
		} else {
			e.writef("typedef %s %s __attribute__((ext_vector_type(%d)));\n", et, vn, vt.Len)
		}
	}
	// Loop 2: emit base helpers (splat/load/store).
	for _, key := range e.vecOrder {
		vk := e.usedVecs[key]
		vt := vk.typ
		et := e.cType(vt.Elem)
		vn := "slc_vec_" + vk.mangle
		e.writef("static inline SLC_UNUSED %s %s_splat(%s v) {\n", vn, vn, et)
		e.writef("    %s r;\n", vn)
		e.writef("    for (size_t i = 0; i < %d; i++) r[i] = v;\n", vt.Len)
		e.writef("    return r;\n")
		e.writef("}\n")
		e.writef("static inline SLC_UNUSED %s %s_load(const %s* ptr) {\n", vn, vn, et)
		e.writef("    %s v;\n", vn)
		e.writef("    memcpy(&v, ptr, sizeof(v));\n")
		e.writef("    return v;\n")
		e.writef("}\n")
		e.writef("static inline __attribute__((unused)) void %s_store(%s v, %s* ptr) {\n", vn, vn, et)
		e.writef("    memcpy(ptr, &v, sizeof(v));\n")
		e.writef("}\n")
	}

	// Loop 3: emit on-demand B1 SIMD helpers in deterministic sorted order.
	opKeys := make([]string, 0, len(e.usedVecOps))
	for k := range e.usedVecOps {
		opKeys = append(opKeys, k)
	}
	sort.Strings(opKeys)
	for _, ok := range opKeys {
		vk := e.usedVecOps[ok]
		vt := vk.typ
		et := e.cType(vt.Elem)
		vn := "slc_vec_" + vk.mangle
		mt := hir.VecMaskType(vt)
		bt := hir.VecBitsType(vt)
		mn := "slc_vec_" + typeMangle(mt.Elem) + fmt.Sprintf("_%d", mt.Len)
		bn := "slc_vec_" + typeMangle(bt.Elem) + fmt.Sprintf("_%d", bt.Len)
		kind := ok[:strings.IndexByte(ok, ':')]
		switch kind {
		case "new":
			var params, vals []string
			for i := uint64(0); i < vt.Len; i++ {
				params = append(params, fmt.Sprintf("%s e%d", et, i))
				vals = append(vals, fmt.Sprintf("e%d", i))
			}
			e.writef("static inline SLC_UNUSED %s %s_new(%s) {\n", vn, vn, strings.Join(params, ", "))
			e.writef("    %s arr[%d] = { %s };\n", et, vt.Len, strings.Join(vals, ", "))
			e.writef("    %s out; memcpy(&out, arr, sizeof(out)); return out;\n", vn)
			e.writef("}\n")
		case "cmp":
			for _, op := range []struct{ name, sym string }{
				{"eq", "=="}, {"ne", "!="}, {"lt", "<"}, {"le", "<="}, {"gt", ">"}, {"ge", ">="},
			} {
				e.writef("static inline SLC_UNUSED %s %s_cmp_%s(%s a, %s b) {\n", mn, vn, op.name, vn, vn)
				e.writef("    %s out; __typeof__(a %s b) raw = (a %s b); memcpy(&out, &raw, sizeof(out)); return out;\n", mn, op.sym, op.sym)
				e.writef("}\n")
			}
		case "select":
			e.writef("static inline SLC_UNUSED %s %s_select(%s mask, %s a, %s b) {\n", vn, vn, bn, vn, vn)
			e.writef("    %s au, bu, ru; memcpy(&au, &a, sizeof(au)); memcpy(&bu, &b, sizeof(bu));\n", bn)
			e.writef("    ru = (au & mask) | (bu & ~mask);\n")
			e.writef("    %s out; memcpy(&out, &ru, sizeof(out)); return out;\n", vn)
			e.writef("}\n")
		case "minmax":
			e.writef("static inline SLC_UNUSED %s %s_min(%s a, %s b) {\n", vn, vn, vn, vn)
			e.writef("    %s m; __typeof__(a < b) raw = (a < b); memcpy(&m, &raw, sizeof(m));\n", bn)
			e.writef("    %s au, bu, ru; memcpy(&au, &a, sizeof(au)); memcpy(&bu, &b, sizeof(bu));\n", bn)
			e.writef("    ru = (au & m) | (bu & ~m);\n")
			e.writef("    %s out; memcpy(&out, &ru, sizeof(out)); return out;\n", vn)
			e.writef("}\n")
			e.writef("static inline SLC_UNUSED %s %s_max(%s a, %s b) {\n", vn, vn, vn, vn)
			e.writef("    %s m; __typeof__(a > b) raw = (a > b); memcpy(&m, &raw, sizeof(m));\n", bn)
			e.writef("    %s au, bu, ru; memcpy(&au, &a, sizeof(au)); memcpy(&bu, &b, sizeof(bu));\n", bn)
			e.writef("    ru = (au & m) | (bu & ~m);\n")
			e.writef("    %s out; memcpy(&out, &ru, sizeof(out)); return out;\n", vn)
			e.writef("}\n")
		case "abs":
			if vt.Elem.Kind == hir.TypeFloat {
				maskLit := "0x7FFFFFFFU"
				if vt.Elem.Width == 64 {
					maskLit = "0x7FFFFFFFFFFFFFFFULL"
				}
				e.writef("static inline SLC_UNUSED %s %s_abs(%s a) {\n", vn, vn, vn)
				e.writef("    %s au; memcpy(&au, &a, sizeof(au));\n", bn)
				e.writef("    %s mask = %s_splat((%s)%s);\n", bn, bn, e.cType(bt.Elem), maskLit)
				e.writef("    au = au & mask;\n")
				e.writef("    %s out; memcpy(&out, &au, sizeof(out)); return out;\n", vn)
				e.writef("}\n")
			} else {
				e.writef("static inline SLC_UNUSED %s %s_abs(%s a) {\n", vn, vn, vn)
				e.writef("    %s z = %s_splat((%s)0);\n", vn, vn, et)
				e.writef("    %s m; __typeof__(a < z) raw = (a < z); memcpy(&m, &raw, sizeof(m));\n", bn)
				e.writef("    %s au, ru; memcpy(&au, &a, sizeof(au));\n", bn)
				e.writef("    ru = (au ^ m) - m;\n")
				e.writef("    %s out; memcpy(&out, &ru, sizeof(out)); return out;\n", vn)
				e.writef("}\n")
			}
		case "mask":
			e.writef("static inline SLC_UNUSED bool %s_any(%s a) {\n", vn, vn)
			e.writef("    %s l[%d]; memcpy(l, &a, sizeof(l));\n", et, vt.Len)
			e.writef("    for (size_t i = 0; i < %d; i++) { if (l[i] != 0) return true; }\n", vt.Len)
			e.writef("    return false;\n}\n")
			e.writef("static inline SLC_UNUSED bool %s_all(%s a) {\n", vn, vn)
			e.writef("    %s l[%d]; memcpy(l, &a, sizeof(l));\n", et, vt.Len)
			e.writef("    for (size_t i = 0; i < %d; i++) { if (l[i] == 0) return false; }\n", vt.Len)
			e.writef("    return true;\n}\n")
			signShift := vt.Elem.Width - 1
			e.writef("static inline SLC_UNUSED uint32_t %s_bitmask(%s a) {\n", vn, vn)
			e.writef("    %s l[%d]; memcpy(l, &a, sizeof(l));\n", e.cType(bt.Elem), vt.Len)
			e.writef("    uint32_t m = 0U;\n")
			e.writef("    for (size_t i = 0; i < %d; i++) { m |= (uint32_t)((l[i] >> %dU) & 1U) << i; }\n", vt.Len, signShift)
			e.writef("    return m;\n}\n")
		case "pack_u16":
			e.writef("static inline SLC_UNUSED slc_vec_u16_8 %s_pack_u16_sat(%s lo, %s hi) {\n", vn, vn, vn)
			e.writef("    %s a[4], b[4]; uint16_t out_a[8]; memcpy(a, &lo, sizeof(a)); memcpy(b, &hi, sizeof(b));\n", et)
			if vt.Elem.Signed {
				e.writef("    for (size_t i = 0; i < 4; i++) { int32_t x = a[i]; out_a[i] = x < 0 ? 0U : (x > 65535 ? 65535U : (uint16_t)x); }\n")
				e.writef("    for (size_t i = 0; i < 4; i++) { int32_t x = b[i]; out_a[i + 4] = x < 0 ? 0U : (x > 65535 ? 65535U : (uint16_t)x); }\n")
			} else {
				e.writef("    for (size_t i = 0; i < 4; i++) { uint32_t x = a[i]; out_a[i] = x > 65535U ? 65535U : (uint16_t)x; }\n")
				e.writef("    for (size_t i = 0; i < 4; i++) { uint32_t x = b[i]; out_a[i + 4] = x > 65535U ? 65535U : (uint16_t)x; }\n")
			}
			e.writef("    slc_vec_u16_8 out; memcpy(&out, out_a, sizeof(out)); return out;\n}\n")
		case "pack_i16":
			e.writef("static inline SLC_UNUSED slc_vec_i16_8 %s_pack_i16_sat(%s lo, %s hi) {\n", vn, vn, vn)
			e.writef("    int32_t a[4], b[4]; int16_t out_a[8]; memcpy(a, &lo, sizeof(a)); memcpy(b, &hi, sizeof(b));\n")
			e.writef("    for (size_t i = 0; i < 4; i++) { int32_t x = a[i]; out_a[i] = x < -32768 ? (int16_t)-32768 : (x > 32767 ? (int16_t)32767 : (int16_t)x); }\n")
			e.writef("    for (size_t i = 0; i < 4; i++) { int32_t x = b[i]; out_a[i + 4] = x < -32768 ? (int16_t)-32768 : (x > 32767 ? (int16_t)32767 : (int16_t)x); }\n")
			e.writef("    slc_vec_i16_8 out; memcpy(&out, out_a, sizeof(out)); return out;\n}\n")
		case "pack_u8":
			e.writef("static inline SLC_UNUSED slc_vec_u8_16 %s_pack_u8_sat(%s lo, %s hi) {\n", vn, vn, vn)
			e.writef("    %s a[8], b[8]; uint8_t out_a[16]; memcpy(a, &lo, sizeof(a)); memcpy(b, &hi, sizeof(b));\n", et)
			if vt.Elem.Signed {
				e.writef("    for (size_t i = 0; i < 8; i++) { int16_t x = a[i]; out_a[i] = x < 0 ? 0U : (x > 255 ? 255U : (uint8_t)x); }\n")
				e.writef("    for (size_t i = 0; i < 8; i++) { int16_t x = b[i]; out_a[i + 8] = x < 0 ? 0U : (x > 255 ? 255U : (uint8_t)x); }\n")
			} else {
				e.writef("    for (size_t i = 0; i < 8; i++) { uint16_t x = a[i]; out_a[i] = x > 255U ? 255U : (uint8_t)x; }\n")
				e.writef("    for (size_t i = 0; i < 8; i++) { uint16_t x = b[i]; out_a[i + 8] = x > 255U ? 255U : (uint8_t)x; }\n")
			}
			e.writef("    slc_vec_u8_16 out; memcpy(&out, out_a, sizeof(out)); return out;\n}\n")
		case "pack_i8":
			e.writef("static inline SLC_UNUSED slc_vec_i8_16 %s_pack_i8_sat(%s lo, %s hi) {\n", vn, vn, vn)
			e.writef("    int16_t a[8], b[8]; int8_t out_a[16]; memcpy(a, &lo, sizeof(a)); memcpy(b, &hi, sizeof(b));\n")
			e.writef("    for (size_t i = 0; i < 8; i++) { int16_t x = a[i]; out_a[i] = x < -128 ? (int8_t)-128 : (x > 127 ? (int8_t)127 : (int8_t)x); }\n")
			e.writef("    for (size_t i = 0; i < 8; i++) { int16_t x = b[i]; out_a[i + 8] = x < -128 ? (int8_t)-128 : (x > 127 ? (int8_t)127 : (int8_t)x); }\n")
			e.writef("    slc_vec_i8_16 out; memcpy(&out, out_a, sizeof(out)); return out;\n}\n")
		case "widen":
			var dstElem *hir.Type
			switch vt.String() {
			case "u8x16":
				dstElem = hir.IntType(16, false)
			case "i8x16":
				dstElem = hir.IntType(16, true)
			case "u16x8":
				dstElem = hir.IntType(32, false)
			case "i16x8":
				dstElem = hir.IntType(32, true)
			case "u32x4":
				dstElem = hir.IntType(64, false)
			case "i32x4":
				dstElem = hir.IntType(64, true)
			case "f32x4":
				dstElem = hir.FloatType(64)
			}
			half := vt.Len / 2
			dn := "slc_vec_" + typeMangle(dstElem) + fmt.Sprintf("_%d", half)
			det := e.cType(dstElem)
			e.writef("static inline SLC_UNUSED %s %s_widen_lo(%s v) {\n", dn, vn, vn)
			e.writef("    %s a[%d]; %s o[%d]; memcpy(a, &v, sizeof(a));\n", et, vt.Len, det, half)
			e.writef("    for (size_t i = 0; i < %d; i++) o[i] = (%s)a[i];\n", half, det)
			e.writef("    %s out; memcpy(&out, o, sizeof(out)); return out;\n}\n", dn)
			e.writef("static inline SLC_UNUSED %s %s_widen_hi(%s v) {\n", dn, vn, vn)
			e.writef("    %s a[%d]; %s o[%d]; memcpy(a, &v, sizeof(a));\n", et, vt.Len, det, half)
			e.writef("    for (size_t i = 0; i < %d; i++) o[i] = (%s)a[i + %d];\n", half, det, half)
			e.writef("    %s out; memcpy(&out, o, sizeof(out)); return out;\n}\n", dn)
		}
	}

	sort.Strings(e.swizzleOrder)
	for _, key := range e.swizzleOrder {
		vk := e.usedSwizzle[key]
		vt := vk.typ
		et := e.cType(vt.Elem)
		vn := "slc_vec_" + vk.mangle
		e.writef("static inline __attribute__((unused)) %s %s_swizzle_dyn(%s lut, %s idx) {\n", vn, vn, vn, vn)
		if vt.Len == 16 && vt.Elem.Kind == hir.TypeInt && !vt.Elem.Signed && vt.Elem.Width == 8 {
			e.buf.WriteString("#if defined(__SSSE3__)\n")
			e.writef("    __m128i lv, iv, rv;\n")
			e.writef("    memcpy(&lv, &lut, sizeof(lv));\n")
			e.writef("    memcpy(&iv, &idx, sizeof(iv));\n")
			e.writef("    rv = _mm_shuffle_epi8(lv, iv);\n")
			e.writef("    %s out;\n", vn)
			e.writef("    memcpy(&out, &rv, sizeof(out));\n")
			e.writef("    return out;\n")
			e.buf.WriteString("#else\n")
			e.writef("    uint8_t lb[16], ib[16], ob[16];\n")
			e.writef("    memcpy(lb, &lut, 16);\n")
			e.writef("    memcpy(ib, &idx, 16);\n")
			e.writef("    for (size_t i = 0; i < 16; i++) {\n")
			e.writef("        ob[i] = (ib[i] & 0x80U) ? 0U : lb[ib[i] & 0x0FU];\n")
			e.writef("    }\n")
			e.writef("    %s out;\n", vn)
			e.writef("    memcpy(&out, ob, 16);\n")
			e.writef("    return out;\n")
			e.buf.WriteString("#endif\n")
		} else {
			e.writef("    %s lb[%d], ib[%d], ob[%d];\n", et, vt.Len, vt.Len, vt.Len)
			e.writef("    memcpy(lb, &lut, sizeof(lb));\n")
			e.writef("    memcpy(ib, &idx, sizeof(ib));\n")
			e.writef("    for (size_t i = 0; i < %d; i++) {\n", vt.Len)
			if vt.Elem.Signed {
				e.writef("        ob[i] = (ib[i] < 0 || (uint64_t)ib[i] >= %dULL) ? (%s)0 : lb[(size_t)ib[i]];\n", vt.Len, et)
			} else {
				e.writef("        ob[i] = ((uint64_t)ib[i] >= %dULL) ? (%s)0 : lb[(size_t)ib[i]];\n", vt.Len, et)
			}
			e.writef("    }\n")
			e.writef("    %s out;\n", vn)
			e.writef("    memcpy(&out, ob, sizeof(out));\n")
			e.writef("    return out;\n")
		}
		e.writef("}\n")
	}
	if len(e.vecOrder) > 0 || len(e.swizzleOrder) > 0 {
		e.buf.WriteByte('\n')
	}
}

func (e *emitter) emitSliceTypes() {
	sort.Strings(e.sliceOrder)
	for _, key := range e.sliceOrder {
		sk := e.usedSlices[key]
		st := sk.typ
		prefix := "const "
		if st.Mutable {
			prefix = ""
		}
		e.writef("typedef struct { %s; size_t len; } %s;\n", e.cDeclarator(st.Elem, "*ptr", prefix), sk.mangle)
	}
	if len(e.sliceOrder) > 0 {
		e.buf.WriteByte('\n')
	}
}

// emitValueTypeDefs topologically emits all structs, tagged enums, tuples, and options
// so every by-value field has a complete C type definition before use.
func (e *emitter) emitValueTypeDefs() error {
	const (
		unvisited = 0
		visiting  = 1
		visited   = 2
	)
	state := make(map[string]int)
	var ordered []string

	var visit func(key string) error
	var visitType func(t *hir.Type) error

	visitType = func(t *hir.Type) error {
		if t == nil {
			return nil
		}
		switch t.Kind {
		case hir.TypeStruct:
			return visit("s:" + t.Name)
		case hir.TypeEnum:
			if ed := e.prog.Enums[t.Name]; ed != nil && ed.HasPayloads {
				return visit("e:" + t.Name)
			}
		case hir.TypeTuple:
			return visit("t:" + tupleTypeName(t))
		case hir.TypeUnion:
			return visit("u:" + unionTypeName(t))
		case hir.TypeArray:
			return visitType(t.Elem)
		}
		return nil
	}

	visit = func(key string) error {
		switch state[key] {
		case visited:
			return nil
		case visiting:
			return fmt.Errorf("codegen: cyclic value dependency involving %q", key)
		}
		state[key] = visiting
		switch {
		case strings.HasPrefix(key, "s:"):
			sd := e.prog.Structs[key[2:]]
			if sd != nil {
				for _, fname := range sd.Order {
					if err := visitType(sd.Fields[fname].Type); err != nil {
						return err
					}
				}
			}
		case strings.HasPrefix(key, "e:"):
			ed := e.prog.Enums[key[2:]]
			if ed != nil && ed.HasPayloads {
				for _, v := range ed.Variants {
					for _, pt := range v.Payloads {
						if err := visitType(pt); err != nil {
							return err
						}
					}
				}
			}
		case strings.HasPrefix(key, "t:"):
			if tk, ok := e.usedTuples[key[2:]]; ok {
				for _, el := range tk.typ.Elems {
					if err := visitType(el); err != nil {
						return err
					}
				}
			}
		case strings.HasPrefix(key, "u:"):
			if uk, exists := e.usedUnions[key[2:]]; exists {
				for _, m := range uk.typ.Members {
					if m.Kind == hir.TypeNone {
						continue
					}
					if err := visitType(m); err != nil {
						return err
					}
				}
			}
		}
		state[key] = visited
		ordered = append(ordered, key)
		return nil
	}

	for _, name := range e.prog.StructOrder {
		if err := visit("s:" + name); err != nil {
			return err
		}
	}
	for _, name := range e.prog.EnumOrder {
		if ed := e.prog.Enums[name]; ed != nil && ed.HasPayloads {
			if err := visit("e:" + name); err != nil {
				return err
			}
		}
	}
	for _, m := range e.tupleOrder {
		if err := visit("t:" + m); err != nil {
			return err
		}
	}
	for _, m := range e.unionOrder {
		if err := visit("u:" + m); err != nil {
			return err
		}
	}

	for _, key := range ordered {
		switch {
		case strings.HasPrefix(key, "s:"):
			sd := e.prog.Structs[key[2:]]
			if sd == nil {
				continue
			}
			e.writef("struct %s {\n", sd.Name)
			if len(sd.Order) == 0 {
				e.buf.WriteString("    uint8_t _empty;\n")
			} else {
				for i, fname := range sd.Order {
					fd := sd.Fields[fname]
					if i == 0 && sd.GpuLayout == "uniform" {
						if e.portable {
							e.writef("    _Alignas(16) %s;\n", e.cDecl(fd.Type, cIdent(fd.Name)))
						} else {
							e.writef("    alignas(16) %s;\n", e.cDecl(fd.Type, cIdent(fd.Name)))
						}
					} else {
						e.writef("    %s;\n", e.cDecl(fd.Type, cIdent(fd.Name)))
					}
				}
			}
			e.buf.WriteString("};\n\n")

		case strings.HasPrefix(key, "e:"):
			ed := e.prog.Enums[key[2:]]
			if ed == nil || !ed.HasPayloads {
				continue
			}
			e.writef("struct %s {\n", ed.Name)
			e.buf.WriteString("    int32_t tag;\n")
			hasAnyPayload := false
			for _, v := range ed.Variants {
				if len(v.Payloads) > 0 {
					hasAnyPayload = true
					break
				}
			}
			if hasAnyPayload {
				e.buf.WriteString("    union {\n")
				for _, v := range ed.Variants {
					if len(v.Payloads) == 0 {
						continue
					}
					e.buf.WriteString("        struct {\n")
					for pi, pt := range v.Payloads {
						e.writef("            %s;\n", e.cDecl(pt, fmt.Sprintf("_%d", pi)))
					}
					e.writef("        } v%d;\n", v.Tag)
				}
				e.buf.WriteString("    } data;\n")
			}
			e.buf.WriteString("};\n\n")

		case strings.HasPrefix(key, "t:"):
			tk, ok := e.usedTuples[key[2:]]
			if !ok {
				continue
			}
			e.writef("struct %s {\n", tk.mangle)
			if len(tk.typ.Elems) == 0 {
				e.buf.WriteString("    uint8_t _empty;\n")
			} else {
				for i, el := range tk.typ.Elems {
					e.writef("    %s;\n", e.cDecl(el, fmt.Sprintf("_%d", i)))
				}
			}
			e.buf.WriteString("};\n\n")

		case strings.HasPrefix(key, "u:"):
			uk, exists := e.usedUnions[key[2:]]
			if !exists {
				continue
			}
			if _, isNiche := uk.typ.IsNicheOwnNone(); isNiche {
				continue
			}
			e.writef("struct %s {\n", uk.mangle)
			hasPayload := false
			for _, m := range uk.typ.Members {
				if m.Kind != hir.TypeNone {
					hasPayload = true
					break
				}
			}
			if hasPayload {
				e.buf.WriteString("    union {\n")
				for i, m := range uk.typ.Members {
					if m.Kind == hir.TypeNone {
						continue
					}
					e.writef("        %s;\n", e.cDecl(m, fmt.Sprintf("_%d", i)))
				}
				e.buf.WriteString("    } u;\n")
			}
			e.buf.WriteString("    uint8_t tag;\n")
			e.buf.WriteString("};\n\n")
		}
	}
	return nil
}

func (e *emitter) emitListAndMapStructs() {
	for _, k := range e.listOrder {
		lk := e.usedLists[k]
		e.writef("struct %s { %s; size_t len; size_t cap; };\n", lk.mangle, e.cDeclarator(lk.typ.Elem, "*ptr", ""))
	}
	for _, k := range e.mapOrder {
		mk := e.usedMaps[k]
		e.writef("struct %s { uint8_t* states; %s; %s; size_t len; size_t cap; size_t tomb; };\n",
			mk.mangle,
			e.cDeclarator(mk.typ.Key, "*keys", ""),
			e.cDeclarator(mk.typ.Val, "*vals", ""))
	}
	if len(e.listOrder) > 0 || len(e.mapOrder) > 0 {
		e.buf.WriteByte('\n')
	}
}

func (e *emitter) emitDropAndTakeForwardDecls() {
	sort.Strings(e.dropOrder)
	for _, k := range e.dropOrder {
		dk := e.usedDrops[k]
		if dk.typ.Kind == hir.TypeString {
			continue // emitted in string runtime
		}
		e.writef("static inline __attribute__((unused)) void slc_drop_%s(%s);\n", dk.mangle, e.cDeclarator(dk.typ, "*p", ""))
		if dk.typ.Kind != hir.TypeArray {
			e.writef("static inline __attribute__((unused)) %s;\n", e.cDecl(dk.typ, fmt.Sprintf("slc_take_%s(%s)", dk.mangle, e.cDeclarator(dk.typ, "*p", ""))))
		}
		if dk.typ.Kind == hir.TypeOwn {
			e.writef("static inline __attribute__((unused)) %s;\n", e.cDecl(dk.typ, fmt.Sprintf("slc_own_new_%s(%s)", dk.mangle, e.valDecl(dk.typ.Elem, "v"))))
		}
	}
	if len(e.dropOrder) > 0 {
		e.buf.WriteByte('\n')
	}
}

func (e *emitter) emitStringRuntime() {
	e.buf.WriteString(`static inline __attribute__((unused)) void slc_drop_String(slc_string* p) {
    if (p != NULL && p->ptr != NULL) {
        free(p->ptr);
    }
    if (p != NULL) {
        p->ptr = NULL;
        p->len = 0;
        p->cap = 0;
    }
}

static inline __attribute__((unused)) slc_string slc_take_String(slc_string* p) {
    slc_string v = *p;
    p->ptr = NULL;
    p->len = 0;
    p->cap = 0;
    return v;
}

static inline __attribute__((unused)) slc_str slc_string_as_str(const slc_string* s) {
    return (slc_str){ .ptr = s->ptr, .len = s->len };
}

static inline __attribute__((unused)) slc_string slc_string_new(void) {
    return (slc_string){ .ptr = NULL, .len = 0, .cap = 0 };
}

static inline SLC_UNUSED void slc_string_clear(slc_string* s) {
    s->len = 0;
    if (s->ptr != NULL) {
        s->ptr[0] = 0;
    }
}

static inline __attribute__((unused)) void slc_string_reserve(slc_string* s, size_t extra) {
    if (s->len + extra + 1 <= s->cap && s->ptr != NULL) {
        return;
    }
    size_t new_cap = s->cap == 0 ? 16 : s->cap;
    size_t need = s->len + extra + 1;
    while (new_cap < need) {
        new_cap *= 2;
    }
    uint8_t* np = (uint8_t*)realloc(s->ptr, new_cap);
    if (SLC_UNLIKELY(!np)) slc_oom_fail();
    s->ptr = np;
    s->cap = new_cap;
    s->ptr[s->len] = 0;
}

static inline __attribute__((unused)) slc_string slc_string_from_ptr(const uint8_t* ptr, size_t len) {
    if (len == 0) {
        return slc_string_new();
    }
    uint8_t* buf = (uint8_t*)malloc(len + 1);
    if (SLC_UNLIKELY(!buf)) slc_oom_fail();
    memcpy(buf, ptr, len);
    buf[len] = 0;
    return (slc_string){ .ptr = buf, .len = len, .cap = len + 1 };
}

static inline __attribute__((unused)) slc_string slc_string_from_str(slc_str s) {
    return slc_string_from_ptr(s.ptr, s.len);
}

static inline __attribute__((unused)) slc_string slc_string_from_slice_str(slc_str s, size_t lo, size_t hi) {
    if (SLC_UNLIKELY(lo > hi || hi > s.len)) slc_str_slice_fail(lo, hi, s.len);
    return slc_string_from_ptr(s.ptr + lo, hi - lo);
}

static inline __attribute__((unused)) void slc_string_push_byte(slc_string* s, uint8_t b) {
    slc_string_reserve(s, 1);
    s->ptr[s->len++] = b;
    s->ptr[s->len] = 0;
}

static inline __attribute__((unused)) void slc_string_push_str(slc_string* s, slc_str o) {
    if (o.len == 0) {
        return;
    }
    bool alias = (s->ptr != NULL && o.ptr >= s->ptr && o.ptr < s->ptr + s->len);
    size_t off = alias ? (size_t)(o.ptr - s->ptr) : 0;
    slc_string_reserve(s, o.len);
    const uint8_t* src = alias ? (s->ptr + off) : o.ptr;
    memmove(s->ptr + s->len, src, o.len);
    s->len += o.len;
    s->ptr[s->len] = 0;
}

static inline __attribute__((unused)) void slc_string_push_u64(slc_string* s, uint64_t n) {
    char tmp[32];
#ifdef SLC_WASM_FREESTANDING
    size_t k = slc_fmt_u64(tmp, n);
    if (k > 0) slc_string_push_str(s, (slc_str){ .ptr = (const uint8_t*)tmp, .len = k });
#else
    int k = snprintf(tmp, sizeof(tmp), "%llu", (unsigned long long)n);
    if (k > 0) {
        slc_string_push_str(s, (slc_str){ .ptr = (const uint8_t*)tmp, .len = (size_t)k });
    }
#endif
}

static inline __attribute__((unused)) void slc_string_push_i64(slc_string* s, int64_t n) {
    char tmp[32];
#ifdef SLC_WASM_FREESTANDING
    size_t k = slc_fmt_i64(tmp, n);
    if (k > 0) slc_string_push_str(s, (slc_str){ .ptr = (const uint8_t*)tmp, .len = k });
#else
    int k = snprintf(tmp, sizeof(tmp), "%lld", (long long)n);
    if (k > 0) {
        slc_string_push_str(s, (slc_str){ .ptr = (const uint8_t*)tmp, .len = (size_t)k });
    }
#endif
}

static inline __attribute__((unused)) void slc_string_push_hex(slc_string* s, uint64_t n) {
    char tmp[32];
#ifdef SLC_WASM_FREESTANDING
    size_t k = slc_fmt_hex(tmp, n);
    if (k > 0) slc_string_push_str(s, (slc_str){ .ptr = (const uint8_t*)tmp, .len = k });
#else
    int k = snprintf(tmp, sizeof(tmp), "0x%llx", (unsigned long long)n);
    if (k > 0) {
        slc_string_push_str(s, (slc_str){ .ptr = (const uint8_t*)tmp, .len = (size_t)k });
    }
#endif
}

static inline __attribute__((unused)) void slc_string_push_padded(slc_string* s, const uint8_t* ptr, size_t len, size_t width, uint8_t pad, bool left_align) {
    if (len >= width) {
        if (len > 0) slc_string_push_str(s, (slc_str){ .ptr = ptr, .len = len });
        return;
    }
    size_t rem = width - len;
    slc_string_reserve(s, width);
    if (left_align) {
        if (len > 0) { memcpy(s->ptr + s->len, ptr, len); s->len += len; }
        memset(s->ptr + s->len, (int)pad, rem);
        s->len += rem;
    } else {
        memset(s->ptr + s->len, (int)pad, rem);
        s->len += rem;
        if (len > 0) { memcpy(s->ptr + s->len, ptr, len); s->len += len; }
    }
    s->ptr[s->len] = 0;
}

static inline __attribute__((unused)) void slc_string_push_fmt_str(slc_string* s, slc_str v, size_t width, bool left_align) {
    slc_string_push_padded(s, v.ptr, v.len, width, (uint8_t)' ', left_align);
}

static inline __attribute__((unused)) void slc_string_push_fmt_u64(slc_string* s, uint64_t n, uint32_t base, bool upper, size_t width, uint8_t pad, bool left_align) {
    const char* digits = upper ? "0123456789ABCDEF" : "0123456789abcdef";
    uint8_t tmp[64];
    size_t k = 0;
    if (n == 0) {
        tmp[k++] = (uint8_t)'0';
    } else {
        while (n > 0) {
            tmp[k++] = (uint8_t)digits[n % base];
            n /= base;
        }
        for (size_t i = 0; i < k / 2; i++) {
            uint8_t t = tmp[i];
            tmp[i] = tmp[k - 1 - i];
            tmp[k - 1 - i] = t;
        }
    }
    slc_string_push_padded(s, tmp, k, width, pad, left_align);
}

static inline __attribute__((unused)) void slc_string_push_fmt_i64(slc_string* s, int64_t n, size_t width, uint8_t pad, bool left_align) {
    uint8_t tmp[32];
    bool neg = n < 0;
    uint64_t mag = neg ? ((uint64_t)(-(n + 1)) + 1ULL) : (uint64_t)n;
    size_t k = 0;
    if (mag == 0) {
        tmp[k++] = (uint8_t)'0';
    } else {
        while (mag > 0) {
            tmp[k++] = (uint8_t)('0' + (mag % 10ULL));
            mag /= 10ULL;
        }
        for (size_t i = 0; i < k / 2; i++) {
            uint8_t t = tmp[i];
            tmp[i] = tmp[k - 1 - i];
            tmp[k - 1 - i] = t;
        }
    }
    if (neg && pad == (uint8_t)'0' && !left_align) {
        slc_string_push_byte(s, (uint8_t)'-');
        size_t rem_w = width > 0 ? width - 1 : 0;
        slc_string_push_padded(s, tmp, k, rem_w, (uint8_t)'0', false);
        return;
    }
    if (neg) {
        uint8_t full[33];
        full[0] = (uint8_t)'-';
        memcpy(full + 1, tmp, k);
        slc_string_push_padded(s, full, k + 1, width, pad, left_align);
        return;
    }
    slc_string_push_padded(s, tmp, k, width, pad, left_align);
}

static inline __attribute__((unused)) void slc_string_push_fmt_f64(slc_string* s, double v, int prec, size_t width, uint8_t pad, bool left_align) {
    char tmp[128];
    size_t k = 0;
#ifdef SLC_WASM_FREESTANDING
    int p = prec < 0 ? 6 : (prec > 12 ? 12 : prec);
    bool neg = v < 0.0;
    double av = neg ? -v : v;
    if (neg) tmp[k++] = '-';
    uint64_t ip = (uint64_t)av;
    double frac = av - (double)ip;
    k += slc_fmt_u64(tmp + k, ip);
    if (p > 0) {
        tmp[k++] = '.';
        for (int i = 0; i < p; i++) {
            frac *= 10.0;
            int d = (int)frac;
            if (d < 0) d = 0;
            if (d > 9) d = 9;
            tmp[k++] = (char)('0' + d);
            frac -= (double)d;
        }
    }
#else
    int n = (prec < 0) ? snprintf(tmp, sizeof(tmp), "%g", v) : snprintf(tmp, sizeof(tmp), "%.*f", prec, v);
    if (n > 0) k = (size_t)n < sizeof(tmp) ? (size_t)n : sizeof(tmp) - 1;
#endif
    if (k > 0 && tmp[0] == '-' && pad == (uint8_t)'0' && !left_align) {
        slc_string_push_byte(s, (uint8_t)'-');
        size_t rem_w = width > 0 ? width - 1 : 0;
        slc_string_push_padded(s, (const uint8_t*)(tmp + 1), k - 1, rem_w, (uint8_t)'0', false);
        return;
    }
    slc_string_push_padded(s, (const uint8_t*)tmp, k, width, pad, left_align);
}

static inline __attribute__((unused)) size_t slc_str_len(slc_str s) {
    return s.len;
}

static inline __attribute__((unused)) bool slc_str_is_empty(slc_str s) {
    return s.len == 0;
}

static inline __attribute__((unused)) uint8_t slc_str_byte_at(slc_str s, size_t i) {
    if (SLC_UNLIKELY(i >= s.len)) slc_str_oob_fail(i, s.len);
    return s.ptr[i];
}

static inline __attribute__((unused)) slc_slice_u8 slc_str_as_bytes(slc_str s) {
    return (slc_slice_u8){ .ptr = s.ptr, .len = s.len };
}

static inline __attribute__((unused)) const uint8_t* slc_string_cstr(const slc_string* s) {
    return s->ptr != NULL ? s->ptr : (const uint8_t*)"";
}

static inline __attribute__((unused)) bool slc_str_eq(slc_str a, slc_str b) {
    return a.len == b.len && (a.len == 0 || memcmp(a.ptr, b.ptr, a.len) == 0);
}

static inline __attribute__((unused)) char* slc_cstr_dup(slc_str s) {
    char* buf = (char*)malloc(s.len + 1);
    if (SLC_UNLIKELY(!buf)) slc_oom_fail();
    if (s.len > 0) {
        memcpy(buf, s.ptr, s.len);
    }
    buf[s.len] = '\0';
    return buf;
}

`)
	if e.debug {
		e.buf.WriteString(`static inline SLC_UNUSED slc_string slc_string_from_slice_str_loc(slc_str s, size_t lo, size_t hi, const char* file, int line) {
    if (SLC_UNLIKELY(lo > hi || hi > s.len)) slc_str_slice_fail_loc(lo, hi, s.len, file, line);
    return slc_string_from_ptr(s.ptr + lo, hi - lo);
}

static inline SLC_UNUSED uint8_t slc_str_byte_at_loc(slc_str s, size_t i, const char* file, int line) {
    if (SLC_UNLIKELY(i >= s.len)) slc_str_oob_fail_loc(i, s.len, file, line);
    return s.ptr[i];
}

`)
	}
}

func (e *emitter) emitDropAndTakeDefs() {
	for _, k := range e.dropOrder {
		dk := e.usedDrops[k]
		t := dk.typ
		if t.Kind == hir.TypeString {
			continue
		}
		e.writef("static inline __attribute__((unused)) void slc_drop_%s(%s) {\n", dk.mangle, e.cDeclarator(t, "*p", ""))
		e.writef("    if (p == NULL) return;\n")
		switch t.Kind {
		case hir.TypeOwn:
			e.writef("    if (*p != NULL) {\n")
			if e.prog.NeedsDrop(t.Elem) {
				e.writef("        %s(*p);\n", e.dropFuncName(t.Elem))
			}
			e.writef("        free((void*)(*p));\n")
			e.writef("        *p = NULL;\n")
			e.writef("    }\n")

		case hir.TypeList:
			if e.prog.NeedsDrop(t.Elem) {
				e.writef("    for (size_t i = 0; i < p->len; i++) {\n")
				e.writef("        %s(&p->ptr[i]);\n", e.dropFuncName(t.Elem))
				e.writef("    }\n")
			}
			e.writef("    if (p->ptr != NULL) free(p->ptr);\n")
			e.writef("    memset(p, 0, sizeof(*p));\n")

		case hir.TypeMap:
			needDropK := e.prog.NeedsDrop(t.Key)
			needDropV := e.prog.NeedsDrop(t.Val)
			if needDropK || needDropV {
				e.writef("    for (size_t i = 0; i < p->cap; i++) {\n")
				e.writef("        if (p->states[i] == 1) {\n")
				if needDropK {
					e.writef("            %s(&p->keys[i]);\n", e.dropFuncName(t.Key))
				}
				if needDropV {
					e.writef("            %s(&p->vals[i]);\n", e.dropFuncName(t.Val))
				}
				e.writef("        }\n")
				e.writef("    }\n")
			}
			e.writef("    if (p->states != NULL) free(p->states);\n")
			e.writef("    if (p->keys != NULL) free(p->keys);\n")
			e.writef("    if (p->vals != NULL) free(p->vals);\n")
			e.writef("    memset(p, 0, sizeof(*p));\n")

		case hir.TypeUnion:
			if ownT, isNiche := t.IsNicheOwnNone(); isNiche {
				e.writef("    if (*p != NULL) {\n")
				e.writef("        %s(p);\n", e.dropFuncName(ownT))
				e.writef("    }\n")
				e.writef("    *p = NULL;\n")
				break
			}
			anyDrop := false
			for _, m := range t.Members {
				if m.Kind != hir.TypeNone && e.prog.NeedsDrop(m) {
					anyDrop = true
					break
				}
			}
			if anyDrop {
				e.writef("    switch (p->tag) {\n")
				for i, m := range t.Members {
					if m.Kind == hir.TypeNone || !e.prog.NeedsDrop(m) {
						continue
					}
					e.writef("    case %dU:\n", hir.UnionMemberTag(t, i))
					e.writef("        %s(&p->u._%d);\n", e.dropFuncName(m), i)
					e.writef("        break;\n")
				}
				e.writef("    default: break;\n")
				e.writef("    }\n")
			}
			e.writef("    memset(p, 0, sizeof(*p));\n")

		case hir.TypeArray:
			if e.prog.NeedsDrop(t.Elem) {
				e.writef("    for (size_t i = 0; i < %dULL; i++) {\n", t.Len)
				e.writef("        %s(&(*p)[i]);\n", e.dropFuncName(t.Elem))
				e.writef("    }\n")
			}
			e.writef("    memset(p, 0, sizeof(*p));\n")

		case hir.TypeTuple:
			for i, el := range t.Elems {
				if e.prog.NeedsDrop(el) {
					e.writef("    %s(&p->_%d);\n", e.dropFuncName(el), i)
				}
			}
			e.writef("    memset(p, 0, sizeof(*p));\n")

		case hir.TypeStruct:
			if sd := e.prog.Structs[t.Name]; sd != nil {
				if sd.DropFunc != "" {
					e.writef("    %s((void*)p);\n", sd.DropFunc)
				}
				for _, fname := range sd.Order {
					ft := sd.Fields[fname].Type
					if e.prog.NeedsDrop(ft) {
						e.writef("    %s(&p->%s);\n", e.dropFuncName(ft), cIdent(fname))
					}
				}
			}
			e.writef("    memset(p, 0, sizeof(*p));\n")

		case hir.TypeEnum:
			if ed := e.prog.Enums[t.Name]; ed != nil && ed.HasPayloads {
				e.writef("    switch (p->tag) {\n")
				for _, v := range ed.Variants {
					anyDrop := false
					for _, pt := range v.Payloads {
						if e.prog.NeedsDrop(pt) {
							anyDrop = true
							break
						}
					}
					if !anyDrop {
						continue
					}
					e.writef("    case %d:\n", v.Tag)
					for pi, pt := range v.Payloads {
						if e.prog.NeedsDrop(pt) {
							e.writef("        %s(&p->data.v%d._%d);\n", e.dropFuncName(pt), v.Tag, pi)
						}
					}
					e.writef("        break;\n")
				}
				e.writef("    default: break;\n")
				e.writef("    }\n")
			}
			e.writef("    memset(p, 0, sizeof(*p));\n")
		}
		e.writef("}\n")

		if t.Kind != hir.TypeArray {
			e.writef("static inline __attribute__((unused)) %s {\n", e.cDecl(t, fmt.Sprintf("slc_take_%s(%s)", dk.mangle, e.cDeclarator(t, "*p", ""))))
			e.writef("    %s = *p;\n", e.cDecl(t, "v"))
			e.writef("    memset(p, 0, sizeof(*p));\n")
			e.writef("    return v;\n")
			e.writef("}\n")
		}
		if t.Kind == hir.TypeOwn {
			e.writef("static inline __attribute__((unused)) %s {\n", e.cDecl(t, fmt.Sprintf("slc_own_new_%s(%s)", dk.mangle, e.valDecl(t.Elem, "v"))))
			e.writef("    %s = (%s)malloc(sizeof(%s));\n", e.cDecl(t, "p"), e.cType(t), e.cType(t.Elem))
			e.writef("    if (p == NULL) { abort(); }\n")
			if t.Elem.Kind == hir.TypeArray {
				e.writef("    memcpy(p, &v, sizeof(v));\n")
			} else {
				e.writef("    *p = v;\n")
			}
			e.writef("    return p;\n")
			e.writef("}\n")
		}
		e.buf.WriteByte('\n')
	}
}

func (e *emitter) emitUnionTakeHelpers() {
	// Per-member take helpers for drop-bearing unions (emitted after all slc_take_<m>).
	for _, k := range e.unionOrder {
		uk := e.usedUnions[k]
		if ownT, isNiche := uk.typ.IsNicheOwnNone(); isNiche {
			e.writef("static inline SLC_UNUSED %s %s_take_0(%s* p) {\n", e.cType(ownT), uk.mangle, uk.mangle)
			e.writef("    %s v = *p;\n", e.cType(ownT))
			e.writef("    *p = NULL;\n")
			e.writef("    return v;\n")
			e.writef("}\n\n")
			continue
		}
		for i, m := range uk.typ.Members {
			if m.Kind == hir.TypeNone || !e.prog.NeedsDrop(m) || m.Kind == hir.TypeArray {
				continue
			}
			e.writef("static inline SLC_UNUSED %s %s_take_%d(%s* p) {\n", e.cType(m), uk.mangle, i, uk.mangle)
			e.writef("    %s v = %s(&p->u._%d);\n", e.cType(m), e.takeFuncName(m), i)
			e.writef("    p->tag = 0U;\n")
			e.writef("    return v;\n")
			e.writef("}\n\n")
		}
	}
}

func (e *emitter) emitWrapOptionVal(elem, optType *hir.Type, valExpr string) string {
	if elem.Kind == hir.TypeNone {
		return "((uint8_t)0U)"
	}
	if _, isNiche := optType.IsNicheOwnNone(); isNiche {
		return valExpr
	}
	optName := unionTypeName(optType)
	if elem.Kind == hir.TypeUnion && elem.UnionHasNone() {
		return valExpr
	}
	if elem.Kind == hir.TypeUnion {
		var b strings.Builder
		fmt.Fprintf(&b, "({ %s _ov = (%s); %s _or = { .tag = 0U }; switch (_ov.tag) {", e.cType(elem), valExpr, optName)
		for i, m := range elem.Members {
			dstIdx := optType.UnionIndex(m)
			dstTag := hir.UnionMemberTag(optType, dstIdx)
			srcTag := hir.UnionMemberTag(elem, i)
			fmt.Fprintf(&b, " case %dU: _or.u._%d = _ov.u._%d; _or.tag = %dU; break;", srcTag, dstIdx, i, dstTag)
		}
		fmt.Fprintf(&b, " default: break; } _or; })")
		return b.String()
	}
	idx := optType.UnionIndex(elem)
	tag := hir.UnionMemberTag(optType, idx)
	if elem.Kind == hir.TypeArray {
		return fmt.Sprintf("({ %s _or = { .tag = %dU }; memcpy(&_or.u._%d, &(%s), sizeof(_or.u._%d)); _or; })", optName, tag, idx, valExpr, idx)
	}
	return fmt.Sprintf("(%s){ .u = { ._%d = %s }, .tag = %dU }", optName, idx, valExpr, tag)
}

func (e *emitter) emitOptionNoneVal(elem, optType *hir.Type) string {
	if elem.Kind == hir.TypeNone {
		return "((uint8_t)0U)"
	}
	if _, isNiche := optType.IsNicheOwnNone(); isNiche {
		return fmt.Sprintf("((%s)NULL)", unionTypeName(optType))
	}
	return fmt.Sprintf("(%s){ .tag = 0U }", unionTypeName(optType))
}

func (e *emitter) emitListAndMapHelpers() {
	for _, k := range e.listOrder {
		lk := e.usedLists[k]
		ln := lk.mangle
		elem := lk.typ.Elem
		// The storage is `T (*)[N]` for an array, and the helpers copy it as a struct.
		et := e.valType(elem)
		anyPtr, slots := "", "l->ptr"
		if elem.Kind == hir.TypeArray {
			anyPtr, slots = "(void*)", "(("+et+"*)l->ptr)"
		}
		optType := hir.OptionType(elem)
		optName := e.cType(optType)
		sliceName := sliceTypeName(hir.SliceType(elem, false))
		elemDrop := e.prog.NeedsDrop(elem)

		e.writef("static inline __attribute__((unused)) %s %s_new(void) {\n", ln, ln)
		e.writef("    return (%s){ .ptr = NULL, .len = 0, .cap = 0 };\n", ln)
		e.writef("}\n")

		e.writef("static inline __attribute__((unused)) %s %s_with_cap(size_t cap) {\n", ln, ln)
		e.writef("    if (cap == 0) return %s_new();\n", ln)
		e.writef("    %s* ptr = (%s*)calloc(cap, sizeof(%s));\n", et, et, et)
		e.writef("    if (SLC_UNLIKELY(!ptr)) slc_oom_fail();\n")
		e.writef("    return (%s){ .ptr = %sptr, .len = 0, .cap = cap };\n", ln, anyPtr)
		e.writef("}\n")

		e.writef("static inline __attribute__((unused)) void %s_push(%s* l, %s val) {\n", ln, ln, et)
		e.writef("    if (l->len == l->cap) {\n")
		e.writef("        size_t new_cap = l->cap == 0 ? 8 : l->cap * 2;\n")
		e.writef("        %s* np = (%s*)realloc(l->ptr, new_cap * sizeof(%s));\n", et, et, et)
		e.writef("        if (SLC_UNLIKELY(!np)) slc_oom_fail();\n")
		e.writef("        l->ptr = %snp;\n", anyPtr)
		e.writef("        l->cap = new_cap;\n")
		e.writef("    }\n")
		e.writef("    %s[l->len++] = val;\n", slots)
		e.writef("}\n")

		e.writef("static inline __attribute__((unused)) %s %s_pop(%s* l) {\n", optName, ln, ln)
		e.writef("    if (l->len == 0) return %s;\n", e.emitOptionNoneVal(elem, optType))
		e.writef("    l->len--;\n")
		e.writef("    %s v = %s[l->len];\n", et, slots)
		e.writef("    memset(&l->ptr[l->len], 0, sizeof(%s));\n", et)
		e.writef("    return %s;\n", e.emitWrapOptionVal(elem, optType, "v"))
		e.writef("}\n")

		e.writef("static inline __attribute__((unused)) size_t %s_len(const %s* l) { return l->len; }\n", ln, ln)
		e.writef("static inline __attribute__((unused)) bool %s_is_empty(const %s* l) { return l->len == 0; }\n", ln, ln)

		e.writef("static inline __attribute__((unused)) void %s_clear(%s* l) {\n", ln, ln)
		if elemDrop {
			e.writef("    for (size_t i = 0; i < l->len; i++) {\n")
			e.writef("        %s(&l->ptr[i]);\n", e.dropFuncName(elem))
			e.writef("    }\n")
		}
		e.writef("    l->len = 0;\n")
		e.writef("}\n")

		e.writef("static inline __attribute__((unused)) %s %s_as_slice(const %s* l) {\n", sliceName, ln, ln)
		e.writef("    return (%s){ .ptr = l->ptr, .len = l->len };\n", sliceName)
		e.writef("}\n")

		e.writef("static inline __attribute__((unused)) %s {\n", e.cDeclarator(elem, fmt.Sprintf("*%s_at_const(const %s* l, size_t i)", ln, ln), "const "))
		e.writef("    if (SLC_UNLIKELY(i >= l->len)) slc_list_oob_fail(i, l->len);\n")
		e.writef("    return &l->ptr[i];\n")
		e.writef("}\n")

		e.writef("static inline __attribute__((unused)) %s {\n", e.cDeclarator(elem, fmt.Sprintf("*%s_at_mut(%s* l, size_t i)", ln, ln), ""))
		e.writef("    if (SLC_UNLIKELY(i >= l->len)) slc_list_oob_fail(i, l->len);\n")
		e.writef("    return &l->ptr[i];\n")
		e.writef("}\n\n")
		if e.debug {
			e.writef("static inline SLC_UNUSED %s {\n", e.cDeclarator(elem, fmt.Sprintf("*%s_at_const_loc(const %s* l, size_t i, const char* file, int line)", ln, ln), "const "))
			e.writef("    if (SLC_UNLIKELY(i >= l->len)) slc_list_oob_fail_loc(i, l->len, file, line);\n")
			e.writef("    return &l->ptr[i];\n")
			e.writef("}\n")
			e.writef("static inline SLC_UNUSED %s {\n", e.cDeclarator(elem, fmt.Sprintf("*%s_at_mut_loc(%s* l, size_t i, const char* file, int line)", ln, ln), ""))
			e.writef("    if (SLC_UNLIKELY(i >= l->len)) slc_list_oob_fail_loc(i, l->len, file, line);\n")
			e.writef("    return &l->ptr[i];\n")
			e.writef("}\n\n")
		}
	}

	for _, k := range e.mapOrder {
		mk := e.usedMaps[k]
		mn := mk.mangle
		kt := mk.typ.Key
		vt := mk.typ.Val
		ck := e.cType(kt)
		cv := e.valType(vt)
		anyPtr := ""
		vals := func(m, i string) string { return m + "[" + i + "]" }
		if vt.Kind == hir.TypeArray {
			anyPtr = "(void*)"
			vals = func(m, i string) string { return "((" + cv + "*)" + m + ")[" + i + "]" }
		}
		optValType := hir.OptionType(vt)
		optVal := e.cType(optValType)
		isStrKey := kt.Kind == hir.TypeString || kt.Kind == hir.TypeStr
		lookupCType := ck
		if kt.Kind == hir.TypeString {
			lookupCType = "slc_str"
		}
		dropK := e.prog.NeedsDrop(kt)
		dropV := e.prog.NeedsDrop(vt)

		hashExpr := func(arg string) string {
			if kt.Kind == hir.TypeString {
				return fmt.Sprintf("slc_hash_str(%s)", arg)
			}
			if kt.Kind == hir.TypeStr {
				return fmt.Sprintf("slc_hash_str(%s)", arg)
			}
			if kt.Kind == hir.TypeInt && kt.Width < e.containerBits(kt) {
				return fmt.Sprintf("slc_hash_u64((uint64_t)(%s) & 0x%XULL)", arg, pat.FullMask(kt.Width))
			}
			return fmt.Sprintf("slc_hash_u64((uint64_t)(%s))", arg)
		}
		keyAsLookup := func(slot string) string {
			if kt.Kind == hir.TypeString {
				return fmt.Sprintf("slc_string_as_str(&%s)", slot)
			}
			return slot
		}
		keyEq := func(a, b string) string {
			if isStrKey {
				return fmt.Sprintf("slc_str_eq(%s, %s)", a, b)
			}
			return fmt.Sprintf("(%s == %s)", a, b)
		}

		e.writef("static inline __attribute__((unused)) %s %s_new(void) {\n", mn, mn)
		e.writef("    return (%s){ .states = NULL, .keys = NULL, .vals = NULL, .len = 0, .cap = 0, .tomb = 0 };\n", mn)
		e.writef("}\n")

		e.writef("static inline __attribute__((unused)) void %s_rehash(%s* m, size_t new_cap) {\n", mn, mn)
		e.writef("    uint8_t* ns = (uint8_t*)calloc(new_cap, 1);\n")
		e.writef("    %s* nk = (%s*)calloc(new_cap, sizeof(%s));\n", ck, ck, ck)
		e.writef("    %s* nv = (%s*)calloc(new_cap, sizeof(%s));\n", cv, cv, cv)
		e.writef("    if (SLC_UNLIKELY(!ns || !nk || !nv)) slc_oom_fail();\n")
		e.writef("    for (size_t i = 0; i < m->cap; i++) {\n")
		e.writef("        if (m->states[i] == 1) {\n")
		e.writef("            size_t idx = (size_t)(%s & (uint64_t)(new_cap - 1));\n", hashExpr(keyAsLookup("m->keys[i]")))
		e.writef("            while (ns[idx] == 1) idx = (idx + 1) & (new_cap - 1);\n")
		e.writef("            ns[idx] = 1;\n")
		e.writef("            nk[idx] = m->keys[i];\n")
		e.writef("            nv[idx] = %s;\n", vals("m->vals", "i"))
		e.writef("        }\n")
		e.writef("    }\n")
		e.writef("    free(m->states); free(m->keys); free(m->vals);\n")
		e.writef("    m->states = ns; m->keys = nk; m->vals = %snv;\n", anyPtr)
		e.writef("    m->cap = new_cap; m->tomb = 0;\n")
		e.writef("}\n")

		e.writef("static inline __attribute__((unused)) void %s_set(%s* m, %s key, %s val) {\n", mn, mn, ck, cv)
		e.writef("    if (m->cap == 0 || (m->len + m->tomb + 1) * 10 >= m->cap * 7) {\n")
		e.writef("        size_t nc = m->cap == 0 ? 16 : ((m->len + 1) * 2 >= m->cap ? m->cap * 2 : m->cap);\n")
		e.writef("        %s_rehash(m, nc);\n", mn)
		e.writef("    }\n")
		e.writef("    size_t idx = (size_t)(%s & (uint64_t)(m->cap - 1));\n", hashExpr(keyAsLookup("key")))
		e.writef("    size_t first_tomb = m->cap;\n")
		e.writef("    for (;;) {\n")
		e.writef("        uint8_t st = m->states[idx];\n")
		e.writef("        if (st == 0) {\n")
		e.writef("            size_t dst = (first_tomb != m->cap) ? first_tomb : idx;\n")
		e.writef("            if (dst == first_tomb) m->tomb--;\n")
		e.writef("            m->states[dst] = 1;\n")
		e.writef("            m->keys[dst] = key;\n")
		e.writef("            %s = val;\n", vals("m->vals", "dst"))
		e.writef("            m->len++;\n")
		e.writef("            return;\n")
		e.writef("        }\n")
		e.writef("        if (st == 1 && %s) {\n", keyEq(keyAsLookup("m->keys[idx]"), keyAsLookup("key")))
		if dropK {
			e.writef("            %s(&key);\n", e.dropFuncName(kt))
		}
		if dropV {
			e.writef("            %s(&m->vals[idx]);\n", e.dropFuncName(vt))
		}
		e.writef("            %s = val;\n", vals("m->vals", "idx"))
		e.writef("            return;\n")
		e.writef("        }\n")
		e.writef("        if (st == 2 && first_tomb == m->cap) first_tomb = idx;\n")
		e.writef("        idx = (idx + 1) & (m->cap - 1);\n")
		e.writef("    }\n")
		e.writef("}\n")

		e.writef("static inline __attribute__((unused)) %s %s_get(const %s* m, %s key) {\n", optVal, mn, mn, lookupCType)
		e.writef("    if (m->cap == 0) return %s;\n", e.emitOptionNoneVal(vt, optValType))
		e.writef("    size_t idx = (size_t)(%s & (uint64_t)(m->cap - 1));\n", hashExpr("key"))
		e.writef("    for (;;) {\n")
		e.writef("        uint8_t st = m->states[idx];\n")
		e.writef("        if (st == 0) return %s;\n", e.emitOptionNoneVal(vt, optValType))
		e.writef("        if (st == 1 && %s) return %s;\n", keyEq(keyAsLookup("m->keys[idx]"), "key"), e.emitWrapOptionVal(vt, optValType, "m->vals[idx]"))
		e.writef("        idx = (idx + 1) & (m->cap - 1);\n")
		e.writef("    }\n")
		e.writef("}\n")

		e.writef("static inline __attribute__((unused)) bool %s_has(const %s* m, %s key) {\n", mn, mn, lookupCType)
		e.writef("    if (m->cap == 0) return false;\n")
		e.writef("    size_t idx = (size_t)(%s & (uint64_t)(m->cap - 1));\n", hashExpr("key"))
		e.writef("    for (;;) {\n")
		e.writef("        uint8_t st = m->states[idx];\n")
		e.writef("        if (st == 0) return false;\n")
		e.writef("        if (st == 1 && %s) return true;\n", keyEq(keyAsLookup("m->keys[idx]"), "key"))
		e.writef("        idx = (idx + 1) & (m->cap - 1);\n")
		e.writef("    }\n")
		e.writef("}\n")

		e.writef("static inline __attribute__((unused)) %s %s_remove(%s* m, %s key) {\n", optVal, mn, mn, lookupCType)
		e.writef("    if (m->cap == 0) return %s;\n", e.emitOptionNoneVal(vt, optValType))
		e.writef("    size_t idx = (size_t)(%s & (uint64_t)(m->cap - 1));\n", hashExpr("key"))
		e.writef("    for (;;) {\n")
		e.writef("        uint8_t st = m->states[idx];\n")
		e.writef("        if (st == 0) return %s;\n", e.emitOptionNoneVal(vt, optValType))
		e.writef("        if (st == 1 && %s) {\n", keyEq(keyAsLookup("m->keys[idx]"), "key"))
		e.writef("            %s v = %s;\n", cv, vals("m->vals", "idx"))
		e.writef("            memset(&m->vals[idx], 0, sizeof(%s));\n", cv)
		if dropK {
			e.writef("            %s(&m->keys[idx]);\n", e.dropFuncName(kt))
		}
		e.writef("            m->states[idx] = 2;\n")
		e.writef("            m->len--;\n")
		e.writef("            m->tomb++;\n")
		e.writef("            return %s;\n", e.emitWrapOptionVal(vt, optValType, "v"))
		e.writef("        }\n")
		e.writef("        idx = (idx + 1) & (m->cap - 1);\n")
		e.writef("    }\n")
		e.writef("}\n")

		e.writef("static inline __attribute__((unused)) size_t %s_len(const %s* m) { return m->len; }\n", mn, mn)

		e.writef("static inline __attribute__((unused)) void %s_clear(%s* m) {\n", mn, mn)
		if dropK || dropV {
			e.writef("    for (size_t i = 0; i < m->cap; i++) {\n")
			e.writef("        if (m->states[i] == 1) {\n")
			if dropK {
				e.writef("            %s(&m->keys[i]);\n", e.dropFuncName(kt))
			}
			if dropV {
				e.writef("            %s(&m->vals[i]);\n", e.dropFuncName(vt))
			}
			e.writef("        }\n")
			e.writef("    }\n")
		}
		e.writef("    if (m->states != NULL) memset(m->states, 0, m->cap);\n")
		e.writef("    m->len = 0;\n")
		e.writef("    m->tomb = 0;\n")
		e.writef("}\n\n")
	}
}

func (e *emitter) emitOsRuntime() {
	if e.isWasmFreestanding() {
		e.buf.WriteString(`static inline SLC_UNUSED size_t slc_os_argc(void) { return 0; }
static inline SLC_UNUSED slc_string slc_os_argv(size_t i) { slc_argv_oob_fail(i, 0); }
#ifdef SLC_DEBUG
static inline SLC_UNUSED slc_string slc_os_argv_loc(size_t i, const char* file, int line) { slc_argv_oob_fail_loc(i, 0, file, line); }
#endif
static inline SLC_UNUSED bool slc_os_write_file(slc_str path, slc_str content) { (void)path; (void)content; return false; }
static inline SLC_UNUSED int32_t slc_os_exec(slc_str cmd) { (void)cmd; return -1; }
static inline SLC_UNUSED void slc_os_print(slc_str s) { if (s.len > 0) slc_wasm_write_stdout(s.ptr, s.len); }
static inline SLC_UNUSED void slc_os_println(slc_str s) { slc_os_print(s); const uint8_t nl = '\n'; slc_wasm_write_stdout(&nl, 1); }
static inline SLC_UNUSED void slc_os_eprint(slc_str s) { if (s.len > 0) slc_wasm_write_stderr(s.ptr, s.len); }
static inline SLC_UNUSED void slc_os_eprintln(slc_str s) { slc_os_eprint(s); const uint8_t nl = '\n'; slc_wasm_write_stderr(&nl, 1); }
static inline SLC_UNUSED SLC_NORETURN void slc_os_exit(int32_t code) { slc_wasm_exit(code); __builtin_trap(); }
static inline SLC_UNUSED uint64_t slc_os_pid(void) { return 0ULL; }
static inline SLC_UNUSED bool slc_os_is_dir(slc_str path) { (void)path; return false; }
static inline SLC_UNUSED bool slc_os_remove_file(slc_str path) { (void)path; return false; }
static inline SLC_UNUSED bool slc_os_mkdir_all(slc_str path) { (void)path; return false; }

`)
		if e.usedOsListDir {
			optListStr := unionTypeName(hir.OptionType(hir.ListType(hir.StringType())))
			e.writef("static inline SLC_UNUSED %s slc_os_list_dir(slc_str path) { (void)path; return (%s){ .tag = 0U }; }\n\n", optListStr, optListStr)
		}
		if e.usedOsRead {
			optStr := unionTypeName(hir.OptionType(hir.StringType()))
			e.writef("static inline SLC_UNUSED %s slc_os_read_file(slc_str path) { (void)path; return (%s){ .tag = 0U }; }\n\n", optStr, optStr)
		}
		if e.usedOsExecArg {
			listStr := listTypeName(hir.ListType(hir.StringType()))
			e.writef("static inline SLC_UNUSED int32_t slc_os_exec_args(const %s* args) { (void)args; return -1; }\n\n", listStr)
		}
		return
	}
	e.buf.WriteString(`static inline __attribute__((unused)) size_t slc_os_argc(void) {
    return slc_g_argc > 0 ? (size_t)slc_g_argc : 0;
}

static inline __attribute__((unused)) slc_string slc_os_argv(size_t i) {
    if (SLC_UNLIKELY(slc_g_argv == NULL || i >= slc_os_argc())) slc_argv_oob_fail(i, slc_os_argc());
    return slc_string_from_ptr((const uint8_t*)slc_g_argv[i], strlen(slc_g_argv[i]));
}

#ifdef SLC_DEBUG
static inline SLC_UNUSED slc_string slc_os_argv_loc(size_t i, const char* file, int line) {
    if (SLC_UNLIKELY(slc_g_argv == NULL || i >= slc_os_argc())) slc_argv_oob_fail_loc(i, slc_os_argc(), file, line);
    return slc_string_from_ptr((const uint8_t*)slc_g_argv[i], strlen(slc_g_argv[i]));
}
#endif

static inline __attribute__((unused)) bool slc_os_write_file(slc_str path, slc_str content) {
    char* cp = slc_cstr_dup(path);
    FILE* f = fopen(cp, "wb");
    free(cp);
    if (!f) return false;
    bool ok = (content.len == 0) || (fwrite(content.ptr, 1, content.len, f) == content.len);
    if (fclose(f) != 0) ok = false;
    return ok;
}

static inline __attribute__((unused)) int32_t slc_os_exec(slc_str cmd) {
#if (defined(__APPLE__) && TARGET_OS_IPHONE) || defined(__wasm__)
    // the iOS SDK marks system() as unavailable; wasm has no shell
    (void)cmd;
    return -1;
#else
    char* cc = slc_cstr_dup(cmd);
    int rc = system(cc);
    free(cc);
    if (rc == -1) return -1;
#if !defined(_WIN32)
    if (WIFEXITED(rc)) return (int32_t)WEXITSTATUS(rc);
    if (WIFSIGNALED(rc)) return (int32_t)(128 + WTERMSIG(rc));
    return -1;
#else
    return (int32_t)rc;
#endif
#endif
}

static inline __attribute__((unused)) void slc_os_print(slc_str s) {
    if (s.len > 0) fwrite(s.ptr, 1, s.len, stdout);
}

static inline __attribute__((unused)) void slc_os_println(slc_str s) {
    slc_os_print(s);
    fputc('\n', stdout);
}

static inline __attribute__((unused)) void slc_os_eprint(slc_str s) {
    if (s.len > 0) fwrite(s.ptr, 1, s.len, stderr);
}

static inline __attribute__((unused)) void slc_os_eprintln(slc_str s) {
    slc_os_eprint(s);
    fputc('\n', stderr);
}

static inline SLC_UNUSED SLC_NORETURN void slc_os_exit(int32_t code) {
    exit((int)code);
}

static inline SLC_UNUSED uint64_t slc_os_pid(void) {
#if !defined(_WIN32) && !defined(__wasm__)
    return (uint64_t)getpid();
#else
    return 0ULL;
#endif
}

static inline SLC_UNUSED bool slc_os_is_dir(slc_str path) {
#if !defined(_WIN32) && !defined(__wasm__)
    char* cp = slc_cstr_dup(path);
    struct stat st;
    int rc = stat(cp, &st);
    free(cp);
    return rc == 0 && S_ISDIR(st.st_mode);
#else
    (void)path;
    return false;
#endif
}

static inline SLC_UNUSED bool slc_os_remove_file(slc_str path) {
    char* cp = slc_cstr_dup(path);
    int rc = remove(cp);
    free(cp);
    return rc == 0;
}

static inline SLC_UNUSED bool slc_os_mkdir_all(slc_str path) {
#if !defined(_WIN32) && !defined(__wasm__)
    if (path.len == 0) return false;
    char* cp = slc_cstr_dup(path);
    size_t n = strlen(cp);
    while (n > 1 && cp[n - 1] == '/') {
        cp[--n] = '\0';
    }
    for (size_t i = 1; i < n; i++) {
        if (cp[i] == '/') {
            cp[i] = '\0';
            if (mkdir(cp, 0755) != 0) {
                if (errno != EEXIST) { free(cp); return false; }
                struct stat st;
                if (stat(cp, &st) != 0 || !S_ISDIR(st.st_mode)) { free(cp); return false; }
            }
            cp[i] = '/';
        }
    }
    if (mkdir(cp, 0755) != 0) {
        if (errno != EEXIST) { free(cp); return false; }
        struct stat st;
        if (stat(cp, &st) != 0 || !S_ISDIR(st.st_mode)) { free(cp); return false; }
    }
    free(cp);
    return true;
#else
    (void)path;
    return false;
#endif
}

`)
	if e.usedOsListDir {
		listStr := listTypeName(hir.ListType(hir.StringType()))
		optListStr := unionTypeName(hir.OptionType(hir.ListType(hir.StringType())))
		e.writef("static SLC_UNUSED int slc_str_cmp_qsort(const void* a, const void* b) {\n")
		e.writef("    const slc_string* sa = (const slc_string*)a;\n")
		e.writef("    const slc_string* sb = (const slc_string*)b;\n")
		e.writef("    size_t min_len = sa->len < sb->len ? sa->len : sb->len;\n")
		e.writef("    if (min_len > 0) {\n")
		e.writef("        int cmp = memcmp(sa->ptr, sb->ptr, min_len);\n")
		e.writef("        if (cmp != 0) return cmp;\n")
		e.writef("    }\n")
		e.writef("    if (sa->len < sb->len) return -1;\n")
		e.writef("    if (sa->len > sb->len) return 1;\n")
		e.writef("    return 0;\n")
		e.writef("}\n\n")
		e.writef("static inline SLC_UNUSED %s slc_os_list_dir(slc_str path) {\n", optListStr)
		e.buf.WriteString("#if !defined(_WIN32) && !defined(__wasm__)\n")
		e.writef("    char* cp = slc_cstr_dup(path);\n")
		e.writef("    DIR* d = opendir(cp);\n")
		e.writef("    free(cp);\n")
		e.writef("    if (!d) return (%s){ .tag = 0U };\n", optListStr)
		e.writef("    %s out = %s_new();\n", listStr, listStr)
		e.writef("    struct dirent* ent;\n")
		e.writef("    while ((ent = readdir(d)) != NULL) {\n")
		e.writef("        if (strcmp(ent->d_name, \".\") == 0 || strcmp(ent->d_name, \"..\") == 0) continue;\n")
		e.writef("        %s_push(&out, slc_string_from_ptr((const uint8_t*)ent->d_name, strlen(ent->d_name)));\n", listStr)
		e.writef("    }\n")
		e.writef("    closedir(d);\n")
		e.writef("    if (out.len > 1) {\n")
		e.writef("        qsort(out.ptr, out.len, sizeof(slc_string), slc_str_cmp_qsort);\n")
		e.writef("    }\n")
		e.writef("    return (%s){ .u = { ._0 = out }, .tag = 1U };\n", optListStr)
		e.buf.WriteString("#else\n")
		e.writef("    (void)path;\n")
		e.writef("    return (%s){ .tag = 0U };\n", optListStr)
		e.buf.WriteString("#endif\n")
		e.writef("}\n\n")
	}
	if e.usedOsRead {
		optStr := unionTypeName(hir.OptionType(hir.StringType()))
		e.writef("static inline __attribute__((unused)) %s slc_os_read_file(slc_str path) {\n", optStr)
		e.writef("    char* cp = slc_cstr_dup(path);\n")
		e.writef("    FILE* f = fopen(cp, \"rb\");\n")
		e.writef("    free(cp);\n")
		e.writef("    if (!f) return (%s){ .tag = 0U };\n", optStr)
		e.writef("    size_t cap = 4096, len = 0;\n")
		e.writef("    uint8_t* buf = (uint8_t*)malloc(cap);\n")
		e.writef("    if (!buf) { fclose(f); return (%s){ .tag = 0U }; }\n", optStr)
		e.writef("    for (;;) {\n")
		e.writef("        if (len + 4096 + 1 > cap) {\n")
		e.writef("            cap *= 2;\n")
		e.writef("            uint8_t* nb = (uint8_t*)realloc(buf, cap);\n")
		e.writef("            if (!nb) { free(buf); fclose(f); return (%s){ .tag = 0U }; }\n", optStr)
		e.writef("            buf = nb;\n")
		e.writef("        }\n")
		e.writef("        size_t n = fread(buf + len, 1, 4096, f);\n")
		e.writef("        len += n;\n")
		e.writef("        if (n < 4096) break;\n")
		e.writef("    }\n")
		e.writef("    if (ferror(f)) { free(buf); fclose(f); return (%s){ .tag = 0U }; }\n", optStr)
		e.writef("    fclose(f);\n")
		e.writef("    buf[len] = 0;\n")
		e.writef("    return (%s){ .u = { ._0 = (slc_string){ .ptr = buf, .len = len, .cap = cap } }, .tag = 1U };\n", optStr)
		e.writef("}\n\n")
	}

	if e.usedOsExecArg {
		listStr := listTypeName(hir.ListType(hir.StringType()))
		e.writef("static inline __attribute__((unused)) int32_t slc_os_exec_args(const %s* args) {\n", listStr)
		e.writef("    if (args == NULL || args->len == 0) return -1;\n")
		e.buf.WriteString("#if !defined(_WIN32) && !defined(__wasm__)\n")
		e.writef("    char** argv = (char**)calloc(args->len + 1, sizeof(char*));\n")
		e.writef("    if (!argv) return -1;\n")
		e.writef("    for (size_t i = 0; i < args->len; i++) {\n")
		e.writef("        argv[i] = slc_cstr_dup(slc_string_as_str(&args->ptr[i]));\n")
		e.writef("    }\n")
		e.writef("    argv[args->len] = NULL;\n")
		e.writef("    pid_t pid = fork();\n")
		e.writef("    if (pid == 0) {\n")
		e.writef("        execvp(argv[0], argv);\n")
		e.writef("        _exit(127);\n")
		e.writef("    }\n")
		e.writef("    for (size_t i = 0; i < args->len; i++) free(argv[i]);\n")
		e.writef("    free(argv);\n")
		e.writef("    if (pid < 0) return -1;\n")
		e.writef("    int status = 0;\n")
		e.writef("    while (waitpid(pid, &status, 0) < 0) {\n")
		e.writef("        if (errno != EINTR) return -1;\n")
		e.writef("    }\n")
		e.writef("    if (WIFEXITED(status)) return (int32_t)WEXITSTATUS(status);\n")
		e.writef("    if (WIFSIGNALED(status)) return (int32_t)(128 + WTERMSIG(status));\n")
		e.writef("    return -1;\n")
		e.buf.WriteString("#else\n")
		e.writef("    return -1;\n")
		e.buf.WriteString("#endif\n")
		e.writef("}\n\n")
	}
}

func (e *emitter) emitAluHelpers() {
	sort.Strings(e.aluOrder)
	for _, key := range e.aluOrder {
		ak := e.usedAlu[key]
		t := ak.typ
		w := t.Width
		if w == 0 {
			w = 64
		}
		mask := pat.FullMask(w)
		hMask := halfCarryMask(w)
		ct := e.cType(t)
		structName := "AluFlags_" + typeMangle(t)
		fnName := fmt.Sprintf("slc_alu_%s_%s", ak.op, typeMangle(t))

		e.writef("static inline __attribute__((unused)) %s %s(%s a, %s b, uint8_t cin) {\n", structName, fnName, ct, ct)
		e.writef("    uint64_t ua = (uint64_t)a & 0x%XULL;\n", mask)
		e.writef("    uint64_t ub = (uint64_t)b & 0x%XULL;\n", mask)
		e.writef("    uint64_t uc = (uint64_t)cin & 1ULL;\n")
		if ak.op == "add" {
			e.writef("    uint64_t s1 = 0, s2 = 0;\n")
			e.writef("    uint8_t c1 = (uint8_t)__builtin_add_overflow(ua, ub, &s1);\n")
			e.writef("    uint8_t c2 = (uint8_t)__builtin_add_overflow(s1, uc, &s2);\n")
			e.writef("    uint64_t res = s2 & 0x%XULL;\n", mask)
			if w < 64 {
				e.writef("    uint8_t carry = (uint8_t)((c1 | c2) | ((s2 > 0x%XULL) ? 1U : 0U));\n", mask)
			} else {
				e.writef("    uint8_t carry = (uint8_t)(c1 | c2);\n")
			}
			e.writef("    uint8_t half = (uint8_t)((((ua & 0x%XULL) + (ub & 0x%XULL) + uc) > 0x%XULL) ? 1U : 0U);\n", hMask, hMask, hMask)
			e.writef("    uint8_t ovf = (uint8_t)(((~(ua ^ ub) & (ua ^ res)) >> %dU) & 1ULL);\n", w-1)
		} else {
			e.writef("    uint64_t d1 = 0, d2 = 0;\n")
			e.writef("    uint8_t b1 = (uint8_t)__builtin_sub_overflow(ua, ub, &d1);\n")
			e.writef("    uint8_t b2 = (uint8_t)__builtin_sub_overflow(d1, uc, &d2);\n")
			e.writef("    uint64_t res = d2 & 0x%XULL;\n", mask)
			e.writef("    uint8_t carry = (uint8_t)(b1 | b2);\n")
			e.writef("    uint8_t half = (uint8_t)(((ua & 0x%XULL) < ((ub & 0x%XULL) + uc)) ? 1U : 0U);\n", hMask, hMask)
			e.writef("    uint8_t ovf = (uint8_t)((((ua ^ ub) & (ua ^ res)) >> %dU) & 1ULL);\n", w-1)
		}
		e.writef("    uint8_t zero = (uint8_t)(res == 0ULL);\n")
		e.writef("    uint8_t neg = (uint8_t)((res >> %dU) & 1ULL);\n", w-1)
		if t.Signed && w < 64 {
			e.writef("    %s out_val = (%s)slc_sx(res, %dU);\n", ct, ct, w)
		} else {
			e.writef("    %s out_val = (%s)res;\n", ct, ct)
		}
		e.writef("    return (%s){ .val = out_val, .c = carry, .v = ovf, .z = zero, .n = neg, .h = half };\n", structName)
		e.writef("}\n\n")
	}
}

func halfCarryMask(w uint8) uint64 {
	switch w {
	case 8:
		return 0xF
	case 16:
		return 0xFFF
	default:
		half := w / 2
		if half == 0 {
			half = 1
		}
		return pat.FullMask(half)
	}
}

func (e *emitter) emitSatHelpers() {
	sort.Strings(e.satOrder)
	for _, key := range e.satOrder {
		sk := e.usedSat[key]
		t := sk.typ
		ct := e.cType(t)
		w := t.Width
		if w == 0 {
			w = 64
		}
		e.writef("static inline __attribute__((unused)) %s %s(%s a, %s b) {\n", ct, sk.name, ct, ct)
		if !t.Signed {
			maxVal := pat.FullMask(w)
			if sk.op == "add" {
				e.writef("    uint64_t ua = (uint64_t)a & 0x%XULL;\n", maxVal)
				e.writef("    uint64_t ub = (uint64_t)b & 0x%XULL;\n", maxVal)
				e.writef("    uint64_t r = 0;\n")
				e.writef("    if (__builtin_add_overflow(ua, ub, &r) || r > 0x%XULL) return (%s)0x%XULL;\n", maxVal, ct, maxVal)
				e.writef("    return (%s)r;\n", ct)
			} else {
				e.writef("    uint64_t ua = (uint64_t)a & 0x%XULL;\n", maxVal)
				e.writef("    uint64_t ub = (uint64_t)b & 0x%XULL;\n", maxVal)
				e.writef("    return (ua < ub) ? (%s)0 : (%s)(ua - ub);\n", ct, ct)
			}
		} else {
			maxPos := int64(pat.FullMask(w - 1))
			minNeg := -maxPos - 1
			if sk.op == "add" {
				e.writef("    int64_t ia = slc_sx((uint64_t)(int64_t)a, %dU);\n", w)
				e.writef("    int64_t ib = slc_sx((uint64_t)(int64_t)b, %dU);\n", w)
				e.writef("    int64_t r = 0;\n")
				e.writef("    if (__builtin_add_overflow(ia, ib, &r)) return (ib > 0) ? (%s)%s : (%s)%s;\n", ct, formatInt64(maxPos), ct, formatInt64(minNeg))
				e.writef("    if (r > %s) return (%s)%s;\n", formatInt64(maxPos), ct, formatInt64(maxPos))
				e.writef("    if (r < %s) return (%s)%s;\n", formatInt64(minNeg), ct, formatInt64(minNeg))
				e.writef("    return (%s)r;\n", ct)
			} else {
				e.writef("    int64_t ia = slc_sx((uint64_t)(int64_t)a, %dU);\n", w)
				e.writef("    int64_t ib = slc_sx((uint64_t)(int64_t)b, %dU);\n", w)
				e.writef("    int64_t r = 0;\n")
				e.writef("    if (__builtin_sub_overflow(ia, ib, &r)) return (ib < 0) ? (%s)%s : (%s)%s;\n", ct, formatInt64(maxPos), ct, formatInt64(minNeg))
				e.writef("    if (r > %s) return (%s)%s;\n", formatInt64(maxPos), ct, formatInt64(maxPos))
				e.writef("    if (r < %s) return (%s)%s;\n", formatInt64(minNeg), ct, formatInt64(minNeg))
				e.writef("    return (%s)r;\n", ct)
			}
		}
		e.writef("}\n\n")
	}
}

func (e *emitter) emitBitOpHelpers() {
	sort.Strings(e.bitOpOrder)
	for _, key := range e.bitOpOrder {
		bk := e.usedBitOps[key]
		t := bk.typ
		ct := e.cType(t)
		w := t.Width
		if w == 0 {
			w = 64
		}
		mask := pat.FullMask(w)
		switch bk.op {
		case "rol":
			e.writef("static inline __attribute__((unused)) %s %s(%s x, uint64_t n) {\n", ct, bk.name, ct)
			e.writef("    uint64_t u = (uint64_t)x & 0x%XULL;\n", mask)
			e.writef("    unsigned k = (unsigned)(n %% %dULL);\n", w)
			e.writef("    uint64_t r = (k == 0) ? u : (((u << k) | (u >> (%dU - k))) & 0x%XULL);\n", w, mask)
			e.writef("    return %s;\n", e.normIntStr(t, "r"))
			e.writef("}\n\n")
		case "ror":
			e.writef("static inline __attribute__((unused)) %s %s(%s x, uint64_t n) {\n", ct, bk.name, ct)
			e.writef("    uint64_t u = (uint64_t)x & 0x%XULL;\n", mask)
			e.writef("    unsigned k = (unsigned)(n %% %dULL);\n", w)
			e.writef("    uint64_t r = (k == 0) ? u : (((u >> k) | (u << (%dU - k))) & 0x%XULL);\n", w, mask)
			e.writef("    return %s;\n", e.normIntStr(t, "r"))
			e.writef("}\n\n")
		case "rcl":
			e.writef("static inline __attribute__((unused)) %s %s(%s x, uint8_t c) {\n", ct, bk.name, ct)
			e.writef("    uint64_t u = (uint64_t)x & 0x%XULL;\n", mask)
			e.writef("    uint64_t r = ((u << 1U) | ((uint64_t)c & 1ULL)) & 0x%XULL;\n", mask)
			e.writef("    return %s;\n", e.normIntStr(t, "r"))
			e.writef("}\n\n")
		case "rcr":
			e.writef("static inline __attribute__((unused)) %s %s(%s x, uint8_t c) {\n", ct, bk.name, ct)
			e.writef("    uint64_t u = (uint64_t)x & 0x%XULL;\n", mask)
			e.writef("    uint64_t r = ((u >> 1U) | (((uint64_t)c & 1ULL) << %dU)) & 0x%XULL;\n", w-1, mask)
			e.writef("    return %s;\n", e.normIntStr(t, "r"))
			e.writef("}\n\n")
		case "clz":
			e.writef("static inline __attribute__((unused)) uint32_t %s(%s x) {\n", bk.name, ct)
			e.writef("    uint64_t u = (uint64_t)x & 0x%XULL;\n", mask)
			e.writef("    if (u == 0ULL) return %dU;\n", w)
			e.writef("    return (uint32_t)(__builtin_clzll(u) - %d);\n", 64-int(w))
			e.writef("}\n\n")
		case "popcnt":
			e.writef("static inline __attribute__((unused)) uint32_t %s(%s x) {\n", bk.name, ct)
			e.writef("    uint64_t u = (uint64_t)x & 0x%XULL;\n", mask)
			e.writef("    return (uint32_t)__builtin_popcountll(u);\n")
			e.writef("}\n\n")
		case "rev":
			e.writef("static inline __attribute__((unused)) %s %s(%s x) {\n", ct, bk.name, ct)
			e.writef("    uint64_t u = (uint64_t)x & 0x%XULL;\n", mask)
			e.writef("    uint64_t r = 0ULL;\n")
			e.writef("    for (unsigned i = 0; i < %dU; i++) { r = (r << 1U) | (u & 1ULL); u >>= 1U; }\n", w)
			e.writef("    return %s;\n", e.normIntStr(t, "r"))
			e.writef("}\n\n")
		}
	}
}

func (e *emitter) emitBitcastHelpers() {
	sort.Strings(e.bitcastOrder)
	for _, key := range e.bitcastOrder {
		bk := e.usedBitcasts[key]
		st := e.cType(bk.src)
		dt := e.cType(bk.dst)
		// declarators, as a function pointer has its name inside of the type
		head := e.cDecl(bk.dst, fmt.Sprintf("%s(%s)", bk.name, e.cDecl(bk.src, "v")))
		e.writef("static inline __attribute__((unused)) %s {\n", head)
		if bk.src.Kind == hir.TypeInt && bk.src.Width < e.containerBits(bk.src) {
			e.writef("    v = (%s)((uint64_t)v & 0x%XULL);\n", st, pat.FullMask(bk.src.Width))
		}
		e.writef("    %s;\n", e.cDecl(bk.dst, "out"))
		e.writef("    memset(&out, 0, sizeof(out));\n")
		e.writef("    memcpy(&out, &v, sizeof(out) < sizeof(v) ? sizeof(out) : sizeof(v));\n")
		if bk.dst.Kind == hir.TypeInt && bk.dst.Width < e.containerBits(bk.dst) {
			if bk.dst.Signed {
				e.writef("    out = (%s)slc_sx((uint64_t)out, %dU);\n", dt, bk.dst.Width)
			} else {
				e.writef("    out = (%s)((uint64_t)out & 0x%XULL);\n", dt, pat.FullMask(bk.dst.Width))
			}
		}
		e.writef("    return out;\n")
		e.writef("}\n\n")
	}
}

func (e *emitter) emitConsts() {
	wrote := false
	for _, name := range e.prog.ConstOrder {
		cd := e.prog.Consts[name]
		if cd == nil {
			continue
		}
		init := e.emitConstInitExpr(cd.Value, cd.Type)
		qual := "static const"
		if !e.portable && cd.Type != nil && (cd.Type.Kind == hir.TypeInt || cd.Type.Kind == hir.TypeFloat || cd.Type.Kind == hir.TypeBool || cd.Type.Kind == hir.TypeEnum) && !strings.Contains(init, "slc_sx") {
			qual = "static constexpr"
		}
		e.writef("%s %s = %s;\n", qual, e.cDecl(cd.Type, cIdent(cd.Name)), init)
		wrote = true
	}
	if wrote {
		e.buf.WriteByte('\n')
	}
}

func (e *emitter) emitExternDecls() {
	wroteAny := false
	for _, name := range e.prog.ExternOrder {
		if standardLibcSkip[name] || (e.prog.UsesGpu && strings.HasPrefix(name, "slc_gpu_rt_")) || (e.prog.UsesThreads && isThreadRuntimeFunc(name)) {
			continue
		}
		sig := e.prog.ExternFuncs[name]
		if sig == nil {
			continue
		}
		ret := e.cType(sig.ReturnType)
		params := e.formatExternParams(sig.Params)
		e.writef("extern %s %s(%s);\n", ret, sig.Name, params)
		wroteAny = true
	}
	if wroteAny {
		e.buf.WriteByte('\n')
	}
}

func (e *emitter) formatExternParams(params []*hir.ParamDef) string {
	if len(params) == 0 {
		return "void"
	}
	parts := make([]string, 0, len(params))
	for _, p := range params {
		if p.Name != "" {
			parts = append(parts, e.cDecl(p.Type, cIdent(p.Name)))
		} else {
			parts = append(parts, e.cType(p.Type))
		}
	}
	return strings.Join(parts, ", ")
}

// funcCName returns the C name of fn. A free function that is not exported gets
// a prefix, because the C library may declare its name, such as pow in math.h.
func (e *emitter) funcCName(fn *hir.FuncDef) string {
	switch {
	case !fn.IsMethod && fn.MangledName == "main":
		return "slc_main"
	case fn.IsMethod || fn.IsExportC || fn.IsExportFlutter || fn.IsExportWasm:
		return fn.MangledName
	default:
		return "slc_fn_" + fn.MangledName
	}
}

// calledCName returns the C name of the function with the given mangled name.
func (e *emitter) calledCName(mangled string) string {
	if fn := e.prog.LookupFunc(mangled); fn != nil {
		return e.funcCName(fn)
	}
	return mangled
}

func (e *emitter) funcSignature(fn *hir.FuncDef) string {
	var b strings.Builder
	if fn.CC == "interp" && !e.portable {
		b.WriteString("SLC_PRESERVE_NONE ")
	}
	if !fn.IsMethod && fn.MangledName == "main" {
		b.WriteString("__attribute__((unused)) ")
	}
	isWasmTarget := strings.HasPrefix(e.target, "wasm32")
	if fn.IsExportWasm || (isWasmTarget && (fn.IsExportC || fn.IsExportFlutter)) {
		fmt.Fprintf(&b, "SLC_EXPORT_WASM(%s) ", escapeCString(fn.Name))
	}
	if fn.IsExportC || fn.IsExportFlutter || fn.IsExportWasm {
		if fn.InlineMode == "never" {
			b.WriteString("SLC_NOINLINE ")
		} else if fn.InlineMode == "always" && fn.CC != "interp" {
			b.WriteString("SLC_ALWAYS_INLINE ")
		}
		b.WriteString("SLC_EXPORT ")
	} else if fn.InlineMode == "always" && fn.CC != "interp" {
		b.WriteString("static inline SLC_ALWAYS_INLINE ")
	} else if fn.InlineMode == "never" {
		b.WriteString("SLC_NOINLINE static ")
	} else {
		b.WriteString("static ")
	}
	var paramsStr strings.Builder
	if len(fn.Params) == 0 {
		paramsStr.WriteString("void")
	} else {
		for i, p := range fn.Params {
			if i > 0 {
				paramsStr.WriteString(", ")
			}
			paramsStr.WriteString(e.cParamDecl(p))
		}
	}
	b.WriteString(e.valDecl(fn.ReturnType, e.funcCName(fn)+"("+paramsStr.String()+")"))
	return b.String()
}

func (e *emitter) emitFuncForwardDecls() {
	for _, fn := range e.prog.Funcs {
		e.writef("%s;\n", e.funcSignature(fn))
	}
	if len(e.prog.Funcs) > 0 {
		e.buf.WriteByte('\n')
	}
}

func (e *emitter) emitFuncDefs() error {
	for _, fn := range e.prog.Funcs {
		e.curFn = fn
		e.scopes = nil
		e.locals = make(map[string]*localInfo)
		e.indent = 0

		e.writef("%s {\n", e.funcSignature(fn))
		e.indent = 1
		e.pushScope(false)

		for _, p := range fn.Params {
			name := p.Name
			if p.IsSelf {
				name = "self"
			}
			info := e.makeParamInfo(p, name)
			e.bindLocal(info)
		}
		if !e.debug && !fn.IsExportC && !fn.IsExportFlutter && !fn.IsExportWasm {
			for _, p := range fn.Params {
				if p.Mode != hir.ModeMut && !e.isReadByPtr(p.Type) && p.Type != nil && p.Type.Kind == hir.TypeInt && !p.Type.IsUsize && !p.Type.IsIsize {
					cb := e.containerBits(p.Type)
					if p.Type.Width > 0 && p.Type.Width < cb {
						cn := cIdent(p.Name)
						if p.IsSelf {
							cn = "self"
						}
						ct := e.cType(p.Type)
						if p.Type.Signed {
							half := uint64(1) << (p.Type.Width - 1)
							e.linef("SLC_ASSUME(%s >= (%s)(-%dLL) && %s <= (%s)%dLL);", cn, ct, half, cn, ct, half-1)
						} else {
							e.linef("SLC_ASSUME(%s <= (%s)0x%XULL);", cn, ct, pat.FullMask(p.Type.Width))
						}
					}
				}
			}
		}

		isVoid := fn.ReturnType == nil || fn.ReturnType.Kind == hir.TypeVoid
		if fn.StateGenKind != "" {
			e.emitStateMethodBody(fn)
			e.indent--
			e.writef("}\n\n")
			continue
		}
		if fn.Body != nil {
			e.emitBlockContents(fn.Body, !isVoid, "", !isVoid)
			if !fn.Body.Diverges && !isVoid && fn.Body.TailExpr == nil {
				e.emitDropAllScopes()
				e.linef("return %s;", e.zeroInit(fn.ReturnType))
			} else if !fn.Body.Diverges && isVoid {
				e.emitDropCurrentScope()
			}
		}

		e.popScopeNoEmit()
		e.indent = 0
		e.buf.WriteString("}\n\n")
	}
	e.curFn = nil
	return nil
}

func (e *emitter) emitMainWrapper() {
	if !e.hasMain {
		return
	}
	e.buf.WriteString("#if !defined(SLC_SHARED_LIB) && !defined(SLC_WASM_REACTOR)\n")
	e.buf.WriteString("int main(int argc, char** argv) {\n")
	e.buf.WriteString("    slc_g_argc = argc;\n")
	e.buf.WriteString("    slc_g_argv = argv;\n")
	if e.mainCode {
		e.buf.WriteString("    return (int)slc_main();\n")
	} else {
		e.buf.WriteString("    slc_main();\n")
		e.buf.WriteString("    return 0;\n")
	}
	e.buf.WriteString("}\n")
	e.buf.WriteString("#endif\n")
}

// --- Scope & Ownership Tracking ---

func (e *emitter) pushScope(isLoop bool) {
	e.scopes = append(e.scopes, &scope{
		savedLocals: make(map[string]*localInfo),
		isLoop:      isLoop,
	})
}

func (e *emitter) bindLocal(info *localInfo) {
	if info != nil && info.typ != nil && info.typ.Kind == hir.TypeView {
		info.isPtrParam = true
		info.isView = true
	}
	if len(e.scopes) > 0 {
		sc := e.scopes[len(e.scopes)-1]
		if _, exists := sc.savedLocals[info.name]; !exists {
			sc.savedLocals[info.name] = e.locals[info.name]
		}
		if info.isOwned {
			sc.owned = append(sc.owned, info)
		}
	}
	e.locals[info.name] = info
}

func (e *emitter) popScopeNoEmit() {
	if len(e.scopes) == 0 {
		return
	}
	sc := e.scopes[len(e.scopes)-1]
	if sc.breakLabel != "" {
		e.linef("if (0) { %s: break; }", sc.breakLabel)
	}
	e.scopes = e.scopes[:len(e.scopes)-1]
	for k, prev := range sc.savedLocals {
		if prev == nil {
			delete(e.locals, k)
		} else {
			e.locals[k] = prev
		}
	}
}

func (e *emitter) emitDropCurrentScope() {
	if len(e.scopes) == 0 {
		return
	}
	e.emitDropSlice(e.scopes[len(e.scopes)-1].owned)
}

func (e *emitter) emitDropAllScopes() {
	for i := len(e.scopes) - 1; i >= 0; i-- {
		e.emitDropSlice(e.scopes[i].owned)
	}
}

// emitBreak leaves the innermost loop. A C break inside an arm would only leave the C switch,
// so there it is a jump to a label at the end of the body of the loop.
func (e *emitter) emitBreak() {
	inArm := false
	for i := len(e.scopes) - 1; i >= 0; i-- {
		sc := e.scopes[i]
		inArm = inArm || sc.isArm
		if !sc.isLoop {
			continue
		}
		if inArm {
			if sc.breakLabel == "" {
				sc.breakLabel = e.nextTemp("brk")
			}
			e.linef("goto %s;", sc.breakLabel)
			return
		}
		break
	}
	e.linef("break;")
}

func (e *emitter) emitDropLoopScopes() {
	for i := len(e.scopes) - 1; i >= 0; i-- {
		e.emitDropSlice(e.scopes[i].owned)
		if e.scopes[i].isLoop {
			break
		}
	}
}

func (e *emitter) emitDropSlice(owned []*localInfo) {
	for i := len(owned) - 1; i >= 0; i-- {
		li := owned[i]
		if li.deferBody != nil {
			e.emitScopedBlock(li.deferBody, "", false, false)
			continue
		}
		if li.typ != nil && e.prog.NeedsDrop(li.typ) {
			e.linef("%s(&%s);", e.dropFuncName(li.typ), li.cName)
		}
	}
}

func (e *emitter) hasLiveOwned() bool {
	for _, sc := range e.scopes {
		if len(sc.owned) > 0 {
			return true
		}
	}
	return false
}

// --- Block & Statement Lowering ---

func (e *emitter) emitBlockContents(blk *hir.Block, wantVal bool, dstVar string, isReturn bool) {
	if blk == nil {
		return
	}
	for _, st := range blk.Stmts {
		e.emitStmt(st)
	}
	if blk.TailExpr != nil {
		if isReturn {
			e.emitReturnExpr(blk.TailExpr)
		} else if dstVar != "" {
			e.emitAssignValueExpr(dstVar, blk.TailExpr)
		} else if wantVal {
			e.emitExprStmt(blk.TailExpr)
		} else {
			e.emitExprStmt(blk.TailExpr)
		}
	}
}

func (e *emitter) emitScopedBlock(blk *hir.Block, dstVar string, isReturn bool, isLoop bool) {
	e.pushScope(isLoop)
	if blk != nil {
		e.emitBlockContents(blk, false, dstVar, isReturn)
		if !blk.Diverges {
			e.emitDropCurrentScope()
		}
	}
	e.popScopeNoEmit()
}

func (e *emitter) emitStmt(st hir.Stmt) {
	switch s := st.(type) {
	case *hir.LetStmt:
		e.emitLetStmt(s)
	case *hir.LetTupleStmt:
		e.emitLetTupleStmt(s)
	case *hir.ReturnStmt:
		if s.Value == nil {
			e.emitDropAllScopes()
			e.linef("return;")
			return
		}
		e.emitReturnExpr(s.Value)
	case *hir.BecomeStmt:
		temps, callExpr := e.emitCallParts(s.Call)
		drops := false
		for _, td := range temps {
			drops = drops || td.drop
		}
		if drops {
			callExpr = e.wrapTempExpr(s.Call.Type, temps, callExpr)
		} else {
			// before the statement, which must stay a tail call
			for _, td := range temps {
				e.linef("%s;", td.decl)
			}
		}
		if e.portable {
			e.linef("return %s;", callExpr)
		} else {
			e.linef("__attribute__((musttail)) return %s;", callExpr)
		}
	case *hir.BreakStmt:
		e.emitDropLoopScopes()
		e.emitBreak()
	case *hir.ContinueStmt:
		e.emitDropLoopScopes()
		e.linef("continue;")
	case *hir.DeferStmt:
		if len(e.scopes) > 0 {
			sc := e.scopes[len(e.scopes)-1]
			sc.owned = append(sc.owned, &localInfo{deferBody: s.Body})
		}
	case *hir.WhileStmt:
		cond := e.emitCond(s.Cond)
		e.linef("while (%s) {", cond)
		e.indent++
		e.emitScopedBlock(s.Body, "", false, true)
		e.indent--
		e.linef("}")
	case *hir.ForInStmt:
		e.emitForInStmt(s)
	case *hir.ForClauseStmt:
		e.emitForClauseStmt(s)
	case *hir.AssignStmt:
		e.emitAssignStmt(s)
	case *hir.ExprStmt:
		e.emitExprStmt(s.Expr)
	}
}

func (e *emitter) emitForInStmt(s *hir.ForInStmt) {
	e.linef("{")
	e.indent++
	e.pushScope(false)

	switch s.IterKind {
	case hir.ForIterRange:
		vt := s.ValType
		if vt == nil {
			vt = hir.UsizeType()
		}
		loVar := e.nextTemp("lo")
		hiVar := e.nextTemp("hi")
		curVar := e.nextTemp("cur")
		stepVar := e.nextTemp("step")
		e.linef("%s = %s;", e.cDecl(vt, loVar), e.normCastExpr(vt, e.emitExpr(s.Lo), s.Lo.ExprType()))
		e.linef("%s = %s;", e.cDecl(vt, hiVar), e.normCastExpr(vt, e.emitExpr(s.Hi), s.Hi.ExprType()))
		e.linef("bool %s = false;", stepVar)
		e.linef("for (%s = %s; ; ) {", e.cDecl(vt, curVar), loVar)
		e.indent++
		e.linef("if (%s) {", stepVar)
		e.indent++
		if s.Inclusive {
			e.linef("if (%s >= %s) break;", curVar, hiVar)
		}
		e.linef("%s = %s;", curVar, e.normIntStr(vt, fmt.Sprintf("((uint64_t)(%s) + 1ULL)", curVar)))
		e.indent--
		e.linef("}")
		e.linef("%s = true;", stepVar)
		if s.Inclusive {
			e.linef("if (%s > %s) break;", curVar, hiVar)
		} else {
			e.linef("if (%s >= %s) break;", curVar, hiVar)
		}
		e.pushScope(true)
		vcn := cIdent(s.ValVar)
		e.linef("__attribute__((unused)) %s = %s;", e.cDecl(vt, vcn), curVar)
		e.bindLocal(&localInfo{name: s.ValVar, cName: vcn, typ: vt})
		if s.Body != nil {
			e.emitBlockContents(s.Body, false, "", false)
			if !s.Body.Diverges {
				e.emitDropCurrentScope()
			}
		}
		e.popScopeNoEmit()
		e.indent--
		e.linef("}")

	default:
		ct := s.Coll.ExprType()
		et := s.ValType
		ptrVar := e.nextTemp("itp")
		lenVar := e.nextTemp("itl")
		collOwned := e.isOwnedRValue(s.Coll) && e.prog.NeedsDrop(ct)
		switch s.IterKind {
		case hir.ForIterArray:
			if collOwned || isArrayFlowExpr(s.Coll) {
				cVar := e.nextTemp("coll")
				e.linef("%s = {0};", e.cDecl(ct, cVar))
				e.emitAssignValueExpr(cVar, s.Coll)
				e.bindLocal(&localInfo{name: cVar, cName: cVar, typ: ct, isOwned: collOwned})
				e.linef("%s = %s;", e.cDeclarator(ct.Elem, ptrVar, "const *"), cVar)
			} else {
				e.linef("%s = %s;", e.cDeclarator(ct.Elem, ptrVar, "const *"), e.emitAddr(s.Coll))
			}
			e.linef("size_t %s = %dULL;", lenVar, ct.Len)
		case hir.ForIterSlice:
			slVar := e.nextTemp("sl")
			e.linef("%s = %s;", e.cDecl(ct, slVar), e.emitExpr(s.Coll))
			e.linef("%s = %s.ptr;", e.cDeclarator(ct.Elem, ptrVar, "const *"), slVar)
			e.linef("size_t %s = %s.len;", lenVar, slVar)
		case hir.ForIterList:
			if collOwned {
				cVar := e.nextTemp("coll")
				e.linef("%s = %s;", e.cDecl(ct, cVar), e.emitExpr(s.Coll))
				e.bindLocal(&localInfo{name: cVar, cName: cVar, typ: ct, isOwned: true})
				e.linef("%s = %s.ptr;", e.cDeclarator(ct.Elem, ptrVar, "const *"), cVar)
				e.linef("size_t %s = %s.len;", lenVar, cVar)
			} else {
				lpVar := e.nextTemp("lp")
				e.linef("const %s* %s = %s;", listTypeName(ct), lpVar, e.emitAddr(s.Coll))
				e.linef("%s = %s->ptr;", e.cDeclarator(ct.Elem, ptrVar, "const *"), lpVar)
				e.linef("size_t %s = %s->len;", lenVar, lpVar)
			}
		case hir.ForIterString:
			if ct.Kind == hir.TypeString && collOwned {
				cVar := e.nextTemp("coll")
				e.linef("slc_string %s = %s;", cVar, e.emitExpr(s.Coll))
				e.bindLocal(&localInfo{name: cVar, cName: cVar, typ: ct, isOwned: true})
				e.linef("const uint8_t* %s = %s.ptr;", ptrVar, cVar)
				e.linef("size_t %s = %s.len;", lenVar, cVar)
			} else if ct.Kind == hir.TypeString {
				spVar := e.nextTemp("sp")
				e.linef("const slc_string* %s = %s;", spVar, e.emitAddr(s.Coll))
				e.linef("const uint8_t* %s = %s->ptr;", ptrVar, spVar)
				e.linef("size_t %s = %s->len;", lenVar, spVar)
			} else {
				stVar := e.nextTemp("ss")
				e.linef("slc_str %s = %s;", stVar, e.emitExpr(s.Coll))
				e.linef("const uint8_t* %s = %s.ptr;", ptrVar, stVar)
				e.linef("size_t %s = %s.len;", lenVar, stVar)
			}
			et = hir.IntType(8, false)
		}

		idxVar := e.nextTemp("i")
		e.linef("for (size_t %s = 0; %s < %s; %s++) {", idxVar, idxVar, lenVar, idxVar)
		e.indent++
		e.pushScope(true)
		if s.KeyVar != "" {
			kcn := cIdent(s.KeyVar)
			e.linef("__attribute__((unused)) size_t %s = %s;", kcn, idxVar)
			e.bindLocal(&localInfo{name: s.KeyVar, cName: kcn, typ: hir.UsizeType()})
		}
		vcn := cIdent(s.ValVar)
		if et != nil && et.Kind == hir.TypeArray {
			e.linef("__attribute__((unused)) %s = %s[%s];", e.cDeclarator(et.Elem, vcn, "const *"), ptrVar, idxVar)
			e.bindLocal(&localInfo{name: s.ValVar, cName: vcn, typ: et, isPtrParam: true, isArrayPtr: true, isConstPtr: true})
		} else if et != nil && (e.prog.NeedsDrop(et) || et.Kind == hir.TypeStruct) {
			e.linef("__attribute__((unused)) %s = &%s[%s];", e.cDeclarator(et, vcn, "const *"), ptrVar, idxVar)
			e.bindLocal(&localInfo{name: s.ValVar, cName: vcn, typ: et, isPtrParam: true, isConstPtr: true})
		} else {
			e.linef("__attribute__((unused)) %s = %s[%s];", e.cDecl(et, vcn), ptrVar, idxVar)
			e.bindLocal(&localInfo{name: s.ValVar, cName: vcn, typ: et})
		}
		if s.Body != nil {
			e.emitBlockContents(s.Body, false, "", false)
			if !s.Body.Diverges {
				e.emitDropCurrentScope()
			}
		}
		e.popScopeNoEmit()
		e.indent--
		e.linef("}")
	}

	e.emitDropCurrentScope()
	e.popScopeNoEmit()
	e.indent--
	e.linef("}")
}

func (e *emitter) emitForClauseStmt(s *hir.ForClauseStmt) {
	e.linef("{")
	e.indent++
	e.pushScope(false)
	if s.Init != nil {
		e.emitStmt(s.Init)
	}
	stepVar := e.nextTemp("step")
	if s.Post != nil {
		e.linef("bool %s = false;", stepVar)
	}
	e.linef("for (;;) {")
	e.indent++
	if s.Post != nil {
		e.linef("if (%s) {", stepVar)
		e.indent++
		e.emitStmt(s.Post)
		e.indent--
		e.linef("}")
		e.linef("%s = true;", stepVar)
	}
	if s.Cond != nil {
		e.linef("if (!(%s)) break;", e.emitCond(s.Cond))
	}
	e.emitScopedBlock(s.Body, "", false, true)
	e.indent--
	e.linef("}")
	e.emitDropCurrentScope()
	e.popScopeNoEmit()
	e.indent--
	e.linef("}")
}

func (e *emitter) emitLetStmt(s *hir.LetStmt) {
	cn := cIdent(s.Name)
	if s.Name == "_" {
		cn = e.nextTemp("discard")
	}
	t := s.Type
	if t == nil && s.Init != nil {
		t = s.Init.ExprType()
	}
	isOwned := t != nil && e.prog.NeedsDrop(t)
	unusedPrefix := ""
	if strings.HasPrefix(s.Name, "_") {
		unusedPrefix = "__attribute__((unused)) "
	}

	if t != nil && t.Kind == hir.TypeArray {
		decl := unusedPrefix + e.cDecl(t, cn)
		if al, ok := s.Init.(*hir.ArrayLitExpr); ok && isBraceInit(al) {
			e.linef("%s = %s;", decl, e.emitArrayBraceInit(al))
		} else if isArrayFlowExpr(s.Init) {
			e.linef("%s = {0};", decl)
			e.emitAssignValueExpr(cn, s.Init)
		} else if s.Init != nil {
			e.linef("%s = {0};", decl)
			e.linef("memcpy(%s, %s, sizeof(%s));", cn, e.emitAddr(s.Init), cn)
			if isMoveExpr(s.Init) && isOwned {
				e.linef("memset(%s, 0, sizeof(%s));", e.emitAddr(unwrapMove(s.Init)), cn)
			}
		} else {
			e.linef("%s = {0};", decl)
		}
		e.bindLocal(&localInfo{name: s.Name, cName: cn, typ: t, isOwned: isOwned})
		return
	}

	decl := unusedPrefix + e.cDecl(t, cn)
	switch init := s.Init.(type) {
	case *hir.SwitchExpr:
		e.linef("%s = %s;", decl, e.zeroInit(t))
		e.emitSwitchStmt(init, cn, false)
		e.bindLocal(&localInfo{name: s.Name, cName: cn, typ: t, isOwned: isOwned})
		return
	case *hir.IfExpr:
		e.linef("%s = %s;", decl, e.zeroInit(t))
		e.emitIfStmt(init, cn, false)
		e.bindLocal(&localInfo{name: s.Name, cName: cn, typ: t, isOwned: isOwned})
		return
	case *hir.CascadeExpr:
		e.linef("%s = %s;", decl, e.zeroInit(t))
		e.emitCascadeStmt(init, cn, false)
		e.bindLocal(&localInfo{name: s.Name, cName: cn, typ: t, isOwned: isOwned})
		return
	case *hir.StructLitExpr:
		e.linef("%s = %s;", decl, e.emitStructInitExpr(init, false))
		e.bindLocal(&localInfo{name: s.Name, cName: cn, typ: t, isOwned: isOwned})
		return
	case *hir.UnsafeExpr:
		if init.Body != nil && len(init.Body.Stmts) == 0 && init.Body.TailExpr != nil {
			val := e.emitInitVal(t, init.Body.TailExpr)
			e.linef("%s = %s;", decl, val)
			e.bindLocal(&localInfo{name: s.Name, cName: cn, typ: t, isOwned: isOwned})
			return
		}
		e.linef("%s = %s;", decl, e.zeroInit(t))
		e.linef("{")
		e.indent++
		e.emitScopedBlock(init.Body, cn, false, false)
		e.indent--
		e.linef("}")
		e.bindLocal(&localInfo{name: s.Name, cName: cn, typ: t, isOwned: isOwned})
		return
	case *hir.BlockExpr:
		if init.Block != nil && len(init.Block.Stmts) == 0 && init.Block.TailExpr != nil {
			val := e.emitInitVal(t, init.Block.TailExpr)
			e.linef("%s = %s;", decl, val)
			e.bindLocal(&localInfo{name: s.Name, cName: cn, typ: t, isOwned: isOwned})
			return
		}
		e.linef("%s = %s;", decl, e.zeroInit(t))
		e.linef("{")
		e.indent++
		e.emitScopedBlock(init.Block, cn, false, false)
		e.indent--
		e.linef("}")
		e.bindLocal(&localInfo{name: s.Name, cName: cn, typ: t, isOwned: isOwned})
		return
	}

	val := e.zeroInit(t)
	if s.Init != nil {
		val = e.emitInitVal(t, s.Init)
	}
	e.linef("%s = %s;", decl, val)
	e.bindLocal(&localInfo{name: s.Name, cName: cn, typ: t, isOwned: isOwned})
}

func (e *emitter) emitTakeLValue(ex hir.Expr, dstType *hir.Type) string {
	inner := unwrapMove(ex)
	if nm, ok := inner.(*hir.NarrowMemberExpr); ok {
		if baseT := nm.Base.ExprType(); baseT != nil && baseT.Kind == hir.TypeUnion {
			return fmt.Sprintf("%s_take_%d(%s)", unionTypeName(baseT), nm.MemberIdx, e.emitMutAddr(nm.Base))
		}
	}
	return fmt.Sprintf("%s(%s)", e.takeFuncName(dstType), e.emitMutAddr(inner))
}

// emitInitVal renders ex as a value of dstType. An array is a value of its valType.
func (e *emitter) emitInitVal(dstType *hir.Type, ex hir.Expr) string {
	if dstType != nil && dstType.Kind == hir.TypeArray {
		return e.emitArrayVal(dstType, ex)
	}
	if dstType != nil && e.prog.NeedsDrop(dstType) && dstType.Kind != hir.TypeArray && e.isOwnedLocalLValue(ex) {
		return e.emitTakeLValue(ex, dstType)
	}
	return e.normCastExpr(dstType, e.emitExpr(ex), ex.ExprType())
}

func (e *emitter) emitLetTupleStmt(s *hir.LetTupleStmt) {
	tupType := s.Init.ExprType()
	tmp := e.nextTemp("tup")
	ownedInit := e.isOwnedRValue(s.Init)
	e.linef("__attribute__((unused)) %s = %s;", e.cDecl(tupType, tmp), e.emitExpr(s.Init))
	for i, name := range s.Names {
		et := s.Types[i]
		if et == nil && tupType != nil && i < len(tupType.Elems) {
			et = tupType.Elems[i]
		}
		fieldRef := fmt.Sprintf("%s._%d", tmp, i)
		if name == "_" {
			if ownedInit && e.prog.NeedsDrop(et) {
				e.linef("%s(&%s);", e.dropFuncName(et), fieldRef)
			}
			continue
		}
		cn := cIdent(name)
		if et != nil && et.Kind == hir.TypeArray {
			e.linef("%s = {0};", e.cDecl(et, cn))
			e.linef("memcpy(%s, %s, sizeof(%s));", cn, fieldRef, cn)
			if ownedInit && e.prog.NeedsDrop(et) {
				e.linef("memset(&%s, 0, sizeof(%s));", fieldRef, fieldRef)
			}
			e.bindLocal(&localInfo{name: name, cName: cn, typ: et, isOwned: ownedInit && e.prog.NeedsDrop(et)})
		} else if ownedInit && e.prog.NeedsDrop(et) {
			e.linef("%s = %s(&%s);", e.cDecl(et, cn), e.takeFuncName(et), fieldRef)
			e.bindLocal(&localInfo{name: name, cName: cn, typ: et, isOwned: true})
		} else {
			e.linef("%s = %s;", e.cDecl(et, cn), fieldRef)
			e.bindLocal(&localInfo{name: name, cName: cn, typ: et})
		}
	}
}

func (e *emitter) emitReturnExpr(val hir.Expr) {
	if val == nil {
		e.emitDropAllScopes()
		e.linef("return;")
		return
	}
	isVoid := e.curFn == nil || e.curFn.ReturnType == nil || e.curFn.ReturnType.Kind == hir.TypeVoid
	switch v := val.(type) {
	case *hir.SwitchExpr:
		e.emitSwitchStmt(v, "", !isVoid)
		if isVoid && !v.Diverges {
			e.emitDropAllScopes()
			e.linef("return;")
		}
		return
	case *hir.IfExpr:
		e.emitIfStmt(v, "", !isVoid)
		if isVoid && !v.Diverges {
			e.emitDropAllScopes()
			e.linef("return;")
		}
		return
	case *hir.UnsafeExpr:
		if v.Body != nil && len(v.Body.Stmts) == 0 && v.Body.TailExpr != nil {
			e.emitReturnExpr(v.Body.TailExpr)
			return
		}
		e.linef("{")
		e.indent++
		e.emitScopedBlock(v.Body, "", !isVoid, false)
		e.indent--
		e.linef("}")
		return
	case *hir.BlockExpr:
		if v.Block != nil && len(v.Block.Stmts) == 0 && v.Block.TailExpr != nil {
			e.emitReturnExpr(v.Block.TailExpr)
			return
		}
		e.linef("{")
		e.indent++
		e.emitScopedBlock(v.Block, "", !isVoid, false)
		e.indent--
		e.linef("}")
		return
	}

	if isVoid {
		e.emitExprStmt(val)
		e.emitDropAllScopes()
		e.linef("return;")
		return
	}

	retType := e.curFn.ReturnType
	rendered := e.emitInitVal(retType, val)
	if e.hasLiveOwned() {
		tmp := e.nextTemp("ret")
		e.linef("%s = %s;", e.valDecl(retType, tmp), rendered)
		e.emitDropAllScopes()
		e.linef("return %s;", tmp)
		return
	}
	e.linef("return %s;", rendered)
}

// isBraceInit reports whether al can be written as one C initializer. An element that is an
// array but not a literal cannot be a part of it.
func isBraceInit(al *hir.ArrayLitExpr) bool {
	for _, el := range al.Elems {
		if inner, ok := el.(*hir.ArrayLitExpr); ok {
			if !isBraceInit(inner) {
				return false
			}
		} else if t := el.ExprType(); t != nil && t.Kind == hir.TypeArray {
			return false
		}
	}
	return true
}

// arrayLitCast returns the type of a compound literal for the array type t.
func (e *emitter) arrayLitCast(t *hir.Type) string {
	if t.Elem.Kind == hir.TypeArray {
		return e.cDecl(t, "")
	}
	return e.cType(t.Elem) + "[]"
}

// isArrayFlowExpr reports whether ex gives an array that must fill a variable of the
// enclosing scope. As a C statement expression, a block would give a pointer to a local
// that is dead by the time it is read. A literal may have elements that C cannot initialize.
func isArrayFlowExpr(ex hir.Expr) bool {
	if ex == nil || ex.ExprType() == nil || ex.ExprType().Kind != hir.TypeArray {
		return false
	}
	if hir.PlaceParent(ex) != nil {
		return hir.IsTemporary(ex)
	}
	switch x := ex.(type) {
	case *hir.IfExpr, *hir.SwitchExpr, *hir.BlockExpr, *hir.UnsafeExpr:
		return true
	case *hir.ArrayLitExpr:
		return !isBraceInit(x)
	case *hir.CallExpr, *hir.CoalesceExpr, *hir.TryExpr, *hir.CascadeExpr:
		return true
	}
	return false
}

// isArrayClone reports whether ex is `array.clone`, which C shows as an address.
func isArrayClone(ex hir.Expr) bool {
	x, ok := ex.(*hir.CollOpExpr)
	return ok && x.Op == hir.ValueClone && x.Type.Kind == hir.TypeArray
}

func (e *emitter) emitAssignValueExpr(dstVar string, val hir.Expr) {
	switch v := val.(type) {
	case *hir.SwitchExpr:
		e.emitSwitchStmt(v, dstVar, false)
	case *hir.IfExpr:
		e.emitIfStmt(v, dstVar, false)
	case *hir.CascadeExpr:
		e.emitCascadeStmt(v, dstVar, false)
	case *hir.UnsafeExpr:
		e.linef("{")
		e.indent++
		e.emitScopedBlock(v.Body, dstVar, false, false)
		e.indent--
		e.linef("}")
	case *hir.BlockExpr:
		e.linef("{")
		e.indent++
		e.emitScopedBlock(v.Block, dstVar, false, false)
		e.indent--
		e.linef("}")
	default:
		vt := val.ExprType()
		if vt != nil && vt.Kind == hir.TypeArray {
			if al, ok := val.(*hir.ArrayLitExpr); ok && !isBraceInit(al) {
				for i, el := range al.Elems {
					e.emitAssignValueExpr(fmt.Sprintf("%s[%d]", dstVar, i), el)
				}
			} else if ok {
				e.linef("memcpy(%s, (%s)%s, sizeof(%s));", dstVar, e.arrayLitCast(vt), e.emitArrayBraceInit(al), dstVar)
			} else {
				e.linef("memcpy(%s, %s, sizeof(%s));", dstVar, e.emitAddr(unwrapMove(val)), dstVar)
				if e.prog.NeedsDrop(vt) && e.isOwnedLocalLValue(val) {
					e.linef("memset(%s, 0, %s);", e.emitAddr(unwrapMove(val)), e.cSizeOfExpr(vt))
				}
			}
			return
		}
		e.linef("%s = %s;", dstVar, e.emitInitVal(vt, val))
	}
}

func (e *emitter) emitAssignStmt(s *hir.AssignStmt) {
	if fe, ok := s.LHS.(*hir.FieldExpr); ok && fe.IsBitField && fe.BitField != nil {
		e.emitBitFieldAssign(fe, s.Op, s.RHS)
		return
	}
	if pfe, ok := s.LHS.(*hir.PtrFieldExpr); ok && pfe.IsBitField && pfe.BitField != nil {
		e.emitPtrBitFieldAssign(pfe, s.Op, s.RHS)
		return
	}

	lt := s.LHS.ExprType()

	// Fixed-array assignment via memcpy.
	if lt != nil && lt.Kind == hir.TypeArray && s.Op == hir.AssignEq {
		lhsPtr := e.emitMutAddr(s.LHS)
		szExpr := e.cSizeOfExpr(lt)
		drops := e.prog.NeedsDrop(lt)
		al, isLit := s.RHS.(*hir.ArrayLitExpr)
		if isLit && !drops && isBraceInit(al) {
			e.linef("memcpy(%s, (const %s)%s, %s);", lhsPtr, e.arrayLitCast(lt), e.emitArrayBraceInit(al), szExpr)
			return
		}
		src := ""
		if drops || isArrayFlowExpr(s.RHS) {
			// a temp, as the value may read the array that is assigned
			src = e.nextTemp("arr")
			if isLit && isBraceInit(al) {
				e.linef("%s = %s;", e.cDecl(lt, src), e.emitArrayBraceInit(al))
			} else {
				e.linef("%s = {0};", e.cDecl(lt, src))
				e.emitAssignValueExpr(src, s.RHS)
			}
		} else {
			src = e.emitAddr(s.RHS)
		}
		if drops {
			e.linef("%s((%s)%s);", e.dropFuncName(lt), e.cDeclarator(lt, "*", ""), lhsPtr)
		}
		e.linef("memcpy(%s, %s, %s);", lhsPtr, src, szExpr)
		return
	}

	// Assigning into a NeedsDrop lvalue: evaluate RHS into temp FIRST, then drop old slot, then store.
	if s.Op == hir.AssignEq && lt != nil && e.prog.NeedsDrop(lt) && lt.Kind != hir.TypeArray {
		tmp := e.nextTemp("mv")
		switch rhs := s.RHS.(type) {
		case *hir.SwitchExpr:
			e.linef("%s = %s;", e.cDecl(lt, tmp), e.zeroInit(lt))
			e.emitSwitchStmt(rhs, tmp, false)
		case *hir.IfExpr:
			e.linef("%s = %s;", e.cDecl(lt, tmp), e.zeroInit(lt))
			e.emitIfStmt(rhs, tmp, false)
		default:
			e.linef("%s = %s;", e.cDecl(lt, tmp), e.emitInitVal(lt, s.RHS))
		}
		slotPtr := e.nextTemp("slot")
		e.linef("%s = %s;", e.cDeclarator(lt, "*"+slotPtr, ""), e.emitMutAddr(s.LHS))
		e.linef("%s(%s);", e.dropFuncName(lt), slotPtr)
		e.linef("*%s = %s;", slotPtr, tmp)
		return
	}

	lhs := e.emitMutLValue(s.LHS)
	if s.Op == hir.AssignEq {
		switch rhs := s.RHS.(type) {
		case *hir.SwitchExpr:
			e.emitSwitchStmt(rhs, lhs, false)
			return
		case *hir.IfExpr:
			e.emitIfStmt(rhs, lhs, false)
			return
		case *hir.CascadeExpr:
			e.emitCascadeStmt(rhs, lhs, false)
			return
		}
		rv := e.normCastExpr(lt, e.emitExpr(s.RHS), s.RHS.ExprType())
		if hasEffect(s.LHS) || (hasEffect(s.RHS) && !isFixedPlace(s.LHS)) {
			// the value comes before the place
			tmp := e.nextTemp("val")
			e.linef("%s = %s;", e.cDecl(lt, tmp), rv)
			rv = tmp
		}
		e.linef("%s = %s;", lhs, rv)
		return
	}

	// Compound assignment operators: evaluate addressable LHS once (preserving
	// single evaluation of index expressions, bounds checks, and null checks).
	switch lhsNode := s.LHS.(type) {
	case *hir.IndexExpr:
		if lhsNode.Target.ExprType() != nil && lhsNode.Target.ExprType().Kind == hir.TypeVec {
			break
		}
		slotPtr := e.nextTemp("slot")
		e.linef("%s = %s;", e.cDeclarator(lt, "*"+slotPtr, ""), e.emitMutAddr(lhsNode))
		lhs = "(*" + slotPtr + ")"
	case *hir.PtrFieldExpr:
		slotPtr := e.nextTemp("slot")
		e.linef("%s = %s;", e.cDeclarator(lt, "*"+slotPtr, ""), e.emitMutAddr(lhsNode))
		lhs = "(*" + slotPtr + ")"
	case *hir.UnaryExpr:
		if lhsNode.Op == hir.UnaryDeref {
			slotPtr := e.nextTemp("slot")
			e.linef("%s = %s;", e.cDeclarator(lt, "*"+slotPtr, ""), e.emitMutAddr(lhsNode))
			lhs = "(*" + slotPtr + ")"
		}
	}
	rhs := e.emitExpr(s.RHS)
	binOp := assignToBinary(s.Op)
	res := e.emitBinaryStrAt(binOp, lt, lhs, rhs, lt, s.RHS.ExprType(), s.Span)
	e.linef("%s = %s;", lhs, res)
}

func (e *emitter) emitBitFieldAssign(fe *hir.FieldExpr, op hir.AssignOp, rhs hir.Expr) {
	bsType := fe.Target.ExprType()
	bsName := bsType.Name
	bf := fe.BitField
	fType := bf.Type
	rhsStr := e.emitExpr(rhs)

	var targetRef string
	switch fe.Target.(type) {
	case *hir.IdentExpr, *hir.FieldExpr:
		targetRef = e.emitMutLValue(fe.Target)
	default:
		ptr := e.nextTemp("bf")
		e.linef("%s* %s = %s;", bsName, ptr, e.emitMutAddr(fe.Target))
		targetRef = "(*" + ptr + ")"
	}

	valExpr := rhsStr
	if op != hir.AssignEq {
		cur := fmt.Sprintf("%s_get_%s(%s)", bsName, bf.Name, targetRef)
		valExpr = e.emitBinaryStr(assignToBinary(op), fType, cur, rhsStr, fType, rhs.ExprType())
	} else {
		valExpr = e.normCastExpr(fType, valExpr, rhs.ExprType())
	}
	e.linef("%s = %s_set_%s(%s, %s);", targetRef, bsName, bf.Name, targetRef, valExpr)
}

func (e *emitter) emitPtrBitFieldAssign(pfe *hir.PtrFieldExpr, op hir.AssignOp, rhs hir.Expr) {
	bsType := pfe.Ptr.ExprType().Elem
	bsName := bsType.Name
	bf := pfe.BitField
	fType := bf.Type
	ptr := e.nextTemp("pbf")
	if e.debug {
		e.linef("%s* %s = (%s*)slc_check_nonnull_mut((void*)(%s), \"null pointer bitfield write\", %s);", bsName, ptr, bsName, e.emitExpr(pfe.Ptr), e.cLocArgs(pfe.Span))
	} else {
		e.linef("%s* %s = %s;", bsName, ptr, e.emitExpr(pfe.Ptr))
	}
	rhsStr := e.emitExpr(rhs)
	valExpr := rhsStr
	if op != hir.AssignEq {
		cur := fmt.Sprintf("%s_get_%s(*%s)", bsName, bf.Name, ptr)
		valExpr = e.emitBinaryStr(assignToBinary(op), fType, cur, rhsStr, fType, rhs.ExprType())
	} else {
		valExpr = e.normCastExpr(fType, valExpr, rhs.ExprType())
	}
	e.linef("*%s = %s_set_%s(*%s, %s);", ptr, bsName, bf.Name, ptr, valExpr)
}

func assignToBinary(op hir.AssignOp) hir.BinaryOp {
	switch op {
	case hir.AssignPlusEq:
		return hir.BinAdd
	case hir.AssignMinusEq:
		return hir.BinSub
	case hir.AssignPipeEq:
		return hir.BinBitOr
	case hir.AssignAmpEq:
		return hir.BinBitAnd
	case hir.AssignCaretEq:
		return hir.BinBitXor
	case hir.AssignShlEq:
		return hir.BinShl
	case hir.AssignShrEq:
		return hir.BinShr
	default:
		return hir.BinAdd
	}
}

func (e *emitter) emitExprStmt(ex hir.Expr) {
	if ex == nil {
		return
	}
	switch v := ex.(type) {
	case *hir.SwitchExpr:
		e.emitSwitchStmt(v, "", false)
	case *hir.IfExpr:
		e.emitIfStmt(v, "", false)
	case *hir.CascadeExpr:
		e.emitCascadeStmt(v, "", false)
	case *hir.UnsafeExpr:
		e.linef("{")
		e.indent++
		e.emitScopedBlock(v.Body, "", false, false)
		e.indent--
		e.linef("}")
	case *hir.BlockExpr:
		e.linef("{")
		e.indent++
		e.emitScopedBlock(v.Block, "", false, false)
		e.indent--
		e.linef("}")
	case *hir.AsmExpr:
		e.emitAsmStmt(v)
	default:
		s := e.emitExpr(ex)
		if s != "" {
			if ex.ExprType() != nil && e.prog.NeedsDrop(ex.ExprType()) && e.isOwnedRValue(ex) && ex.ExprType().Kind != hir.TypeArray {
				tmp := e.nextTemp("drop")
				e.linef("%s = %s;", e.cDecl(ex.ExprType(), tmp), s)
				e.linef("%s(&%s);", e.dropFuncName(ex.ExprType()), tmp)
			} else {
				e.linef("%s;", s)
			}
		}
	}
}

func (e *emitter) emitIfStmt(ie *hir.IfExpr, dstVar string, isReturn bool) {
	cond := e.emitCond(ie.Cond)
	e.linef("if (%s) {", cond)
	e.indent++
	e.emitScopedBlock(ie.Then, dstVar, isReturn, false)
	e.indent--
	if ie.Else == nil {
		e.linef("}")
		return
	}
	switch el := ie.Else.(type) {
	case *hir.IfExpr:
		e.writeElseIf(el, dstVar, isReturn)
	case *hir.BlockExpr:
		e.linef("} else {")
		e.indent++
		e.emitScopedBlock(el.Block, dstVar, isReturn, false)
		e.indent--
		e.linef("}")
	default:
		e.linef("} else {")
		e.indent++
		if isReturn {
			e.emitReturnExpr(el)
		} else if dstVar != "" {
			e.emitAssignValueExpr(dstVar, el)
		} else {
			e.emitExprStmt(el)
		}
		e.indent--
		e.linef("}")
	}
}

func (e *emitter) writeElseIf(ie *hir.IfExpr, dstVar string, isReturn bool) {
	cond := e.emitCond(ie.Cond)
	e.linef("} else if (%s) {", cond)
	e.indent++
	e.emitScopedBlock(ie.Then, dstVar, isReturn, false)
	e.indent--
	if ie.Else == nil {
		e.linef("}")
		return
	}
	switch el := ie.Else.(type) {
	case *hir.IfExpr:
		e.writeElseIf(el, dstVar, isReturn)
	case *hir.BlockExpr:
		e.linef("} else {")
		e.indent++
		e.emitScopedBlock(el.Block, dstVar, isReturn, false)
		e.indent--
		e.linef("}")
	default:
		e.linef("} else {")
		e.indent++
		if isReturn {
			e.emitReturnExpr(el)
		} else if dstVar != "" {
			e.emitAssignValueExpr(dstVar, el)
		} else {
			e.emitExprStmt(el)
		}
		e.indent--
		e.linef("}")
	}
}

// --- Type Collection & Formatting ---

func (e *emitter) collectProgramTypes() {
	for _, cname := range e.prog.ConstOrder {
		cd := e.prog.Consts[cname]
		if cd == nil {
			continue
		}
		e.registerType(cd.Type)
		e.collectExpr(cd.Value)
	}
	for _, sname := range e.prog.StructOrder {
		sd := e.prog.Structs[sname]
		if sd == nil {
			continue
		}
		for _, fname := range sd.Order {
			e.registerType(sd.Fields[fname].Type)
		}
		if e.prog.NeedsDrop(hir.StructType(sd.Name)) {
			e.registerDrop(hir.StructType(sd.Name))
		}
	}
	for _, ename := range e.prog.EnumOrder {
		ed := e.prog.Enums[ename]
		if ed == nil || !ed.HasPayloads {
			continue
		}
		for _, v := range ed.Variants {
			for _, pt := range v.Payloads {
				e.registerType(pt)
			}
		}
		if e.prog.NeedsDrop(hir.EnumType(ed.Name)) {
			e.registerDrop(hir.EnumType(ed.Name))
		}
	}
	for _, bsName := range e.prog.BitStructOrder {
		bs := e.prog.BitStructs[bsName]
		if bs != nil {
			e.registerType(bs.UnderlyingType)
		}
	}
	for _, ename := range e.prog.ExternOrder {
		sig := e.prog.ExternFuncs[ename]
		if sig == nil {
			continue
		}
		e.registerType(sig.ReturnType)
		for _, p := range sig.Params {
			e.registerType(p.Type)
		}
	}
	// Always ensure slc_slice_u8 exists because String.as_bytes / Str.as_bytes return it.
	e.registerType(hir.SliceType(hir.IntType(8, false), false))

	for _, fn := range e.prog.Funcs {
		e.registerType(fn.ReturnType)
		for _, p := range fn.Params {
			e.registerType(p.Type)
		}
		e.collectBlock(fn.Body)
	}
}

func (e *emitter) registerType(t *hir.Type) {
	if t == nil {
		return
	}
	switch t.Kind {
	case hir.TypeVec:
		m := typeMangle(t.Elem) + fmt.Sprintf("_%d", t.Len)
		if _, ok := e.usedVecs[m]; !ok {
			e.usedVecs[m] = vecKey{mangle: m, typ: t}
			e.vecOrder = append(e.vecOrder, m)
			e.registerType(t.Elem)
		}
	case hir.TypeSlice:
		m := sliceTypeName(t)
		if _, ok := e.usedSlices[m]; !ok {
			e.usedSlices[m] = sliceKey{mangle: m, typ: t}
			e.sliceOrder = append(e.sliceOrder, m)
			e.registerType(t.Elem)
		}
	case hir.TypeTuple:
		m := tupleTypeName(t)
		if _, ok := e.usedTuples[m]; !ok {
			e.usedTuples[m] = tupleKey{mangle: m, typ: t}
			e.tupleOrder = append(e.tupleOrder, m)
			for _, el := range t.Elems {
				e.registerType(el)
			}
			if e.prog.NeedsDrop(t) {
				e.registerDrop(t)
			}
		}
	case hir.TypeUnion:
		m := unionTypeName(t)
		if _, ok := e.usedUnions[m]; !ok {
			e.usedUnions[m] = unionKey{mangle: m, typ: t}
			e.unionOrder = append(e.unionOrder, m)
			for _, mem := range t.Members {
				if mem.Kind == hir.TypeNone {
					continue
				}
				e.registerType(mem)
			}
			if e.prog.NeedsDrop(t) {
				e.registerDrop(t)
				for _, mem := range t.Members {
					if mem.Kind != hir.TypeNone && e.prog.NeedsDrop(mem) {
						e.registerDrop(mem)
					}
				}
			}
		}
	case hir.TypeList:
		m := listTypeName(t)
		if _, ok := e.usedLists[m]; !ok {
			e.usedLists[m] = listKey{mangle: m, typ: t}
			e.listOrder = append(e.listOrder, m)
			e.registerType(t.Elem)
			e.registerType(hir.OptionType(t.Elem))
			e.registerType(hir.SliceType(t.Elem, false))
			e.registerDrop(t)
		}
	case hir.TypeMap:
		m := mapTypeName(t)
		if _, ok := e.usedMaps[m]; !ok {
			e.usedMaps[m] = mapKey{mangle: m, typ: t}
			e.mapOrder = append(e.mapOrder, m)
			e.registerType(t.Key)
			e.registerType(t.Val)
			e.registerType(hir.OptionType(t.Val))
			e.registerDrop(t)
		}
	case hir.TypeString:
		e.registerDrop(t)
	case hir.TypeArray:
		e.registerType(t.Elem)
		if e.prog.NeedsDrop(t) {
			e.registerDrop(t)
		}
	case hir.TypePtr:
		e.registerType(t.Elem)
	case hir.TypeOwn:
		e.registerType(t.Elem)
		e.registerDrop(t)
	case hir.TypeFn:
		for _, p := range t.FnParams {
			e.registerType(p)
		}
		e.registerType(t.FnReturn)
	case hir.TypeStruct, hir.TypeEnum:
		if e.prog.NeedsDrop(t) {
			e.registerDrop(t)
		}
	}
}

func (e *emitter) registerDrop(t *hir.Type) {
	if t == nil || !e.prog.NeedsDrop(t) {
		return
	}
	m := typeMangle(t)
	if _, ok := e.usedDrops[m]; ok {
		return
	}
	e.usedDrops[m] = dropKey{mangle: m, typ: t}
	e.dropOrder = append(e.dropOrder, m)
	switch t.Kind {
	case hir.TypeOwn, hir.TypeList, hir.TypeArray:
		e.registerDrop(t.Elem)
	case hir.TypeUnion:
		for _, mem := range t.Members {
			if mem.Kind != hir.TypeNone {
				e.registerDrop(mem)
			}
		}
	case hir.TypeMap:
		e.registerDrop(t.Key)
		e.registerDrop(t.Val)
	case hir.TypeTuple:
		for _, el := range t.Elems {
			e.registerDrop(el)
		}
	case hir.TypeStruct:
		if sd := e.prog.Structs[t.Name]; sd != nil {
			for _, fn := range sd.Order {
				e.registerDrop(sd.Fields[fn].Type)
			}
		}
	case hir.TypeEnum:
		if ed := e.prog.Enums[t.Name]; ed != nil && ed.HasPayloads {
			for _, v := range ed.Variants {
				for _, pt := range v.Payloads {
					e.registerDrop(pt)
				}
			}
		}
	}
}

func (e *emitter) registerAlu(op string, t *hir.Type) string {
	m := op + "_" + typeMangle(t)
	if _, ok := e.usedAlu[m]; !ok {
		e.usedAlu[m] = aluKey{mangle: m, op: op, typ: t}
		e.aluOrder = append(e.aluOrder, m)
	}
	return "slc_alu_" + m
}

func (e *emitter) registerSat(op string, t *hir.Type) string {
	name := fmt.Sprintf("slc_sat_%s_%s", op, typeMangle(t))
	if _, ok := e.usedSat[name]; !ok {
		e.usedSat[name] = satKey{name: name, op: op, typ: t}
		e.satOrder = append(e.satOrder, name)
	}
	return name
}

func (e *emitter) registerBitOp(op string, t *hir.Type) string {
	name := fmt.Sprintf("slc_%s_%s", op, typeMangle(t))
	if _, ok := e.usedBitOps[name]; !ok {
		e.usedBitOps[name] = bitOpKey{name: name, op: op, typ: t}
		e.bitOpOrder = append(e.bitOpOrder, name)
	}
	return name
}

func (e *emitter) registerBitcast(src, dst *hir.Type) string {
	name := fmt.Sprintf("slc_bitcast_%s_to_%s", typeMangle(src), typeMangle(dst))
	if _, ok := e.usedBitcasts[name]; !ok {
		e.usedBitcasts[name] = bitcastKey{name: name, src: src, dst: dst}
		e.bitcastOrder = append(e.bitcastOrder, name)
	}
	return name
}

func (e *emitter) registerSwizzle(t *hir.Type) string {
	m := typeMangle(t.Elem) + fmt.Sprintf("_%d", t.Len)
	if _, ok := e.usedSwizzle[m]; !ok {
		e.usedSwizzle[m] = vecKey{mangle: m, typ: t}
		e.swizzleOrder = append(e.swizzleOrder, m)
	}
	return "slc_vec_" + m + "_swizzle_dyn"
}

func (e *emitter) collectBlock(blk *hir.Block) {
	if blk == nil {
		return
	}
	for _, st := range blk.Stmts {
		e.collectStmt(st)
	}
	e.collectExpr(blk.TailExpr)
}

func (e *emitter) collectStmt(st hir.Stmt) {
	switch s := st.(type) {
	case *hir.LetStmt:
		e.registerType(s.Type)
		e.collectExpr(s.Init)
	case *hir.LetTupleStmt:
		for _, t := range s.Types {
			e.registerType(t)
		}
		e.collectExpr(s.Init)
	case *hir.ReturnStmt:
		e.collectExpr(s.Value)
	case *hir.BecomeStmt:
		e.collectExpr(s.Call)
	case *hir.WhileStmt:
		e.collectExpr(s.Cond)
		e.collectBlock(s.Body)
	case *hir.DeferStmt:
		e.collectBlock(s.Body)
	case *hir.ForInStmt:
		e.registerType(s.ValType)
		e.collectExpr(s.Lo)
		e.collectExpr(s.Hi)
		e.collectExpr(s.Coll)
		e.collectBlock(s.Body)
	case *hir.ForClauseStmt:
		if s.Init != nil {
			e.collectStmt(s.Init)
		}
		e.collectExpr(s.Cond)
		if s.Post != nil {
			e.collectStmt(s.Post)
		}
		e.collectBlock(s.Body)
	case *hir.AssignStmt:
		e.collectExpr(s.LHS)
		e.collectExpr(s.RHS)
	case *hir.ExprStmt:
		e.collectExpr(s.Expr)
	}
}

func (e *emitter) collectExpr(ex hir.Expr) {
	if ex == nil {
		return
	}
	e.registerType(ex.ExprType())
	switch x := ex.(type) {
	case *hir.UnionWrapExpr:
		e.collectExpr(x.Value)
	case *hir.ViewProjExpr:
		e.collectExpr(x.Target)
	case *hir.ClosureExpr:
		if x.EnvStructName != "" {
			e.registerType(hir.StructType(x.EnvStructName))
		}
	case *hir.TypeTestExpr:
		e.registerType(x.TargetType)
		e.collectExpr(x.Value)
	case *hir.NarrowMemberExpr:
		e.collectExpr(x.Base)
	case *hir.UnionSubsetExpr:
		e.registerType(x.OrigType)
		e.collectExpr(x.Base)
	case *hir.CoalesceExpr:
		e.collectExpr(x.Left)
		e.collectExpr(x.Right)
	case *hir.TryExpr:
		e.registerType(x.Type)
		e.registerType(x.OrigType)
		e.registerType(x.ReturnType)
		e.collectExpr(x.Expr)
	case *hir.DivergeExpr:
		if x.Stmt != nil {
			e.collectStmt(x.Stmt)
		}
	case *hir.FStringExpr:
		for _, p := range x.Parts {
			if p.IsExpr {
				e.collectExpr(p.Expr)
			}
		}
	case *hir.MoveExpr:
		e.collectExpr(x.Value)
	case *hir.EnumCtorExpr:
		for _, a := range x.Args {
			e.collectExpr(a)
		}
	case *hir.UnaryExpr:
		e.collectExpr(x.Operand)
	case *hir.BinaryExpr:
		e.collectExpr(x.Left)
		e.collectExpr(x.Right)
	case *hir.CallExpr:
		e.collectExpr(x.Callee)
		e.collectExpr(x.Receiver)
		if x.SpawnResult != nil {
			e.registerDrop(x.SpawnResult)
			e.registerDrop(x.Type)
		}
		for _, a := range x.Args {
			e.collectExpr(a)
		}
	case *hir.BuiltinExpr:
		for _, a := range x.Args {
			e.collectExpr(a)
		}
		switch x.Name {
		case "alu_add":
			if len(x.Args) > 0 {
				e.registerAlu("add", x.Args[0].ExprType())
			}
		case "alu_sub":
			if len(x.Args) > 0 {
				e.registerAlu("sub", x.Args[0].ExprType())
			}
		case "sat_add":
			if len(x.Args) > 0 {
				e.registerSat("add", x.Args[0].ExprType())
			}
		case "sat_sub":
			if len(x.Args) > 0 {
				e.registerSat("sub", x.Args[0].ExprType())
			}
		case "rol", "ror", "rcl", "rcr", "clz", "popcnt", "rev":
			if len(x.Args) > 0 {
				e.registerBitOp(x.Name, x.Args[0].ExprType())
			}
		case "bitcast":
			e.registerType(x.TypeArg)
			if len(x.Args) == 1 && !bothPtrLike(x.Args[0].ExprType(), x.TypeArg) && !ptrIntPair(x.Args[0].ExprType(), x.TypeArg) {
				e.registerBitcast(x.Args[0].ExprType(), x.TypeArg)
			}
		}
	case *hir.ConvertExpr:
		e.collectExpr(x.Src)
		e.registerType(x.TargetType)
		if x.Kind == hir.ConvertBitcast {
			st := x.Src.ExprType()
			dt := x.TargetType
			if !bothPtrLike(st, dt) && !ptrIntPair(st, dt) && !(st != nil && dt != nil && st.Kind == hir.TypeInt && dt.Kind == hir.TypeInt) {
				e.registerBitcast(st, dt)
			}
		}
	case *hir.VecOpExpr:
		e.collectExpr(x.Receiver)
		for _, a := range x.Args {
			e.collectExpr(a)
		}
		e.registerType(x.Type)
		regOp := func(kind string, vt *hir.Type) {
			if vt == nil || vt.Kind != hir.TypeVec {
				return
			}
			m := typeMangle(vt.Elem) + fmt.Sprintf("_%d", vt.Len)
			e.registerType(vt)
			e.registerType(hir.VecMaskType(vt))
			e.registerType(hir.VecBitsType(vt))
			e.usedVecOps[kind+":"+m] = vecKey{mangle: m, typ: vt}
		}
		switch x.Op {
		case hir.VecSwizzleDyn:
			e.registerSwizzle(x.Type)
		case hir.VecNew:
			regOp("new", x.Type)
		case hir.VecEq, hir.VecNe, hir.VecLt, hir.VecLe, hir.VecGt, hir.VecGe:
			if x.Receiver != nil {
				regOp("cmp", x.Receiver.ExprType())
			}
		case hir.VecSelect:
			regOp("select", x.Type)
		case hir.VecMin, hir.VecMax, hir.VecClamp:
			regOp("minmax", x.Type)
		case hir.VecAbs:
			regOp("abs", x.Type)
		case hir.VecAny, hir.VecAll, hir.VecBitmask:
			if x.Receiver != nil {
				regOp("mask", x.Receiver.ExprType())
			}
		case hir.VecPackU16Sat:
			if x.Receiver != nil {
				regOp("pack_u16", x.Receiver.ExprType())
			}
		case hir.VecPackI16Sat:
			if x.Receiver != nil {
				regOp("pack_i16", x.Receiver.ExprType())
			}
		case hir.VecPackU8Sat:
			if x.Receiver != nil {
				regOp("pack_u8", x.Receiver.ExprType())
			}
		case hir.VecPackI8Sat:
			if x.Receiver != nil {
				regOp("pack_i8", x.Receiver.ExprType())
			}
		case hir.VecWidenLo, hir.VecWidenHi:
			if x.Receiver != nil {
				regOp("widen", x.Receiver.ExprType())
			}
		}
	case *hir.CollOpExpr:
		e.registerType(x.TargetType)
		e.collectExpr(x.Receiver)
		for _, a := range x.Args {
			e.collectExpr(a)
		}
	case *hir.StringOpExpr:
		e.collectExpr(x.Receiver)
		for _, a := range x.Args {
			e.collectExpr(a)
		}
	case *hir.EndianMemOpExpr:
		e.collectExpr(x.Receiver)
		for _, a := range x.Args {
			e.collectExpr(a)
		}
	case *hir.MathOpExpr:
		for _, a := range x.Args {
			e.collectExpr(a)
		}
	case *hir.OsOpExpr:
		for _, a := range x.Args {
			e.collectExpr(a)
		}
		if x.Op == hir.OsReadFile {
			e.usedOsRead = true
			e.registerType(hir.OptionType(hir.StringType()))
		} else if x.Op == hir.OsExecArgs {
			e.usedOsExecArg = true
			e.registerType(hir.ListType(hir.StringType()))
		} else if x.Op == hir.OsListDir {
			e.usedOsListDir = true
			e.registerType(hir.ListType(hir.StringType()))
			e.registerType(hir.OptionType(hir.ListType(hir.StringType())))
		}
	case *hir.FieldExpr:
		e.collectExpr(x.Target)
	case *hir.PtrFieldExpr:
		e.collectExpr(x.Ptr)
	case *hir.IndexExpr:
		e.collectExpr(x.Target)
		e.collectExpr(x.Index)
	case *hir.SliceRangeExpr:
		e.collectExpr(x.Target)
		e.collectExpr(x.Lo)
		e.collectExpr(x.Hi)
	case *hir.TupleLitExpr:
		for _, el := range x.Elems {
			e.collectExpr(el)
		}
	case *hir.TupleIndexExpr:
		e.collectExpr(x.Target)
	case *hir.CascadeExpr:
		e.collectExpr(x.Target)
		for _, st := range x.Steps {
			if st.Index != nil {
				e.collectExpr(st.Index.Index)
			}
			if st.Call != nil {
				e.collectExpr(st.Call)
			}
			e.collectExpr(st.Value)
		}
	case *hir.StructLitExpr:
		for _, f := range x.Fields {
			e.collectExpr(f.Value)
		}
	case *hir.ArrayLitExpr:
		for _, el := range x.Elems {
			e.collectExpr(el)
		}
	case *hir.BlockExpr:
		e.collectBlock(x.Block)
	case *hir.IfExpr:
		e.collectExpr(x.Cond)
		e.collectBlock(x.Then)
		e.collectExpr(x.Else)
	case *hir.SwitchExpr:
		e.registerType(x.UnionScrutOrigType)
		e.collectExpr(x.Scrutinee)
		for _, arm := range x.Arms {
			for _, it := range arm.Items {
				e.collectExpr(it.Cond)
				for _, b := range it.Bindings {
					e.registerType(b.Type)
				}
			}
			e.collectBlock(arm.Body)
		}
	case *hir.UnsafeExpr:
		e.collectBlock(x.Body)
	case *hir.ScopeExpr:
		e.collectBlock(x.Body)
	case *hir.AsmExpr:
		for _, op := range x.Operands {
			e.collectExpr(op.Expr)
		}
	}
}

func bothPtrLike(a, b *hir.Type) bool {
	return isPtrLike(a) && isPtrLike(b)
}

func isPtrLike(t *hir.Type) bool {
	return t != nil && (t.Kind == hir.TypePtr || t.Kind == hir.TypeOwn)
}

func ptrIntPair(a, b *hir.Type) bool {
	return (isPtrLike(a) && b != nil && b.Kind == hir.TypeInt) ||
		(isPtrLike(b) && a != nil && a.Kind == hir.TypeInt)
}

func (e *emitter) cType(t *hir.Type) string {
	return e.cDeclarator(t, "", "")
}

func (e *emitter) cSizeOfExpr(t *hir.Type) string {
	if t != nil && t.Kind == hir.TypeArray {
		return fmt.Sprintf("(%dULL * %s)", t.Len, e.cSizeOfExpr(t.Elem))
	}
	return fmt.Sprintf("sizeof(%s)", e.cType(t))
}

func (e *emitter) cDecl(t *hir.Type, name string) string {
	return e.cDeclarator(t, name, "")
}

func (e *emitter) cDeclarator(t *hir.Type, inner string, quals string) string {
	if t == nil {
		if inner == "" {
			return "void"
		}
		return "void " + quals + inner
	}
	switch t.Kind {
	case hir.TypeArray:
		// A pointer to an array has its star in parentheses, and `const` belongs to
		// the innermost element: `const T (*p)[N]`.
		decl := inner
		if strings.HasSuffix(quals, "*") {
			decl = "*" + decl
			quals = strings.TrimSuffix(quals, "*")
		}
		if rest, ok := strings.CutPrefix(decl, "const *"); ok {
			decl = "*" + rest
			quals = "const "
		}
		if strings.HasPrefix(decl, "*") {
			decl = "(" + decl + ")"
		}
		return e.cDeclarator(t.Elem, fmt.Sprintf("%s[%d]", decl, t.Len), quals)
	case hir.TypePtr:
		subQual := "*"
		if !t.Mutable {
			subQual = "const *"
		}
		if inner != "" {
			return e.cDeclarator(t.Elem, subQual+quals+inner, "")
		}
		if t.Mutable {
			return e.cDeclarator(t.Elem, "*", "")
		}
		if t.Elem != nil && t.Elem.Kind == hir.TypeArray {
			return e.cDeclarator(t.Elem, "*", "const ")
		}
		return e.cDeclarator(t.Elem, "", "const ") + "*"
	case hir.TypeOwn:
		if inner != "" {
			return e.cDeclarator(t.Elem, "*"+quals+inner, "")
		}
		if t.Elem != nil && t.Elem.Kind == hir.TypeArray {
			return e.cDeclarator(t.Elem, "*", "")
		}
		return e.cDeclarator(t.Elem, "", "") + "*"
	}

	base := e.cBaseType(t)
	if quals != "" {
		if strings.HasPrefix(quals, "const ") && strings.HasSuffix(quals, "*") {
			if inner == "" {
				return "const " + base + "*"
			}
			return "const " + base + "* " + inner
		}
		if inner == "" {
			return quals + base
		}
		return quals + base + " " + inner
	}
	if inner == "" {
		return base
	}
	return base + " " + inner
}

func (e *emitter) cBaseType(t *hir.Type) string {
	switch t.Kind {
	case hir.TypeFn:
		// a type name, unlike the plain declarator of a pointer to a function
		params := make([]string, len(t.FnParams))
		for i, p := range t.FnParams {
			if t.FnAbi == "extern" {
				params[i] = e.cType(p)
			} else {
				params[i] = e.cParamDecl(&hir.ParamDef{Type: p, Mode: t.FnModes[i]})
			}
		}
		if len(params) == 0 {
			params = []string{"void"}
		}
		return "__typeof__(" + e.valDecl(t.FnReturn, "(*)("+strings.Join(params, ", ")+")") + ")"
	case hir.TypeVoid, hir.TypeError:
		return "void"
	case hir.TypeBool:
		return "bool"
	case hir.TypeString:
		return "slc_string"
	case hir.TypeStr:
		return "slc_str"
	case hir.TypeInt:
		if t.IsUsize {
			return "size_t"
		}
		if t.IsIsize {
			return "ptrdiff_t"
		}
		if t.Signed {
			switch {
			case t.Width <= 8:
				return "int8_t"
			case t.Width <= 16:
				return "int16_t"
			case t.Width <= 32:
				return "int32_t"
			default:
				return "int64_t"
			}
		}
		switch {
		case t.Width <= 8:
			return "uint8_t"
		case t.Width <= 16:
			return "uint16_t"
		case t.Width <= 32:
			return "uint32_t"
		default:
			return "uint64_t"
		}
	case hir.TypeFloat:
		if t.Width == 32 {
			return "float"
		}
		return "double"
	case hir.TypeEndian:
		return "slc_" + t.String()
	case hir.TypeStruct, hir.TypeEnum, hir.TypeBitStruct:
		return t.Name
	case hir.TypeView:
		if vd := e.prog.Views[t.Name]; vd != nil {
			return vd.Target + "*"
		}
		return "void*"
	case hir.TypeSlice:
		return sliceTypeName(t)
	case hir.TypeTuple:
		return tupleTypeName(t)
	case hir.TypeNone:
		return "uint8_t"
	case hir.TypeUnion:
		return unionTypeName(t)
	case hir.TypeList:
		return listTypeName(t)
	case hir.TypeMap:
		return mapTypeName(t)
	case hir.TypeVec:
		return fmt.Sprintf("slc_vec_%s_%d", typeMangle(t.Elem), t.Len)
	default:
		return "void"
	}
}

func (e *emitter) isReadByPtr(t *hir.Type) bool {
	if t == nil {
		return false
	}
	switch t.Kind {
	case hir.TypeStruct, hir.TypeList, hir.TypeMap, hir.TypeString:
		return true
	case hir.TypeOwn:
		return false
	default:
		return e.prog.NeedsDrop(t)
	}
}

func (e *emitter) cParamDecl(p *hir.ParamDef) string {
	name := p.Name
	if p.IsSelf {
		name = "self"
	}
	cn := cIdent(name)
	t := p.Type
	if t == nil {
		return "void " + cn
	}
	if t.Kind == hir.TypeView {
		target := "void"
		if vd := e.prog.Views[t.Name]; vd != nil {
			target = vd.Target
		}
		if p.Mode == hir.ModeMut {
			return target + "* " + cn
		}
		return "const " + target + "* " + cn
	}
	if t.Kind == hir.TypeArray {
		if p.Mode == hir.ModeMut {
			return e.cDeclarator(t.Elem, "*"+cn, "")
		}
		if p.Mode == hir.ModeMove {
			return e.valDecl(t, cn)
		}
		return e.cDeclarator(t.Elem, cn, "const *")
	}
	if p.Mode == hir.ModeMut {
		return e.cDeclarator(t, "*"+cn, "")
	}
	if p.Mode == hir.ModeRead && e.isReadByPtr(t) {
		return e.cDeclarator(t, cn, "const *")
	}
	return e.cDecl(t, cn)
}

func (e *emitter) makeParamInfo(p *hir.ParamDef, name string) *localInfo {
	li := &localInfo{
		name:  name,
		cName: cIdent(name),
		typ:   p.Type,
	}
	if p.Type == nil {
		return li
	}
	switch {
	case p.Type.Kind == hir.TypeView:
		li.isPtrParam = true
		li.isView = true
		li.isConstPtr = (p.Mode != hir.ModeMut)
	case p.Type.Kind == hir.TypeArray && p.Mode == hir.ModeMove:
		li.cName += ".v"
		li.isOwned = e.prog.NeedsDrop(p.Type)
	case p.Type.Kind == hir.TypeArray:
		li.isPtrParam = true
		li.isArrayPtr = true
		li.isConstPtr = (p.Mode != hir.ModeMut)
	case p.Mode == hir.ModeMut:
		li.isPtrParam = true
		li.isConstPtr = false
	case p.Mode == hir.ModeRead && e.isReadByPtr(p.Type):
		li.isPtrParam = true
		li.isConstPtr = true
	case p.Mode == hir.ModeMove && e.prog.NeedsDrop(p.Type):
		li.isOwned = true
	}
	return li
}

func (e *emitter) containerBits(t *hir.Type) uint8 {
	if t == nil || t.Kind != hir.TypeInt {
		return 64
	}
	if t.IsUsize || t.IsIsize {
		return 64
	}
	switch {
	case t.Width <= 8:
		return 8
	case t.Width <= 16:
		return 16
	case t.Width <= 32:
		return 32
	default:
		return 64
	}
}

func (e *emitter) zeroInit(t *hir.Type) string {
	if t == nil {
		return "0"
	}
	switch t.Kind {
	case hir.TypeBool:
		return "false"
	case hir.TypeInt:
		return "0"
	case hir.TypeEnum:
		if ed := e.prog.Enums[t.Name]; ed != nil && ed.HasPayloads {
			return "{0}"
		}
		return "0"
	case hir.TypeFloat:
		return "0.0"
	case hir.TypePtr, hir.TypeOwn, hir.TypeView, hir.TypeFn:
		return "NULL"
	case hir.TypeUnion:
		if _, isNiche := t.IsNicheOwnNone(); isNiche {
			return "NULL"
		}
		return "{0}"
	case hir.TypeStruct, hir.TypeBitStruct, hir.TypeEndian, hir.TypeSlice, hir.TypeArray,
		hir.TypeTuple, hir.TypeList, hir.TypeMap, hir.TypeString, hir.TypeStr:
		return "{0}"
	case hir.TypeVec:
		return fmt.Sprintf("(%s)(0)", e.cType(t))
	default:
		return "0"
	}
}

func (e *emitter) normIntStr(t *hir.Type, expr string) string {
	if t == nil || t.Kind != hir.TypeInt {
		return expr
	}
	ct := e.cType(t)
	cb := e.containerBits(t)
	if t.Width > 0 && t.Width < cb {
		if t.Signed {
			return fmt.Sprintf("(%s)slc_sx((uint64_t)(%s), %dU)", ct, expr, t.Width)
		}
		return fmt.Sprintf("(%s)((uint64_t)(%s) & 0x%XULL)", ct, expr, pat.FullMask(t.Width))
	}
	return fmt.Sprintf("(%s)(%s)", ct, expr)
}

func (e *emitter) normCastExpr(dst *hir.Type, expr string, src *hir.Type) string {
	if dst == nil {
		return expr
	}
	if dst.Kind == hir.TypeInt {
		if src != nil && src.Kind == hir.TypePtr {
			return fmt.Sprintf("(%s)(uintptr_t)(%s)", e.cType(dst), expr)
		}
		if dst.Width > 0 && dst.Width < e.containerBits(dst) {
			return e.normIntStr(dst, expr)
		}
		return fmt.Sprintf("(%s)(%s)", e.cType(dst), expr)
	}
	if dst.Kind == hir.TypePtr && src != nil && src.Kind == hir.TypePtr && !dst.Equal(src) {
		return fmt.Sprintf("(%s)(%s)", e.cType(dst), expr)
	}
	return expr
}

func (e *emitter) dropFuncName(t *hir.Type) string {
	return "slc_drop_" + typeMangle(t)
}

func (e *emitter) takeFuncName(t *hir.Type) string {
	return "slc_take_" + typeMangle(t)
}

func sliceTypeName(t *hir.Type) string {
	if t.Mutable {
		return "slc_mslice_" + typeMangle(t.Elem)
	}
	return "slc_slice_" + typeMangle(t.Elem)
}

func tupleTypeName(t *hir.Type) string {
	return "slc_" + typeMangle(t)
}

func unionTypeName(t *hir.Type) string {
	return "slc_" + typeMangle(t)
}

func listTypeName(t *hir.Type) string {
	return "slc_" + typeMangle(t)
}

func mapTypeName(t *hir.Type) string {
	return "slc_" + typeMangle(t)
}

func typeMangle(t *hir.Type) string {
	if t == nil {
		return "void"
	}
	switch t.Kind {
	case hir.TypeVoid, hir.TypeNever:
		return "void"
	case hir.TypeBool:
		return "bool"
	case hir.TypeString:
		return "String"
	case hir.TypeStr:
		return "Str"
	case hir.TypeInt:
		if t.IsUsize {
			return "usize"
		}
		if t.IsIsize {
			return "isize"
		}
		if t.Signed {
			return fmt.Sprintf("i%d", t.Width)
		}
		return fmt.Sprintf("u%d", t.Width)
	case hir.TypeFloat:
		return fmt.Sprintf("f%d", t.Width)
	case hir.TypeEndian:
		return t.String()
	case hir.TypeArray:
		return fmt.Sprintf("arr%d_L%s_R", t.Len, typeMangle(t.Elem))
	case hir.TypeSlice:
		if t.Mutable {
			return fmt.Sprintf("mslice_L%s_R", typeMangle(t.Elem))
		}
		return fmt.Sprintf("slice_L%s_R", typeMangle(t.Elem))
	case hir.TypePtr:
		if t.Mutable {
			return fmt.Sprintf("ptrmut_L%s_R", typeMangle(t.Elem))
		}
		return fmt.Sprintf("ptrconst_L%s_R", typeMangle(t.Elem))
	case hir.TypeOwn:
		return fmt.Sprintf("own_L%s_R", typeMangle(t.Elem))
	case hir.TypeVec:
		return fmt.Sprintf("vec%d_L%s_R", t.Len, typeMangle(t.Elem))
	case hir.TypeTuple:
		parts := make([]string, len(t.Elems))
		for i, el := range t.Elems {
			parts[i] = typeMangle(el)
		}
		return fmt.Sprintf("tup%d_L%s_R", len(t.Elems), strings.Join(parts, "_C"))
	case hir.TypeNone:
		return "None"
	case hir.TypeUnion:
		parts := make([]string, len(t.Members))
		for i, m := range t.Members {
			parts[i] = typeMangle(m)
		}
		return fmt.Sprintf("union_L%s_R", strings.Join(parts, "_C"))
	case hir.TypeList:
		return fmt.Sprintf("list_L%s_R", typeMangle(t.Elem))
	case hir.TypeMap:
		return fmt.Sprintf("map_L%s_C%s_R", typeMangle(t.Key), typeMangle(t.Val))
	case hir.TypeFn:
		parts := make([]string, len(t.FnParams))
		for i, p := range t.FnParams {
			parts[i] = typeMangle(p)
			if t.FnModes[i] != hir.ModeRead {
				parts[i] = t.FnModes[i].String() + "_" + parts[i]
			}
		}
		return fmt.Sprintf("%sfn%d_L%s_R_ret_%s", t.FnAbi, len(t.FnParams), strings.Join(parts, "_C"), typeMangle(t.FnReturn))
	case hir.TypeStruct, hir.TypeEnum, hir.TypeBitStruct, hir.TypeView, hir.TypeTypeParam:
		return t.Name
	default:
		return "err"
	}
}

func formatInt64(v int64) string {
	if v == -9223372036854775808 {
		return "(-9223372036854775807LL - 1LL)"
	}
	return fmt.Sprintf("%dLL", v)
}
