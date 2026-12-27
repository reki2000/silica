package codegen

import (
	"fmt"
	"strings"

	"silica/internal/hir"
)

// threadRuntimeMark is in the C source of a program with threads.
const threadRuntimeMark = "// --- std.thread runtime ---"

// emitThreadDropForwardDecls declares the @drop functions of the types of `std.thread`,
// which the drop functions of the program call.
func (e *emitter) emitThreadDropForwardDecls() {
	for _, name := range []string{
		"slc_thread_drop", "slc_pipe_drop_sender", "slc_pipe_drop_receiver",
		"slc_latch_drop_sender", "slc_latch_drop_receiver",
	} {
		e.writef("static inline SLC_UNUSED void %s(void* p);\n", name)
	}
	e.buf.WriteByte('\n')
}

// emitThreadRuntime emits the C part of `std.thread`. The functions of Windows are declared
// here, because the macros of windows.h would change names of the program.
func (e *emitter) emitThreadRuntime() {
	e.buf.WriteString(threadRuntimeMark + `
#if defined(__wasm__)
#error "std.thread needs a target with threads"
#endif
#if defined(_WIN32)
#if !defined(_WINDOWS_)
__declspec(dllimport) void __stdcall AcquireSRWLockExclusive(void*);
__declspec(dllimport) void __stdcall ReleaseSRWLockExclusive(void*);
__declspec(dllimport) int __stdcall SleepConditionVariableSRW(void*, void*, unsigned long, unsigned long);
__declspec(dllimport) void __stdcall WakeAllConditionVariable(void*);
__declspec(dllimport) void* __stdcall CreateThread(void*, size_t, unsigned long(__stdcall*)(void*), void*, unsigned long, unsigned long*);
__declspec(dllimport) unsigned long __stdcall WaitForSingleObject(void*, unsigned long);
__declspec(dllimport) int __stdcall CloseHandle(void*);
#endif
typedef struct { void* lock; void* cond; } slc_mon;
static inline void slc_mon_init(slc_mon* m) { m->lock = NULL; m->cond = NULL; }
static inline void slc_mon_free(slc_mon* m) { (void)m; }
static inline void slc_mon_lock(slc_mon* m) { AcquireSRWLockExclusive((void*)&m->lock); }
static inline void slc_mon_unlock(slc_mon* m) { ReleaseSRWLockExclusive((void*)&m->lock); }
static inline void slc_mon_wait(slc_mon* m) { SleepConditionVariableSRW((void*)&m->cond, (void*)&m->lock, 0xFFFFFFFFUL, 0); }
static inline void slc_mon_wake(slc_mon* m) { WakeAllConditionVariable((void*)&m->cond); }
#else
#include <pthread.h>
typedef struct { pthread_mutex_t lock; pthread_cond_t cond; } slc_mon;
static inline void slc_mon_init(slc_mon* m) { pthread_mutex_init(&m->lock, NULL); pthread_cond_init(&m->cond, NULL); }
static inline void slc_mon_free(slc_mon* m) { pthread_cond_destroy(&m->cond); pthread_mutex_destroy(&m->lock); }
static inline void slc_mon_lock(slc_mon* m) { pthread_mutex_lock(&m->lock); }
static inline void slc_mon_unlock(slc_mon* m) { pthread_mutex_unlock(&m->lock); }
static inline void slc_mon_wait(slc_mon* m) { pthread_cond_wait(&m->cond, &m->lock); }
static inline void slc_mon_wake(slc_mon* m) { pthread_cond_broadcast(&m->cond); }
#endif

// How often a waiting thread looks again before it sleeps.
#ifndef SLC_THREAD_SPIN
#define SLC_THREAD_SPIN 2000
#endif
static inline void slc_cpu_relax(void) {
#if defined(__x86_64__) || defined(__i386__)
    __builtin_ia32_pause();
#elif defined(__aarch64__) || defined(__arm__)
    __asm__ volatile("yield");
#endif
}
static SLC_UNUSED void* slc_thread_alloc(size_t n) {
    void* p = calloc(1, n);
    if (p == NULL) { fprintf(stderr, "silica panic: out of memory in std.thread\n"); abort(); }
    return p;
}

// A thread and, behind it, its arguments and its result.
typedef struct {
    void (*body)(void*);
    void (*drop_result)(void*);
    void* result;
    bool joined;
    bool taken;
#if defined(_WIN32)
    void* os;
#else
    pthread_t os;
#endif
} slc_thread;
#if defined(_WIN32)
static unsigned long __stdcall slc_thread_main(void* p) { ((slc_thread*)p)->body(p); return 0; }
#else
static void* slc_thread_main(void* p) { ((slc_thread*)p)->body(p); return NULL; }
#endif
static SLC_UNUSED size_t slc_thread_start(slc_thread* t) {
#if defined(_WIN32)
    t->os = CreateThread(NULL, 0, slc_thread_main, t, 0, NULL);
    bool ok = t->os != NULL;
#else
    bool ok = pthread_create(&t->os, NULL, slc_thread_main, t) == 0;
#endif
    if (!ok) { fprintf(stderr, "silica panic: spawn cannot start a thread\n"); abort(); }
    return (size_t)(uintptr_t)t;
}
static void slc_thread_end(slc_thread* t) {
    if (t->joined) return;
#if defined(_WIN32)
    WaitForSingleObject(t->os, 0xFFFFFFFFUL);
    CloseHandle(t->os);
#else
    pthread_join(t->os, NULL);
#endif
    t->joined = true;
}
static SLC_UNUSED void slc_thread_wait(size_t h, uint8_t* out, size_t size) {
    slc_thread* t = (slc_thread*)(uintptr_t)h;
    slc_thread_end(t);
    if (size != 0) memcpy(out, t->result, size);
    t->taken = true;
}
static inline SLC_UNUSED void slc_thread_drop(void* p) {
    size_t h;
    memcpy(&h, p, sizeof(h));
    slc_thread* t = (slc_thread*)(uintptr_t)h;
    if (t == NULL) return;
    slc_thread_end(t);
    if (!t->taken && t->drop_result != NULL) t->drop_result(t->result);
    free(t);
}

// A ring of messages and a ring of bytes, with one thread at each end. The positions only
// grow. Each end keeps its own ones, and a copy of those of the other end.
typedef struct { uint64_t at; uint64_t len; } slc_pipe_span;
typedef struct {
    size_t size, stride;
    uint64_t count, bytes;
    uint8_t* slots;
    uint8_t* data;
    slc_mon mon;
    uint32_t closed[2];
    uint32_t ends;
    uint32_t waiting;
    uint8_t pad0[64];
    uint64_t tail, data_tail, head_seen, data_head_seen;
    uint8_t pad1[64];
    uint64_t head, data_head, tail_seen;
    slc_pipe_span span;
    bool held;
    uint8_t pad2[64];
} slc_pipe;
#define SLC_PIPE(h) ((slc_pipe*)(uintptr_t)(h))
static SLC_UNUSED size_t slc_pipe_new(size_t size, size_t count, size_t bytes) {
    slc_pipe* p = slc_thread_alloc(sizeof(slc_pipe));
    if (count == 0) count = 1;
    p->size = size;
    p->stride = (sizeof(slc_pipe_span) + size + 15) & ~(size_t)15;
    p->count = count;
    p->bytes = ((uint64_t)bytes + 15) & ~(uint64_t)15;
    if (count > SIZE_MAX / p->stride) { fprintf(stderr, "silica panic: a pipe is too large\n"); abort(); }
    p->slots = slc_thread_alloc(count * p->stride);
    if (p->bytes != 0) p->data = slc_thread_alloc((size_t)p->bytes);
    p->ends = 2;
    slc_mon_init(&p->mon);
    return (size_t)(uintptr_t)p;
}
static void slc_pipe_wake(slc_pipe* p) {
    // orders the write of the position before the read of the flag; slc_pipe_sleep has the
    // other half
    __atomic_thread_fence(__ATOMIC_SEQ_CST);
    if (__atomic_load_n(&p->waiting, __ATOMIC_RELAXED) == 0) return;
    slc_mon_lock(&p->mon);
    slc_mon_wake(&p->mon);
    slc_mon_unlock(&p->mon);
}
// Waits until the position at pos is no longer old or the end is closed.
static void slc_pipe_sleep(slc_pipe* p, const uint64_t* pos, uint64_t old, const uint32_t* closed) {
    for (int i = 0; i < SLC_THREAD_SPIN; i++) {
        if (__atomic_load_n(pos, __ATOMIC_ACQUIRE) != old || __atomic_load_n(closed, __ATOMIC_ACQUIRE) != 0) return;
        slc_cpu_relax();
    }
    slc_mon_lock(&p->mon);
    __atomic_fetch_add(&p->waiting, 1, __ATOMIC_SEQ_CST);
    __atomic_thread_fence(__ATOMIC_SEQ_CST);
    while (__atomic_load_n(pos, __ATOMIC_ACQUIRE) == old && __atomic_load_n(closed, __ATOMIC_ACQUIRE) == 0) slc_mon_wait(&p->mon);
    __atomic_fetch_sub(&p->waiting, 1, __ATOMIC_SEQ_CST);
    slc_mon_unlock(&p->mon);
}
static SLC_UNUSED bool slc_pipe_send(size_t h, const uint8_t* value, const uint8_t* data, size_t len, bool wait) {
    slc_pipe* p = SLC_PIPE(h);
    if (__atomic_load_n(&p->closed[0], __ATOMIC_RELAXED) != 0) { fprintf(stderr, "silica panic: send on a closed pipe\n"); abort(); }
    uint64_t need = ((uint64_t)len + 15) & ~(uint64_t)15;
    if (need > p->bytes) { fprintf(stderr, "silica panic: the data of a message (%zu bytes) does not fit in the pipe (%llu bytes)\n", len, (unsigned long long)p->bytes); abort(); }
    // the data of a message is in one piece, so it can leave out the end of the ring
    uint64_t at = p->data_tail;
    if (need != 0 && at % p->bytes + need > p->bytes) at += p->bytes - at % p->bytes;
    for (;;) {
        if (__atomic_load_n(&p->closed[1], __ATOMIC_ACQUIRE) != 0) return false;
        bool room = p->tail - p->head_seen < p->count;
        if (room && (need == 0 || p->data_head_seen == p->data_tail || at + need <= p->data_head_seen + p->bytes)) break;
        uint64_t old = p->head_seen;
        p->head_seen = __atomic_load_n(&p->head, __ATOMIC_ACQUIRE);
        p->data_head_seen = __atomic_load_n(&p->data_head, __ATOMIC_ACQUIRE);
        if (p->head_seen != old) continue;
        if (p->head_seen == p->tail) { p->data_head_seen = p->data_tail; continue; }
        if (!wait) return false;
        slc_pipe_sleep(p, &p->head, old, &p->closed[1]);
    }
    uint8_t* slot = p->slots + (size_t)(p->tail % p->count) * p->stride;
    slc_pipe_span s = { at, len };
    memcpy(slot, &s, sizeof(s));
    if (p->size != 0) memcpy(slot + sizeof(s), value, p->size);
    if (need != 0) {
        memcpy(p->data + at % p->bytes, data, len);
        p->data_tail = at + need;
    }
    __atomic_store_n(&p->tail, p->tail + 1, __ATOMIC_RELEASE);
    slc_pipe_wake(p);
    return true;
}
// Gives the place of the last message back.
static void slc_pipe_release(slc_pipe* p) {
    if (!p->held) return;
    p->held = false;
    if (p->span.len != 0) __atomic_store_n(&p->data_head, p->span.at + ((p->span.len + 15) & ~(uint64_t)15), __ATOMIC_RELEASE);
    p->span.len = 0;
    __atomic_store_n(&p->head, p->head + 1, __ATOMIC_RELEASE);
    slc_pipe_wake(p);
}
static SLC_UNUSED bool slc_pipe_recv(size_t h, uint8_t* out, bool wait) {
    slc_pipe* p = SLC_PIPE(h);
    slc_pipe_release(p);
    while (p->tail_seen == p->head) {
        bool closed = __atomic_load_n(&p->closed[0], __ATOMIC_ACQUIRE) != 0;
        p->tail_seen = __atomic_load_n(&p->tail, __ATOMIC_ACQUIRE);
        if (p->tail_seen != p->head) break;
        if (closed || !wait) return false;
        slc_pipe_sleep(p, &p->tail, p->head, &p->closed[0]);
    }
    const uint8_t* slot = p->slots + (size_t)(p->head % p->count) * p->stride;
    memcpy(&p->span, slot, sizeof(p->span));
    if (p->size != 0) memcpy(out, slot + sizeof(p->span), p->size);
    p->held = true;
    return true;
}
static SLC_UNUSED const uint8_t* slc_pipe_data(size_t h) {
    slc_pipe* p = SLC_PIPE(h);
    return p->span.len == 0 ? (const uint8_t*)p : p->data + p->span.at % p->bytes;
}
static SLC_UNUSED size_t slc_pipe_data_len(size_t h) { return (size_t)SLC_PIPE(h)->span.len; }
static SLC_UNUSED size_t slc_pipe_len(size_t h) {
    slc_pipe* p = SLC_PIPE(h);
    uint64_t head = __atomic_load_n(&p->head, __ATOMIC_ACQUIRE);
    return (size_t)(__atomic_load_n(&p->tail, __ATOMIC_ACQUIRE) - head);
}
static SLC_UNUSED bool slc_pipe_closed(size_t h, uint32_t end) { return __atomic_load_n(&SLC_PIPE(h)->closed[end], __ATOMIC_ACQUIRE) != 0; }
static SLC_UNUSED void slc_pipe_close(size_t h, uint32_t end) {
    slc_pipe* p = SLC_PIPE(h);
    slc_mon_lock(&p->mon);
    __atomic_store_n(&p->closed[end], 1, __ATOMIC_SEQ_CST);
    slc_mon_wake(&p->mon);
    slc_mon_unlock(&p->mon);
}
static void slc_pipe_drop(void* at, uint32_t end) {
    size_t h;
    memcpy(&h, at, sizeof(h));
    if (h == 0) return;
    slc_pipe* p = SLC_PIPE(h);
    slc_pipe_close(h, end);
    if (__atomic_sub_fetch(&p->ends, 1, __ATOMIC_ACQ_REL) != 0) return;
    slc_mon_free(&p->mon);
    free(p->slots);
    free(p->data);
    free(p);
}
static inline SLC_UNUSED void slc_pipe_drop_sender(void* p) { slc_pipe_drop(p, 0); }
static inline SLC_UNUSED void slc_pipe_drop_receiver(void* p) { slc_pipe_drop(p, 1); }

// One value and the number of times that it was replaced.
typedef struct {
    size_t size;
    slc_mon mon;
    uint64_t version;
    uint32_t ends;
    uint32_t waiting;
    bool closed;
    uint64_t word;
    uint8_t* value;
} slc_latch;
#define SLC_LATCH(h) ((slc_latch*)(uintptr_t)(h))
static SLC_UNUSED size_t slc_latch_new(size_t size, const uint8_t* value) {
    slc_latch* l = slc_thread_alloc(sizeof(slc_latch));
    l->size = size;
    l->ends = 2;
    if (size > 8) {
        l->value = slc_thread_alloc(size);
        memcpy(l->value, value, size);
    } else {
        memcpy(&l->word, value, size);
    }
    slc_mon_init(&l->mon);
    return (size_t)(uintptr_t)l;
}
static SLC_UNUSED void slc_latch_send(size_t h, const uint8_t* value) {
    slc_latch* l = SLC_LATCH(h);
    slc_mon_lock(&l->mon);
    if (l->size > 8) {
        memcpy(l->value, value, l->size);
    } else {
        uint64_t w = 0;
        memcpy(&w, value, l->size);
        __atomic_store_n(&l->word, w, __ATOMIC_RELEASE);
    }
    l->version++;
    if (l->waiting != 0) slc_mon_wake(&l->mon);
    slc_mon_unlock(&l->mon);
}
// Reads the value; the lock is held for one of more than 8 bytes.
static void slc_latch_get(slc_latch* l, uint8_t* out) {
    if (l->size > 8) {
        memcpy(out, l->value, l->size);
    } else {
        uint64_t w = __atomic_load_n(&l->word, __ATOMIC_ACQUIRE);
        memcpy(out, &w, l->size);
    }
}
static SLC_UNUSED void slc_latch_load(size_t h, uint8_t* out) {
    slc_latch* l = SLC_LATCH(h);
    if (l->size > 8) slc_mon_lock(&l->mon);
    slc_latch_get(l, out);
    if (l->size > 8) slc_mon_unlock(&l->mon);
}
static SLC_UNUSED uint64_t slc_latch_recv(size_t h, uint8_t* out, uint64_t seen, bool wait) {
    slc_latch* l = SLC_LATCH(h);
    slc_mon_lock(&l->mon);
    l->waiting++;
    while (wait && l->version == seen && !l->closed) slc_mon_wait(&l->mon);
    l->waiting--;
    uint64_t n = l->version;
    if (n != seen) slc_latch_get(l, out);
    slc_mon_unlock(&l->mon);
    return n;
}
static SLC_UNUSED void slc_latch_close(size_t h) {
    slc_latch* l = SLC_LATCH(h);
    slc_mon_lock(&l->mon);
    l->closed = true;
    slc_mon_wake(&l->mon);
    slc_mon_unlock(&l->mon);
}
static SLC_UNUSED void slc_latch_share(size_t h) { __atomic_add_fetch(&SLC_LATCH(h)->ends, 1, __ATOMIC_RELAXED); }
static inline SLC_UNUSED void slc_latch_drop_receiver(void* at) {
    size_t h;
    memcpy(&h, at, sizeof(h));
    if (h == 0) return;
    slc_latch* l = SLC_LATCH(h);
    if (__atomic_sub_fetch(&l->ends, 1, __ATOMIC_ACQ_REL) != 0) return;
    slc_mon_free(&l->mon);
    free(l->value);
    free(l);
}
static inline SLC_UNUSED void slc_latch_drop_sender(void* at) {
    size_t h;
    memcpy(&h, at, sizeof(h));
    if (h == 0) return;
    slc_latch_close(h);
    slc_latch_drop_receiver(at);
}
// --- end std.thread runtime ---

`)
}

// isThreadRuntimeFunc reports whether an extern function is part of the runtime above.
func isThreadRuntimeFunc(name string) bool {
	return strings.HasPrefix(name, "slc_thread_") || strings.HasPrefix(name, "slc_pipe_") || strings.HasPrefix(name, "slc_latch_")
}

// emitSpawn renders `spawn callee(args...)`. A block on the heap holds the arguments, and a
// function that the thread runs calls the callee with them.
func (e *emitter) emitSpawn(x *hir.CallExpr) string {
	e.spawnID++
	name := fmt.Sprintf("slc_spawn_%d", e.spawnID)
	block := e.nextTemp("spawn")

	args := x.Args
	modes := x.ArgModes
	if x.IsMethod && x.Receiver != nil {
		args = append([]hir.Expr{x.Receiver}, args...)
		modes = append([]hir.ParamMode{x.ReceiverMode}, modes...)
	}
	var params []*hir.ParamDef
	if fn := e.prog.LookupFunc(x.CalleeMangled); fn != nil {
		params = fn.Params
	}

	var fields, passed []string
	fill := e.captureStmts(func() {
		for i, a := range args {
			t := a.ExprType()
			if i < len(params) && params[i].Type != nil {
				t = params[i].Type
			}
			field := fmt.Sprintf("a%d", i)
			mode := hir.ModeRead
			if i < len(modes) {
				mode = modes[i]
			}
			if x.InScope && mode == hir.ModeMut && t.Kind != hir.TypeView && t.Kind != hir.TypeSlice {
				if t.Kind == hir.TypeArray {
					fields = append(fields, e.cDeclarator(t.Elem, "*"+field, "")+";")
				} else {
					fields = append(fields, e.cDeclarator(t, "*"+field, "")+";")
				}
				e.linef("%s->%s = %s;", block, field, e.emitMutAddr(a))
				passed = append(passed, "b->"+field)
				continue
			}
			if x.InScope && mode == hir.ModeRead && (e.isReadByPtr(t) || t.Kind == hir.TypeArray) && t.Kind != hir.TypeView && t.Kind != hir.TypeSlice {
				if t.Kind == hir.TypeArray {
					fields = append(fields, e.cDeclarator(t.Elem, field, "const *")+";")
				} else {
					fields = append(fields, e.cDeclarator(t, field, "const *")+";")
				}
				e.linef("%s->%s = %s;", block, field, e.emitAddr(a))
				passed = append(passed, "b->"+field)
				continue
			}
			if x.InScope && t.Kind == hir.TypeView {
				isViewProj := false
				if x.IsMethod && i == 0 {
					isViewProj = x.ReceiverViewProjected
				} else {
					ai := i
					if x.IsMethod && x.Receiver != nil {
						ai = i - 1
					}
					isViewProj = ai >= 0 && ai < len(x.IsViewProjection) && x.IsViewProjection[ai]
				}
				fields = append(fields, e.cDecl(t, field)+";")
				if isViewProj {
					if mode == hir.ModeMut {
						e.linef("%s->%s = %s;", block, field, e.emitMutAddr(a))
					} else {
						e.linef("%s->%s = (%s)%s;", block, field, e.cType(t), e.emitAddr(a))
					}
				} else {
					e.emitAssignValueExpr(block+"->"+field, a)
				}
				passed = append(passed, "b->"+field)
				continue
			}
			fields = append(fields, e.cDecl(t, field)+";")
			e.emitAssignValueExpr(block+"->"+field, a)
			byPtr := mode == hir.ModeRead && (e.isReadByPtr(t) || t.Kind == hir.TypeArray)
			if byPtr && t.Kind != hir.TypeArray {
				passed = append(passed, "&b->"+field)
			} else {
				passed = append(passed, "b->"+field)
			}
		}
	})

	ret := x.SpawnResult
	hasRet := ret != nil && ret.Kind != hir.TypeVoid
	call := fmt.Sprintf("%s(%s)", e.calledCName(x.CalleeMangled), strings.Join(passed, ", "))
	d := &e.spawnDefs
	fmt.Fprintf(d, "typedef struct { slc_thread t; %s", strings.Join(fields, " "))
	if hasRet {
		fmt.Fprintf(d, " %s;", e.valDecl(ret, "r"))
	}
	fmt.Fprintf(d, " } %s;\nstatic void %s_body(void* p) {\n    %s* b = p;\n    (void)b;\n", name, name, name)
	if hasRet {
		fmt.Fprintf(d, "    b->r = %s;\n}\n", call)
	} else {
		fmt.Fprintf(d, "    %s;\n}\n", call)
	}
	set := fmt.Sprintf("%s->t.body = %s_body; ", block, name)
	if hasRet {
		set += fmt.Sprintf("%s->t.result = &%s->r; ", block, block)
		if e.prog.NeedsDrop(ret) {
			fmt.Fprintf(d, "static void %s_drop(void* p) { %s(p); }\n", name, e.dropFuncName(ret))
			set += fmt.Sprintf("%s->t.drop_result = %s_drop; ", block, name)
		}
	}
	return fmt.Sprintf("({ %s* %s = slc_thread_alloc(sizeof(%s)); %s %s(%s){ .h = slc_thread_start(&%s->t) }; })",
		name, block, name, fill, set, e.cType(x.Type), block)
}
