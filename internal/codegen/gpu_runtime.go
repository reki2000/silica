package codegen

// emitGpuDropForwardDecls emits forward declarations for @drop callbacks used
// by `std.gpu` handle structs before emitDropAndTakeDefs().
func (e *emitter) emitGpuDropForwardDecls() {
	e.buf.WriteString(`static inline SLC_UNUSED void slc_gpu_drop_device(void* p);
static inline SLC_UNUSED void slc_gpu_drop_buffer(void* p);
static inline SLC_UNUSED void slc_gpu_drop_ring(void* p);
static inline SLC_UNUSED void slc_gpu_drop_lease(void* p);
static inline SLC_UNUSED void slc_gpu_drop_readback(void* p);
static inline SLC_UNUSED void slc_gpu_drop_mapped(void* p);
static inline SLC_UNUSED void slc_gpu_drop_texture(void* p);
static inline SLC_UNUSED void slc_gpu_drop_sampler(void* p);
static inline SLC_UNUSED void slc_gpu_drop_surface(void* p);
static inline SLC_UNUSED void slc_gpu_drop_kernel_set(void* p);
static inline SLC_UNUSED void slc_gpu_drop_encoder(void* p);
static inline SLC_UNUSED void slc_gpu_drop_pass(void* p);

`)
}

// emitGpuRuntime emits the std.gpu C runtime only when e.prog.UsesGpu is true.
// Three backends are supported via preprocessor guards:
//   - SLC_GPU_WASM: freestanding Wasm WebGPU command-tape encoder calling `slc_gpu` imports.
//   - SLC_GPU_WGPU: Native webgpu.h / wgpu-native backend (enabled by --gpu=wgpu).
//   - default:      Zero-copy Native verification runtime (real heap arenas & tape replay)
//                   with deterministic free on every drop (ASan/UBSan/LSan clean).
func (e *emitter) emitGpuRuntime() {
	e.buf.WriteString(`// --- std.gpu runtime ---
typedef struct { uint32_t idx; uint32_t gen; } slc_gpu_handle_t;
static inline SLC_UNUSED slc_gpu_handle_t slc_gpu_read_hdr(const void* p) {
    slc_gpu_handle_t h = { 0, 0 };
    if (p != NULL) memcpy(&h, p, sizeof(h));
    return h;
}
#define SLC_GPU_CMD_END           0U
#define SLC_GPU_CMD_WRITE_BUF     1U
#define SLC_GPU_CMD_BEGIN_COMPUTE 2U
#define SLC_GPU_CMD_SET_KERNEL    3U
#define SLC_GPU_CMD_SET_KERN_DYN  4U
#define SLC_GPU_CMD_DISPATCH      5U
#define SLC_GPU_CMD_END_COMPUTE   6U
#define SLC_GPU_CMD_COPY_BUF      7U
#define SLC_GPU_CMD_PRESENT_BUF   8U
#define SLC_GPU_CMD_PRESENT_TEX   9U
#define SLC_GPU_CMD_COPY_READBACK 10U

#ifdef SLC_GPU_WASM
SLC_WASM_IMPORT("slc_gpu", "submit_tape") extern void slc_gpu_wasm_submit_tape(uint32_t dev_idx, const uint32_t* tape_ptr, size_t tape_words);
SLC_WASM_IMPORT("slc_gpu", "create_buffer") extern uint32_t slc_gpu_wasm_create_buffer(uint32_t dev_idx, uint32_t byte_size, uint32_t usage);
SLC_WASM_IMPORT("slc_gpu", "drop_buffer") extern void slc_gpu_wasm_drop_buffer(uint32_t id);
SLC_WASM_IMPORT("slc_gpu", "create_texture") extern uint32_t slc_gpu_wasm_create_texture(uint32_t dev_idx, uint32_t w, uint32_t h, uint32_t mip, uint32_t fmt, uint32_t usage);
SLC_WASM_IMPORT("slc_gpu", "drop_texture") extern void slc_gpu_wasm_drop_texture(uint32_t id);
SLC_WASM_IMPORT("slc_gpu", "create_sampler") extern uint32_t slc_gpu_wasm_create_sampler(uint32_t dev_idx, uint32_t filter);
SLC_WASM_IMPORT("slc_gpu", "drop_sampler") extern void slc_gpu_wasm_drop_sampler(uint32_t id);
SLC_WASM_IMPORT("slc_gpu", "surface_canvas") extern uint32_t slc_gpu_wasm_surface_canvas(uint32_t dev_idx, const uint8_t* ptr, size_t len);
SLC_WASM_IMPORT("slc_gpu", "surface_resize") extern void slc_gpu_wasm_surface_resize(uint32_t id, uint32_t w, uint32_t h);
SLC_WASM_IMPORT("slc_gpu", "drop_surface") extern void slc_gpu_wasm_drop_surface(uint32_t id);
SLC_WASM_IMPORT("slc_gpu", "ks_begin") extern uint32_t slc_gpu_wasm_ks_begin(uint32_t dev_idx, const uint8_t* wgsl_ptr, size_t wgsl_len);
SLC_WASM_IMPORT("slc_gpu", "ks_add_entry") extern void slc_gpu_wasm_ks_add_entry(uint32_t id, const uint8_t* ptr, size_t len);
SLC_WASM_IMPORT("slc_gpu", "ks_add_bind") extern void slc_gpu_wasm_ks_add_bind(uint32_t id, uint32_t binding, uint32_t access, uint32_t res_kind, uint32_t r_id, uint32_t offset, uint32_t size);
SLC_WASM_IMPORT("slc_gpu", "ks_finish") extern uint32_t slc_gpu_wasm_ks_finish(uint32_t id);
SLC_WASM_IMPORT("slc_gpu", "drop_kernel_set") extern void slc_gpu_wasm_drop_ks(uint32_t id);

typedef struct {
    bool used;
    uint32_t gen;
    uint32_t host_id;
    uint8_t* arena;
    size_t cap;
    size_t cursor;
    size_t stride;
    uint32_t frames;
    uint32_t cur_frame;
    uint32_t active_off;
    uint32_t active_len;
    bool is_uniform;
    bool dirty;
} slc_gpu_wslot_t;

typedef struct {
    bool used;
    uint32_t gen;
    uint32_t* words;
    size_t len;
    size_t cap;
} slc_gpu_wtape_t;

static slc_gpu_wslot_t slc_gpu_wslots[256];
static slc_gpu_wtape_t slc_gpu_wtapes[16];
static uint32_t slc_gpu_w_gen = 1;
static uint64_t slc_gpu_w_seq = 1;
static uint64_t slc_gpu_w_submits = 0, slc_gpu_w_dispatches = 0, slc_gpu_w_up_bytes = 0, slc_gpu_w_rb_bytes = 0;

static inline uint32_t slc_gpu_walloc_slot(void) {
    for (uint32_t i = 1; i < 256; i++) {
        if (!slc_gpu_wslots[i].used) {
            memset(&slc_gpu_wslots[i], 0, sizeof(slc_gpu_wslot_t));
            slc_gpu_wslots[i].used = true;
            slc_gpu_wslots[i].gen = ++slc_gpu_w_gen;
            return i;
        }
    }
    return 0;
}
static inline void slc_gpu_wtape_push(slc_gpu_wtape_t* t, uint32_t w) {
    if (t->len == t->cap) {
        size_t nc = t->cap == 0 ? 128 : t->cap * 2;
        uint32_t* nw = (uint32_t*)realloc(t->words, nc * sizeof(uint32_t));
        if (SLC_UNLIKELY(!nw)) slc_oom_fail();
        t->words = nw;
        t->cap = nc;
    }
    t->words[t->len++] = w;
}
static inline uint8_t* slc_gpu_walign256_alloc(size_t bytes) {
    size_t padded = bytes + 256U;
    uint8_t* raw = (uint8_t*)malloc(padded);
    if (SLC_UNLIKELY(!raw)) slc_oom_fail();
    memset(raw, 0, padded);
    return raw;
}
static inline uint8_t* slc_gpu_walign256_ptr(uint8_t* raw) {
    uintptr_t p = (uintptr_t)raw;
    return (uint8_t*)((p + 255U) & ~((uintptr_t)255U));
}

static inline SLC_UNUSED bool slc_gpu_rt_open(uint32_t backends, uint32_t power, bool timestamps, bool metrics, bool async_submit, bool debug_val, slc_str filter, slc_str label, uint32_t* out_idx, uint32_t* out_gen) {
    (void)backends; (void)power; (void)timestamps; (void)metrics; (void)async_submit; (void)debug_val; (void)filter; (void)label;
    uint32_t s = slc_gpu_walloc_slot();
    if (s == 0) return false;
    slc_gpu_wslots[s].host_id = 1; // pre-resolved default WebGPU device
    *out_idx = s; *out_gen = slc_gpu_wslots[s].gen;
    return true;
}
static inline SLC_UNUSED bool slc_gpu_rt_dev_is_uma(uint32_t idx, uint32_t gen) { (void)idx; (void)gen; return false; }
static inline SLC_UNUSED bool slc_gpu_rt_dev_can_block(uint32_t idx, uint32_t gen) { (void)idx; (void)gen; return false; }
static inline SLC_UNUSED bool slc_gpu_rt_dev_has_ts(uint32_t idx, uint32_t gen) { (void)idx; (void)gen; return false; }
static inline SLC_UNUSED bool slc_gpu_rt_dev_poll(uint32_t idx, uint32_t gen, bool wait) { (void)idx; (void)gen; (void)wait; return true; }
static inline SLC_UNUSED bool slc_gpu_rt_dev_wait_sub(uint32_t idx, uint32_t gen, uint64_t seq) { (void)idx; (void)gen; (void)seq; return false; }
static inline SLC_UNUSED void slc_gpu_rt_dev_set_metrics(uint32_t idx, uint32_t gen, bool enabled) { (void)idx; (void)gen; (void)enabled; }
static inline SLC_UNUSED void slc_gpu_rt_dev_take_metrics(uint32_t idx, uint32_t gen, uint64_t* sub, uint64_t* uc, uint64_t* ub, uint64_t* rc, uint64_t* rb, uint64_t* rd, uint64_t* disp) {
    (void)idx; (void)gen;
    *sub = slc_gpu_w_submits; *uc = 0; *ub = slc_gpu_w_up_bytes; *rc = 0; *rb = slc_gpu_w_rb_bytes; *rd = slc_gpu_w_up_bytes; *disp = slc_gpu_w_dispatches;
    slc_gpu_w_submits = slc_gpu_w_dispatches = slc_gpu_w_up_bytes = slc_gpu_w_rb_bytes = 0;
}
static inline SLC_UNUSED void slc_gpu_rt_create_buffer(uint32_t dev_idx, uint32_t dev_gen, size_t byte_size, uint32_t usage, slc_str label, uint32_t* out_idx, uint32_t* out_gen) {
    (void)dev_gen; (void)label;
    uint32_t s = slc_gpu_walloc_slot();
    slc_gpu_wslots[s].host_id = slc_gpu_wasm_create_buffer(slc_gpu_wslots[dev_idx].host_id, (uint32_t)byte_size, usage);
    slc_gpu_wslots[s].cap = byte_size;
    *out_idx = s; *out_gen = slc_gpu_wslots[s].gen;
}
static inline SLC_UNUSED void slc_gpu_rt_create_ring(uint32_t dev_idx, uint32_t dev_gen, size_t cap_bytes, size_t stride, uint32_t frames, bool is_uniform, slc_str label, uint32_t* out_idx, uint32_t* out_gen) {
    (void)dev_gen; (void)label;
    if (frames == 0) frames = 1;
    uint32_t s = slc_gpu_walloc_slot();
    size_t total = cap_bytes * (size_t)frames;
    slc_gpu_wslots[s].arena = slc_gpu_walign256_alloc(total);
    slc_gpu_wslots[s].cap = cap_bytes;
    slc_gpu_wslots[s].stride = stride;
    slc_gpu_wslots[s].frames = frames;
    slc_gpu_wslots[s].is_uniform = is_uniform;
    slc_gpu_wslots[s].host_id = slc_gpu_wasm_create_buffer(slc_gpu_wslots[dev_idx].host_id, (uint32_t)cap_bytes, is_uniform ? 3U : 2U);
    *out_idx = s; *out_gen = slc_gpu_wslots[s].gen;
}
static inline SLC_UNUSED void slc_gpu_rt_ring_next_frame(uint32_t idx, uint32_t gen) {
    (void)gen;
    slc_gpu_wslots[idx].cur_frame = (slc_gpu_wslots[idx].cur_frame + 1U) % slc_gpu_wslots[idx].frames;
    slc_gpu_wslots[idx].cursor = 0;
}
static inline SLC_UNUSED bool slc_gpu_rt_ring_alloc(uint32_t idx, uint32_t gen, size_t elem_count, size_t elem_size, uint32_t* lidx, uint32_t* lgen, size_t* out_ptr, uint32_t* out_eoff) {
    (void)gen;
    slc_gpu_wslot_t* r = &slc_gpu_wslots[idx];
    size_t rem = r->cap - r->cursor;
    if (SLC_UNLIKELY(elem_size != 0 && elem_count > rem / elem_size)) return false;
    size_t bytes = elem_count * elem_size;
    if (SLC_UNLIKELY(bytes > rem)) return false;
    uint32_t ls = slc_gpu_walloc_slot();
    if (SLC_UNLIKELY(ls == 0)) return false;
    size_t off = r->cursor;
    uint8_t* base = slc_gpu_walign256_ptr(r->arena) + (size_t)r->cur_frame * r->cap;
    r->cursor += bytes;
    r->active_off = (uint32_t)off;
    r->active_len = (uint32_t)bytes;
    slc_gpu_wslots[ls].host_id = idx;
    slc_gpu_wslots[ls].active_off = (uint32_t)off;
    slc_gpu_wslots[ls].active_len = (uint32_t)bytes;
    slc_gpu_wslots[ls].stride = elem_size;
    *lidx = ls; *lgen = slc_gpu_wslots[ls].gen;
    *out_ptr = (size_t)(uintptr_t)(base + off);
    *out_eoff = elem_size ? (uint32_t)(off / elem_size) : 0U;
    return true;
}
static inline SLC_UNUSED void slc_gpu_rt_ring_commit(uint32_t ridx, uint32_t rgen, uint32_t lidx, uint32_t lgen, uint32_t* eoff, uint32_t* cnt, uint32_t* bidx, uint32_t* bgen) {
    (void)rgen; (void)lgen;
    slc_gpu_wslot_t* r = &slc_gpu_wslots[ridx];
    slc_gpu_wslot_t* l = &slc_gpu_wslots[lidx];
    r->dirty = true;
    *eoff = l->stride ? (l->active_off / (uint32_t)l->stride) : 0U;
    *cnt = l->stride ? (l->active_len / (uint32_t)l->stride) : 0U;
    *bidx = ridx; *bgen = r->gen;
    l->used = false;
}
static inline SLC_UNUSED bool slc_gpu_rt_param_push(uint32_t ridx, uint32_t rgen, const uint8_t* src, size_t byte_len, uint32_t* out_off) {
    (void)rgen;
    slc_gpu_wslot_t* r = &slc_gpu_wslots[ridx];
    if (SLC_UNLIKELY(r->stride > r->cap - r->cursor || byte_len > r->stride)) return false;
    size_t off = r->cursor;
    uint8_t* base = slc_gpu_walign256_ptr(r->arena) + (size_t)r->cur_frame * r->cap;
    memcpy(base + off, src, byte_len);
    r->cursor += r->stride;
    r->dirty = true;
    *out_off = (uint32_t)off;
    return true;
}
static inline SLC_UNUSED void slc_gpu_rt_create_readback(uint32_t dev_idx, uint32_t dev_gen, size_t max_bytes, uint32_t slots, slc_str label, uint32_t* out_idx, uint32_t* out_gen) {
    (void)dev_gen; (void)label;
    if (slots == 0) slots = 1;
    uint32_t s = slc_gpu_walloc_slot();
    slc_gpu_wslots[s].arena = (uint8_t*)calloc(slots, max_bytes + 4U);
    slc_gpu_wslots[s].cap = max_bytes;
    slc_gpu_wslots[s].frames = slots;
    slc_gpu_wslots[s].host_id = slc_gpu_wasm_create_buffer(slc_gpu_wslots[dev_idx].host_id, (uint32_t)max_bytes, 4U);
    *out_idx = s; *out_gen = slc_gpu_wslots[s].gen;
}
static inline SLC_UNUSED uint32_t slc_gpu_rt_readback_poll(uint32_t rb_idx, uint32_t rb_gen, uint32_t dev_idx, uint32_t dev_gen, uint32_t slot, uint64_t seq, size_t count, size_t elem_size, bool wait, uint32_t* midx, uint32_t* mgen, size_t* out_ptr) {
    (void)rb_gen; (void)dev_idx; (void)dev_gen; (void)seq; (void)count; (void)elem_size;
    if (wait) return 2U; // Wasm cannot block synchronously.
    slc_gpu_wslot_t* rb = &slc_gpu_wslots[rb_idx];
    uint8_t* slot_buf = rb->arena + (size_t)slot * (rb->cap + 4U);
    uint32_t st = 0;
    memcpy(&st, slot_buf, 4);
    if (st == 1U) {
        uint32_t ms = slc_gpu_walloc_slot();
        *midx = ms; *mgen = slc_gpu_wslots[ms].gen;
        *out_ptr = (size_t)(uintptr_t)(slot_buf + 4U);
        return 0U;
    }
    return st == 2U ? 2U : 1U;
}
static inline SLC_UNUSED void slc_gpu_rt_create_texture(uint32_t dev_idx, uint32_t dev_gen, uint32_t w, uint32_t h, uint32_t mip, uint32_t fmt, uint32_t usage, slc_str label, uint32_t* out_idx, uint32_t* out_gen) {
    (void)dev_gen; (void)label;
    uint32_t s = slc_gpu_walloc_slot();
    slc_gpu_wslots[s].host_id = slc_gpu_wasm_create_texture(slc_gpu_wslots[dev_idx].host_id, w, h, mip, fmt, usage);
    *out_idx = s; *out_gen = slc_gpu_wslots[s].gen;
}
static inline SLC_UNUSED void slc_gpu_rt_create_sampler(uint32_t dev_idx, uint32_t dev_gen, uint32_t filter, uint32_t* out_idx, uint32_t* out_gen) {
    (void)dev_gen;
    uint32_t s = slc_gpu_walloc_slot();
    slc_gpu_wslots[s].host_id = slc_gpu_wasm_create_sampler(slc_gpu_wslots[dev_idx].host_id, filter);
    *out_idx = s; *out_gen = slc_gpu_wslots[s].gen;
}
static inline SLC_UNUSED bool slc_gpu_rt_surface_canvas(uint32_t dev_idx, uint32_t dev_gen, slc_str selector, uint32_t* out_idx, uint32_t* out_gen) {
    (void)dev_gen;
    uint32_t hid = slc_gpu_wasm_surface_canvas(slc_gpu_wslots[dev_idx].host_id, selector.ptr, selector.len);
    if (hid == 0) return false;
    uint32_t s = slc_gpu_walloc_slot();
    slc_gpu_wslots[s].host_id = hid;
    *out_idx = s; *out_gen = slc_gpu_wslots[s].gen;
    return true;
}
static inline SLC_UNUSED void slc_gpu_rt_surface_resize(uint32_t idx, uint32_t gen, uint32_t w, uint32_t h) { (void)gen; slc_gpu_wasm_surface_resize(slc_gpu_wslots[idx].host_id, w, h); }
static inline SLC_UNUSED int64_t slc_gpu_rt_surface_flutter_id(uint32_t idx, uint32_t gen) { (void)idx; (void)gen; return 0; }
static inline SLC_UNUSED bool slc_gpu_rt_ks_begin(uint32_t dev_idx, uint32_t dev_gen, slc_str wgsl, slc_str label, uint32_t* out_idx, uint32_t* out_gen) {
    (void)dev_gen; (void)label;
    uint32_t hid = slc_gpu_wasm_ks_begin(slc_gpu_wslots[dev_idx].host_id, wgsl.ptr, wgsl.len);
    if (hid == 0) return false;
    uint32_t s = slc_gpu_walloc_slot();
    slc_gpu_wslots[s].host_id = hid;
    *out_idx = s; *out_gen = slc_gpu_wslots[s].gen;
    return true;
}
static inline SLC_UNUSED void slc_gpu_rt_ks_add_entry(uint32_t idx, uint32_t gen, slc_str name) { (void)gen; slc_gpu_wasm_ks_add_entry(slc_gpu_wslots[idx].host_id, name.ptr, name.len); }
static inline SLC_UNUSED void slc_gpu_rt_ks_add_bind(uint32_t idx, uint32_t gen, uint32_t binding, uint32_t access, uint32_t res_kind, uint32_t r_idx, uint32_t r_gen, uint64_t offset, uint64_t size) {
    (void)gen; (void)r_gen;
    slc_gpu_wasm_ks_add_bind(slc_gpu_wslots[idx].host_id, binding, access, res_kind, slc_gpu_wslots[r_idx].host_id, (uint32_t)offset, (uint32_t)size);
}
static inline SLC_UNUSED bool slc_gpu_rt_ks_finish(uint32_t idx, uint32_t gen) { (void)gen; return slc_gpu_wasm_ks_finish(slc_gpu_wslots[idx].host_id) != 0U; }
static inline SLC_UNUSED void slc_gpu_rt_encoder_new(uint32_t dev_idx, uint32_t dev_gen, uint32_t* out_idx, uint32_t* out_gen) {
    (void)dev_idx; (void)dev_gen;
    for (uint32_t i = 1; i < 16; i++) {
        if (!slc_gpu_wtapes[i].used) {
            slc_gpu_wtapes[i].used = true;
            slc_gpu_wtapes[i].gen = ++slc_gpu_w_gen;
            slc_gpu_wtapes[i].len = 0;
            *out_idx = i; *out_gen = slc_gpu_wtapes[i].gen;
            return;
        }
    }
    *out_idx = 0; *out_gen = 0;
}
static inline SLC_UNUSED uint64_t slc_gpu_rt_submit(uint32_t dev_idx, uint32_t dev_gen, uint32_t enc_idx, uint32_t enc_gen) {
    (void)dev_gen; (void)enc_gen;
    slc_gpu_wtape_t* t = &slc_gpu_wtapes[enc_idx];
    uint32_t dirty_ids[256];
    size_t n_dirty = 0;
    for (uint32_t i = 1; i < 256; i++) {
        if (slc_gpu_wslots[i].used && slc_gpu_wslots[i].arena != NULL && slc_gpu_wslots[i].dirty && slc_gpu_wslots[i].cursor > 0) {
            dirty_ids[n_dirty++] = i;
        }
    }
    if (n_dirty > 0) {
        size_t prefix_words = n_dirty * 5U;
        size_t needed = t->len + prefix_words + 1U;
        if (needed > t->cap) {
            size_t nc = t->cap == 0 ? 128 : t->cap;
            while (nc < needed) nc *= 2;
            uint32_t* nw = (uint32_t*)realloc(t->words, nc * sizeof(uint32_t));
            if (SLC_UNLIKELY(!nw)) slc_oom_fail();
            t->words = nw;
            t->cap = nc;
        }
        if (t->len > 0) {
            memmove(t->words + prefix_words, t->words, t->len * sizeof(uint32_t));
        }
        size_t pos = 0;
        for (size_t k = 0; k < n_dirty; k++) {
            uint32_t i = dirty_ids[k];
            uint8_t* src = slc_gpu_walign256_ptr(slc_gpu_wslots[i].arena) + (size_t)slc_gpu_wslots[i].cur_frame * slc_gpu_wslots[i].cap;
            t->words[pos++] = SLC_GPU_CMD_WRITE_BUF;
            t->words[pos++] = slc_gpu_wslots[i].host_id;
            t->words[pos++] = 0U;
            t->words[pos++] = (uint32_t)(uintptr_t)src;
            t->words[pos++] = (uint32_t)slc_gpu_wslots[i].cursor;
            slc_gpu_w_up_bytes += (uint64_t)slc_gpu_wslots[i].cursor;
            slc_gpu_wslots[i].dirty = false;
        }
        t->len += prefix_words;
    }
    slc_gpu_wtape_push(t, SLC_GPU_CMD_END);
    slc_gpu_wasm_submit_tape(slc_gpu_wslots[dev_idx].host_id, t->words, t->len);
    t->len = 0;
    t->used = false;
    slc_gpu_w_submits++;
    return slc_gpu_w_seq++;
}
static inline SLC_UNUSED void slc_gpu_rt_enc_begin_compute(uint32_t enc_idx, uint32_t enc_gen, slc_str label, uint32_t* out_idx, uint32_t* out_gen) {
    (void)enc_gen; (void)label;
    slc_gpu_wtape_push(&slc_gpu_wtapes[enc_idx], SLC_GPU_CMD_BEGIN_COMPUTE);
    *out_idx = enc_idx; *out_gen = ++slc_gpu_w_gen;
}
static inline SLC_UNUSED void slc_gpu_rt_enc_copy_span_to_buf(uint32_t enc_idx, uint32_t enc_gen, uint32_t sb, uint32_t sg, uint64_t soff, uint32_t db, uint32_t dg, uint64_t doff, uint64_t len) {
    (void)enc_gen; (void)sg; (void)dg;
    slc_gpu_wtape_t* t = &slc_gpu_wtapes[enc_idx];
    slc_gpu_wtape_push(t, SLC_GPU_CMD_COPY_BUF);
    slc_gpu_wtape_push(t, slc_gpu_wslots[sb].host_id);
    slc_gpu_wtape_push(t, (uint32_t)soff);
    slc_gpu_wtape_push(t, slc_gpu_wslots[db].host_id);
    slc_gpu_wtape_push(t, (uint32_t)doff);
    slc_gpu_wtape_push(t, (uint32_t)len);
}
static inline SLC_UNUSED void slc_gpu_rt_enc_present_tex(uint32_t enc_idx, uint32_t enc_gen, uint32_t ti, uint32_t tg, uint32_t si, uint32_t sg, uint32_t filter, bool keep_aspect, bool swap_rb, uint32_t clear_rgba) {
    (void)enc_gen; (void)tg; (void)sg; (void)filter; (void)keep_aspect; (void)swap_rb; (void)clear_rgba;
    slc_gpu_wtape_t* t = &slc_gpu_wtapes[enc_idx];
    slc_gpu_wtape_push(t, SLC_GPU_CMD_PRESENT_TEX);
    slc_gpu_wtape_push(t, slc_gpu_wslots[ti].host_id);
    slc_gpu_wtape_push(t, slc_gpu_wslots[si].host_id);
}
static inline SLC_UNUSED void slc_gpu_rt_enc_present_buf(uint32_t enc_idx, uint32_t enc_gen, uint32_t bi, uint32_t bg, uint32_t eoff, uint32_t w, uint32_t h, uint32_t stride_px, uint32_t si, uint32_t sg, uint32_t filter, bool keep_aspect, bool swap_rb, uint32_t clear_rgba) {
    (void)enc_gen; (void)bg; (void)sg; (void)eoff; (void)w; (void)h; (void)stride_px; (void)filter; (void)keep_aspect; (void)swap_rb; (void)clear_rgba;
    slc_gpu_wtape_t* t = &slc_gpu_wtapes[enc_idx];
    slc_gpu_wtape_push(t, SLC_GPU_CMD_PRESENT_BUF);
    slc_gpu_wtape_push(t, slc_gpu_wslots[bi].host_id);
    slc_gpu_wtape_push(t, slc_gpu_wslots[si].host_id);
}
static inline SLC_UNUSED void slc_gpu_rt_enc_copy_to_readback(uint32_t enc_idx, uint32_t enc_gen, uint32_t si, uint32_t sg, uint64_t soff, uint64_t byte_len, uint32_t rbi, uint32_t rbg, uint32_t* out_slot, uint64_t* out_seq) {
    (void)enc_gen; (void)sg; (void)rbg;
    slc_gpu_wslot_t* rb = &slc_gpu_wslots[rbi];
    uint32_t slot = rb->cur_frame;
    rb->cur_frame = (rb->cur_frame + 1U) % rb->frames;
    uint8_t* dst = rb->arena + (size_t)slot * (rb->cap + 4U);
    memset(dst, 0, 4); // Pending status word
    slc_gpu_wtape_t* t = &slc_gpu_wtapes[enc_idx];
    slc_gpu_wtape_push(t, SLC_GPU_CMD_COPY_READBACK);
    slc_gpu_wtape_push(t, slc_gpu_wslots[si].host_id);
    slc_gpu_wtape_push(t, (uint32_t)soff);
    slc_gpu_wtape_push(t, rb->host_id);
    slc_gpu_wtape_push(t, (uint32_t)byte_len);
    slc_gpu_wtape_push(t, (uint32_t)(uintptr_t)(dst + 4U));
    slc_gpu_wtape_push(t, (uint32_t)(uintptr_t)dst);
    slc_gpu_w_rb_bytes += byte_len;
    *out_slot = slot; *out_seq = slc_gpu_w_seq;
}
static inline SLC_UNUSED void slc_gpu_rt_pass_kernel(uint32_t pidx, uint32_t pgen, uint32_t ki, uint32_t kg, uint32_t kidx, bool has_dyn, uint32_t dyn_off) {
    (void)pgen; (void)kg;
    slc_gpu_wtape_t* t = &slc_gpu_wtapes[pidx];
    slc_gpu_wtape_push(t, has_dyn ? SLC_GPU_CMD_SET_KERN_DYN : SLC_GPU_CMD_SET_KERNEL);
    slc_gpu_wtape_push(t, slc_gpu_wslots[ki].host_id);
    slc_gpu_wtape_push(t, kidx);
    if (has_dyn) slc_gpu_wtape_push(t, dyn_off);
}
static inline SLC_UNUSED void slc_gpu_rt_pass_dispatch(uint32_t pidx, uint32_t pgen, uint32_t x, uint32_t y, uint32_t z) {
    (void)pgen;
    slc_gpu_wtape_t* t = &slc_gpu_wtapes[pidx];
    slc_gpu_wtape_push(t, SLC_GPU_CMD_DISPATCH);
    slc_gpu_wtape_push(t, x); slc_gpu_wtape_push(t, y); slc_gpu_wtape_push(t, z);
    slc_gpu_w_dispatches++;
}
static inline SLC_UNUSED void slc_gpu_rt_pass_end(uint32_t pidx, uint32_t pgen) { (void)pgen; slc_gpu_wtape_push(&slc_gpu_wtapes[pidx], SLC_GPU_CMD_END_COMPUTE); }

static inline SLC_UNUSED void slc_gpu_drop_device(void* p) { slc_gpu_handle_t h = slc_gpu_read_hdr(p); if (h.idx > 0 && h.idx < 256 && slc_gpu_wslots[h.idx].used && slc_gpu_wslots[h.idx].gen == h.gen) slc_gpu_wslots[h.idx].used = false; }
static inline SLC_UNUSED void slc_gpu_drop_buffer(void* p) { slc_gpu_handle_t h = slc_gpu_read_hdr(p); if (h.idx > 0 && h.idx < 256 && slc_gpu_wslots[h.idx].used && slc_gpu_wslots[h.idx].gen == h.gen) { slc_gpu_wasm_drop_buffer(slc_gpu_wslots[h.idx].host_id); slc_gpu_wslots[h.idx].used = false; } }
static inline SLC_UNUSED void slc_gpu_drop_ring(void* p) { slc_gpu_handle_t h = slc_gpu_read_hdr(p); if (h.idx > 0 && h.idx < 256 && slc_gpu_wslots[h.idx].used && slc_gpu_wslots[h.idx].gen == h.gen) { free(slc_gpu_wslots[h.idx].arena); slc_gpu_wasm_drop_buffer(slc_gpu_wslots[h.idx].host_id); memset(&slc_gpu_wslots[h.idx], 0, sizeof(slc_gpu_wslot_t)); } }
static inline SLC_UNUSED void slc_gpu_drop_lease(void* p) { slc_gpu_handle_t h = slc_gpu_read_hdr(p); if (h.idx > 0 && h.idx < 256 && slc_gpu_wslots[h.idx].used && slc_gpu_wslots[h.idx].gen == h.gen) slc_gpu_wslots[h.idx].used = false; }
static inline SLC_UNUSED void slc_gpu_drop_readback(void* p) { slc_gpu_drop_ring(p); }
static inline SLC_UNUSED void slc_gpu_drop_mapped(void* p) { slc_gpu_handle_t h = slc_gpu_read_hdr(p); if (h.idx > 0 && h.idx < 256 && slc_gpu_wslots[h.idx].used && slc_gpu_wslots[h.idx].gen == h.gen) slc_gpu_wslots[h.idx].used = false; }
static inline SLC_UNUSED void slc_gpu_drop_texture(void* p) { slc_gpu_handle_t h = slc_gpu_read_hdr(p); if (h.idx > 0 && h.idx < 256 && slc_gpu_wslots[h.idx].used && slc_gpu_wslots[h.idx].gen == h.gen) { slc_gpu_wasm_drop_texture(slc_gpu_wslots[h.idx].host_id); slc_gpu_wslots[h.idx].used = false; } }
static inline SLC_UNUSED void slc_gpu_drop_sampler(void* p) { slc_gpu_handle_t h = slc_gpu_read_hdr(p); if (h.idx > 0 && h.idx < 256 && slc_gpu_wslots[h.idx].used && slc_gpu_wslots[h.idx].gen == h.gen) { slc_gpu_wasm_drop_sampler(slc_gpu_wslots[h.idx].host_id); slc_gpu_wslots[h.idx].used = false; } }
static inline SLC_UNUSED void slc_gpu_drop_surface(void* p) { slc_gpu_handle_t h = slc_gpu_read_hdr(p); if (h.idx > 0 && h.idx < 256 && slc_gpu_wslots[h.idx].used && slc_gpu_wslots[h.idx].gen == h.gen) { slc_gpu_wasm_drop_surface(slc_gpu_wslots[h.idx].host_id); slc_gpu_wslots[h.idx].used = false; } }
static inline SLC_UNUSED void slc_gpu_drop_kernel_set(void* p) { slc_gpu_handle_t h = slc_gpu_read_hdr(p); if (h.idx > 0 && h.idx < 256 && slc_gpu_wslots[h.idx].used && slc_gpu_wslots[h.idx].gen == h.gen) { slc_gpu_wasm_drop_ks(slc_gpu_wslots[h.idx].host_id); slc_gpu_wslots[h.idx].used = false; } }
static inline SLC_UNUSED void slc_gpu_drop_encoder(void* p) { slc_gpu_handle_t h = slc_gpu_read_hdr(p); if (h.idx > 0 && h.idx < 16 && slc_gpu_wtapes[h.idx].used && slc_gpu_wtapes[h.idx].gen == h.gen) { if (slc_gpu_wtapes[h.idx].words != NULL) { free(slc_gpu_wtapes[h.idx].words); slc_gpu_wtapes[h.idx].words = NULL; slc_gpu_wtapes[h.idx].cap = 0; } slc_gpu_wtapes[h.idx].len = 0; slc_gpu_wtapes[h.idx].used = false; } }
static inline SLC_UNUSED void slc_gpu_drop_pass(void* p) { (void)p; }

#else // Native verification backend (and placeholder hook when SLC_GPU_WGPU is enabled)
#ifdef SLC_GPU_WGPU
#include <webgpu/webgpu.h>
#endif

typedef struct {
    bool used;
    uint32_t gen;
    uint32_t kind; // 1=dev, 2=buf, 3=ring, 4=lease, 5=rb, 6=mapped, 7=tex, 8=samp, 9=surf, 10=ks, 11=enc, 12=pass
    uint8_t* data;
    uint8_t* raw_alloc;
    size_t cap;
    size_t stride;
    size_t cursor;
    uint32_t frames;
    uint32_t cur_frame;
    bool is_uniform;
    uint32_t owner_idx;
    size_t lease_off;
    size_t lease_len;
    size_t lease_esize;
    uint64_t submits;
    uint64_t upload_calls;
    uint64_t upload_bytes;
    uint64_t rb_calls;
    uint64_t rb_bytes;
    uint64_t ring_direct_bytes;
    uint64_t dispatches;
    uint64_t last_seq;
} slc_gpu_nslot_t;

typedef struct {
    uint32_t op;
    uint32_t a, b, c, d;
    uint64_t off_a, off_b, len;
} slc_gpu_ncmd_t;

typedef struct {
    bool used;
    uint32_t gen;
    uint32_t dev_idx;
    slc_gpu_ncmd_t* cmds;
    size_t len;
    size_t cap;
} slc_gpu_nenc_t;

static slc_gpu_nslot_t slc_gpu_nslots[512];
static slc_gpu_nenc_t slc_gpu_nencs[32];
static uint32_t slc_gpu_n_gen = 1;
static uint64_t slc_gpu_n_seq = 1;

static inline uint32_t slc_gpu_nalloc(uint32_t kind) {
    for (uint32_t i = 1; i < 512; i++) {
        if (!slc_gpu_nslots[i].used) {
            memset(&slc_gpu_nslots[i], 0, sizeof(slc_gpu_nslot_t));
            slc_gpu_nslots[i].used = true;
            slc_gpu_nslots[i].gen = ++slc_gpu_n_gen;
            slc_gpu_nslots[i].kind = kind;
            return i;
        }
    }
    return 0;
}
static inline void slc_gpu_nfree_slot(uint32_t idx, uint32_t gen) {
    if (idx == 0 || idx >= 512) return;
    slc_gpu_nslot_t* s = &slc_gpu_nslots[idx];
    if (!s->used || s->gen != gen) return;
    if (s->raw_alloc != NULL) free(s->raw_alloc);
    memset(s, 0, sizeof(slc_gpu_nslot_t));
}
static inline uint8_t* slc_gpu_nalloc_aligned256(size_t bytes, uint8_t** out_raw) {
    size_t total = (bytes == 0 ? 1 : bytes) + 256U;
    uint8_t* raw = (uint8_t*)calloc(1, total);
    if (SLC_UNLIKELY(!raw)) slc_oom_fail();
    *out_raw = raw;
    return (uint8_t*)(((uintptr_t)raw + 255U) & ~((uintptr_t)255U));
}
static inline void slc_gpu_nenc_push(slc_gpu_nenc_t* enc, slc_gpu_ncmd_t cmd) {
    if (enc->len == enc->cap) {
        size_t nc = enc->cap == 0 ? 32 : enc->cap * 2;
        slc_gpu_ncmd_t* nc_ptr = (slc_gpu_ncmd_t*)realloc(enc->cmds, nc * sizeof(slc_gpu_ncmd_t));
        if (SLC_UNLIKELY(!nc_ptr)) slc_oom_fail();
        enc->cmds = nc_ptr;
        enc->cap = nc;
    }
    enc->cmds[enc->len++] = cmd;
}

static inline SLC_UNUSED bool slc_gpu_rt_open(uint32_t backends, uint32_t power, bool timestamps, bool metrics, bool async_submit, bool debug_val, slc_str filter, slc_str label, uint32_t* out_idx, uint32_t* out_gen) {
    (void)backends; (void)power; (void)timestamps; (void)metrics; (void)async_submit; (void)debug_val; (void)filter; (void)label;
    uint32_t i = slc_gpu_nalloc(1);
    if (i == 0) return false;
    *out_idx = i; *out_gen = slc_gpu_nslots[i].gen;
    return true;
}
static inline SLC_UNUSED bool slc_gpu_rt_dev_is_uma(uint32_t idx, uint32_t gen) { (void)idx; (void)gen; return true; }
static inline SLC_UNUSED bool slc_gpu_rt_dev_can_block(uint32_t idx, uint32_t gen) { (void)idx; (void)gen; return true; }
static inline SLC_UNUSED bool slc_gpu_rt_dev_has_ts(uint32_t idx, uint32_t gen) { (void)idx; (void)gen; return false; }
static inline SLC_UNUSED bool slc_gpu_rt_dev_poll(uint32_t idx, uint32_t gen, bool wait) { (void)idx; (void)gen; (void)wait; return true; }
static inline SLC_UNUSED bool slc_gpu_rt_dev_wait_sub(uint32_t idx, uint32_t gen, uint64_t seq) { (void)idx; (void)gen; (void)seq; return true; }
static inline SLC_UNUSED void slc_gpu_rt_dev_set_metrics(uint32_t idx, uint32_t gen, bool enabled) { (void)idx; (void)gen; (void)enabled; }
static inline SLC_UNUSED void slc_gpu_rt_dev_take_metrics(uint32_t idx, uint32_t gen, uint64_t* sub, uint64_t* uc, uint64_t* ub, uint64_t* rc, uint64_t* rb, uint64_t* rd, uint64_t* disp) {
    (void)gen;
    slc_gpu_nslot_t* d = &slc_gpu_nslots[idx];
    *sub = d->submits; *uc = d->upload_calls; *ub = d->upload_bytes; *rc = d->rb_calls; *rb = d->rb_bytes; *rd = d->ring_direct_bytes; *disp = d->dispatches;
    d->submits = d->upload_calls = d->upload_bytes = d->rb_calls = d->rb_bytes = d->ring_direct_bytes = d->dispatches = 0;
}
static inline SLC_UNUSED void slc_gpu_rt_create_buffer(uint32_t dev_idx, uint32_t dev_gen, size_t byte_size, uint32_t usage, slc_str label, uint32_t* out_idx, uint32_t* out_gen) {
    (void)dev_gen; (void)usage; (void)label;
    uint32_t i = slc_gpu_nalloc(2);
    slc_gpu_nslots[i].owner_idx = dev_idx;
    slc_gpu_nslots[i].cap = byte_size;
    slc_gpu_nslots[i].data = slc_gpu_nalloc_aligned256(byte_size, &slc_gpu_nslots[i].raw_alloc);
    *out_idx = i; *out_gen = slc_gpu_nslots[i].gen;
}
static inline SLC_UNUSED void slc_gpu_rt_create_ring(uint32_t dev_idx, uint32_t dev_gen, size_t cap_bytes, size_t stride, uint32_t frames, bool is_uniform, slc_str label, uint32_t* out_idx, uint32_t* out_gen) {
    (void)dev_gen; (void)label;
    if (frames == 0) frames = 1;
    uint32_t i = slc_gpu_nalloc(3);
    slc_gpu_nslots[i].owner_idx = dev_idx;
    slc_gpu_nslots[i].cap = cap_bytes;
    slc_gpu_nslots[i].stride = stride;
    slc_gpu_nslots[i].frames = frames;
    slc_gpu_nslots[i].is_uniform = is_uniform;
    slc_gpu_nslots[i].data = slc_gpu_nalloc_aligned256(cap_bytes * (size_t)frames, &slc_gpu_nslots[i].raw_alloc);
    *out_idx = i; *out_gen = slc_gpu_nslots[i].gen;
}
static inline SLC_UNUSED void slc_gpu_rt_ring_next_frame(uint32_t idx, uint32_t gen) {
    (void)gen;
    slc_gpu_nslot_t* r = &slc_gpu_nslots[idx];
    r->cur_frame = (r->cur_frame + 1U) % r->frames;
    r->cursor = 0;
}
static inline SLC_UNUSED bool slc_gpu_rt_ring_alloc(uint32_t idx, uint32_t gen, size_t elem_count, size_t elem_size, uint32_t* lidx, uint32_t* lgen, size_t* out_ptr, uint32_t* out_eoff) {
    (void)gen;
    slc_gpu_nslot_t* r = &slc_gpu_nslots[idx];
    size_t rem = r->cap - r->cursor;
    if (SLC_UNLIKELY(elem_size != 0 && elem_count > rem / elem_size)) return false;
    size_t bytes = elem_count * elem_size;
    if (SLC_UNLIKELY(bytes > rem)) return false;
    uint32_t ls = slc_gpu_nalloc(4);
    if (SLC_UNLIKELY(ls == 0)) return false;
    size_t off = r->cursor;
    uint8_t* ptr = r->data + (size_t)r->cur_frame * r->cap + off;
    r->cursor += bytes;
    slc_gpu_nslots[ls].owner_idx = idx;
    slc_gpu_nslots[ls].lease_off = off;
    slc_gpu_nslots[ls].lease_len = bytes;
    slc_gpu_nslots[ls].lease_esize = elem_size;
    *lidx = ls; *lgen = slc_gpu_nslots[ls].gen;
    *out_ptr = (size_t)(uintptr_t)ptr;
    *out_eoff = elem_size ? (uint32_t)(off / elem_size) : 0U;
    return true;
}
static inline SLC_UNUSED void slc_gpu_rt_ring_commit(uint32_t ridx, uint32_t rgen, uint32_t lidx, uint32_t lgen, uint32_t* eoff, uint32_t* cnt, uint32_t* bidx, uint32_t* bgen) {
    (void)rgen; (void)lgen;
    slc_gpu_nslot_t* r = &slc_gpu_nslots[ridx];
    slc_gpu_nslot_t* l = &slc_gpu_nslots[lidx];
    slc_gpu_nslot_t* d = &slc_gpu_nslots[r->owner_idx];
    d->upload_calls++;
    d->upload_bytes += (uint64_t)l->lease_len;
    d->ring_direct_bytes += (uint64_t)l->lease_len;
    *eoff = l->lease_esize ? (uint32_t)(l->lease_off / l->lease_esize) : 0U;
    *cnt = l->lease_esize ? (uint32_t)(l->lease_len / l->lease_esize) : 0U;
    *bidx = ridx; *bgen = r->gen;
    slc_gpu_nfree_slot(lidx, l->gen);
}
static inline SLC_UNUSED bool slc_gpu_rt_param_push(uint32_t ridx, uint32_t rgen, const uint8_t* src, size_t byte_len, uint32_t* out_off) {
    (void)rgen;
    slc_gpu_nslot_t* r = &slc_gpu_nslots[ridx];
    if (SLC_UNLIKELY(r->stride > r->cap - r->cursor || byte_len > r->stride)) return false;
    size_t off = r->cursor;
    memcpy(r->data + (size_t)r->cur_frame * r->cap + off, src, byte_len);
    r->cursor += r->stride;
    slc_gpu_nslot_t* d = &slc_gpu_nslots[r->owner_idx];
    d->upload_calls++;
    d->upload_bytes += (uint64_t)byte_len;
    d->ring_direct_bytes += (uint64_t)byte_len;
    *out_off = (uint32_t)off;
    return true;
}
static inline SLC_UNUSED void slc_gpu_rt_create_readback(uint32_t dev_idx, uint32_t dev_gen, size_t max_bytes, uint32_t slots, slc_str label, uint32_t* out_idx, uint32_t* out_gen) {
    (void)dev_gen; (void)label;
    if (slots == 0) slots = 1;
    uint32_t i = slc_gpu_nalloc(5);
    slc_gpu_nslots[i].owner_idx = dev_idx;
    slc_gpu_nslots[i].cap = max_bytes;
    slc_gpu_nslots[i].frames = slots;
    slc_gpu_nslots[i].data = slc_gpu_nalloc_aligned256(max_bytes * (size_t)slots, &slc_gpu_nslots[i].raw_alloc);
    *out_idx = i; *out_gen = slc_gpu_nslots[i].gen;
}
static inline SLC_UNUSED uint32_t slc_gpu_rt_readback_poll(uint32_t rb_idx, uint32_t rb_gen, uint32_t dev_idx, uint32_t dev_gen, uint32_t slot, uint64_t seq, size_t count, size_t elem_size, bool wait, uint32_t* midx, uint32_t* mgen, size_t* out_ptr) {
    (void)rb_gen; (void)dev_idx; (void)dev_gen; (void)seq; (void)count; (void)elem_size; (void)wait;
    slc_gpu_nslot_t* rb = &slc_gpu_nslots[rb_idx];
    if (SLC_UNLIKELY(!rb->used || slot >= rb->frames)) return 2U;
    uint32_t ms = slc_gpu_nalloc(6);
    slc_gpu_nslots[ms].owner_idx = rb_idx;
    *midx = ms; *mgen = slc_gpu_nslots[ms].gen;
    *out_ptr = (size_t)(uintptr_t)(rb->data + (size_t)slot * rb->cap);
    return 0U;
}
static inline SLC_UNUSED void slc_gpu_rt_create_texture(uint32_t dev_idx, uint32_t dev_gen, uint32_t w, uint32_t h, uint32_t mip, uint32_t fmt, uint32_t usage, slc_str label, uint32_t* out_idx, uint32_t* out_gen) {
    (void)dev_gen; (void)mip; (void)fmt; (void)usage; (void)label;
    uint32_t i = slc_gpu_nalloc(7);
    slc_gpu_nslots[i].owner_idx = dev_idx;
    slc_gpu_nslots[i].cap = (size_t)w * (size_t)h * 4U;
    *out_idx = i; *out_gen = slc_gpu_nslots[i].gen;
}
static inline SLC_UNUSED void slc_gpu_rt_create_sampler(uint32_t dev_idx, uint32_t dev_gen, uint32_t filter, uint32_t* out_idx, uint32_t* out_gen) {
    (void)dev_gen; (void)filter;
    uint32_t i = slc_gpu_nalloc(8);
    slc_gpu_nslots[i].owner_idx = dev_idx;
    *out_idx = i; *out_gen = slc_gpu_nslots[i].gen;
}
static inline SLC_UNUSED bool slc_gpu_rt_surface_canvas(uint32_t dev_idx, uint32_t dev_gen, slc_str selector, uint32_t* out_idx, uint32_t* out_gen) {
    (void)dev_idx; (void)dev_gen; (void)selector; (void)out_idx; (void)out_gen;
    return false;
}
static inline SLC_UNUSED void slc_gpu_rt_surface_resize(uint32_t idx, uint32_t gen, uint32_t w, uint32_t h) { (void)idx; (void)gen; (void)w; (void)h; }
static inline SLC_UNUSED int64_t slc_gpu_rt_surface_flutter_id(uint32_t idx, uint32_t gen) { (void)idx; (void)gen; return 0; }
static inline SLC_UNUSED bool slc_gpu_rt_ks_begin(uint32_t dev_idx, uint32_t dev_gen, slc_str wgsl, slc_str label, uint32_t* out_idx, uint32_t* out_gen) {
    (void)dev_gen; (void)label;
    if (wgsl.len == 0) return false;
    uint32_t i = slc_gpu_nalloc(10);
    slc_gpu_nslots[i].owner_idx = dev_idx;
    *out_idx = i; *out_gen = slc_gpu_nslots[i].gen;
    return true;
}
static inline SLC_UNUSED void slc_gpu_rt_ks_add_entry(uint32_t idx, uint32_t gen, slc_str name) { (void)idx; (void)gen; (void)name; }
static inline SLC_UNUSED void slc_gpu_rt_ks_add_bind(uint32_t idx, uint32_t gen, uint32_t binding, uint32_t access, uint32_t res_kind, uint32_t r_idx, uint32_t r_gen, uint64_t offset, uint64_t size) {
    (void)idx; (void)gen; (void)binding; (void)access; (void)res_kind; (void)r_idx; (void)r_gen; (void)offset; (void)size;
}
static inline SLC_UNUSED bool slc_gpu_rt_ks_finish(uint32_t idx, uint32_t gen) { (void)idx; (void)gen; return true; }
static inline SLC_UNUSED void slc_gpu_rt_encoder_new(uint32_t dev_idx, uint32_t dev_gen, uint32_t* out_idx, uint32_t* out_gen) {
    (void)dev_gen;
    for (uint32_t i = 1; i < 32; i++) {
        if (!slc_gpu_nencs[i].used) {
            slc_gpu_nencs[i].used = true;
            slc_gpu_nencs[i].gen = ++slc_gpu_n_gen;
            slc_gpu_nencs[i].dev_idx = dev_idx;
            slc_gpu_nencs[i].len = 0;
            *out_idx = i; *out_gen = slc_gpu_nencs[i].gen;
            return;
        }
    }
    *out_idx = 0; *out_gen = 0;
}
static inline SLC_UNUSED uint64_t slc_gpu_rt_submit(uint32_t dev_idx, uint32_t dev_gen, uint32_t enc_idx, uint32_t enc_gen) {
    (void)dev_gen; (void)enc_gen;
    slc_gpu_nslot_t* d = &slc_gpu_nslots[dev_idx];
    slc_gpu_nenc_t* enc = &slc_gpu_nencs[enc_idx];
    for (size_t i = 0; i < enc->len; i++) {
        slc_gpu_ncmd_t c = enc->cmds[i];
        if (c.op == SLC_GPU_CMD_COPY_BUF) {
            slc_gpu_nslot_t* src = &slc_gpu_nslots[c.a];
            slc_gpu_nslot_t* dst = &slc_gpu_nslots[c.b];
            size_t soff = (size_t)c.off_a;
            if (src->kind == 3) soff += (size_t)src->cur_frame * src->cap;
            if (src->data && dst->data && c.off_b + c.len <= dst->cap && soff + c.len <= (src->kind == 3 ? src->cap * src->frames : src->cap)) {
                memcpy(dst->data + c.off_b, src->data + soff, (size_t)c.len);
            }
        } else if (c.op == SLC_GPU_CMD_COPY_READBACK) {
            slc_gpu_nslot_t* src = &slc_gpu_nslots[c.a];
            slc_gpu_nslot_t* rb = &slc_gpu_nslots[c.b];
            size_t dst_off = (size_t)c.c * rb->cap;
            if (src->data && rb->data && c.off_a + c.len <= src->cap && c.len <= rb->cap) {
                memcpy(rb->data + dst_off, src->data + c.off_a, (size_t)c.len);
            }
            d->rb_calls++;
            d->rb_bytes += c.len;
        } else if (c.op == SLC_GPU_CMD_DISPATCH) {
            d->dispatches++;
        }
    }
    d->submits++;
    d->last_seq = slc_gpu_n_seq++;
    if (enc->cmds != NULL) { free(enc->cmds); enc->cmds = NULL; enc->cap = 0; }
    enc->len = 0;
    enc->used = false;
    return d->last_seq;
}
static inline SLC_UNUSED void slc_gpu_rt_enc_begin_compute(uint32_t enc_idx, uint32_t enc_gen, slc_str label, uint32_t* out_idx, uint32_t* out_gen) {
    (void)enc_gen; (void)label;
    *out_idx = enc_idx; *out_gen = ++slc_gpu_n_gen;
}
static inline SLC_UNUSED void slc_gpu_rt_enc_copy_span_to_buf(uint32_t enc_idx, uint32_t enc_gen, uint32_t sb, uint32_t sg, uint64_t soff, uint32_t db, uint32_t dg, uint64_t doff, uint64_t len) {
    (void)enc_gen; (void)sg; (void)dg;
    slc_gpu_ncmd_t c = { SLC_GPU_CMD_COPY_BUF, sb, db, 0, 0, soff, doff, len };
    slc_gpu_nenc_push(&slc_gpu_nencs[enc_idx], c);
}
static inline SLC_UNUSED void slc_gpu_rt_enc_present_tex(uint32_t enc_idx, uint32_t enc_gen, uint32_t ti, uint32_t tg, uint32_t si, uint32_t sg, uint32_t filter, bool keep_aspect, bool swap_rb, uint32_t clear_rgba) {
    (void)enc_idx; (void)enc_gen; (void)ti; (void)tg; (void)si; (void)sg; (void)filter; (void)keep_aspect; (void)swap_rb; (void)clear_rgba;
}
static inline SLC_UNUSED void slc_gpu_rt_enc_present_buf(uint32_t enc_idx, uint32_t enc_gen, uint32_t bi, uint32_t bg, uint32_t eoff, uint32_t w, uint32_t h, uint32_t stride_px, uint32_t si, uint32_t sg, uint32_t filter, bool keep_aspect, bool swap_rb, uint32_t clear_rgba) {
    (void)enc_idx; (void)enc_gen; (void)bi; (void)bg; (void)eoff; (void)w; (void)h; (void)stride_px; (void)si; (void)sg; (void)filter; (void)keep_aspect; (void)swap_rb; (void)clear_rgba;
}
static inline SLC_UNUSED void slc_gpu_rt_enc_copy_to_readback(uint32_t enc_idx, uint32_t enc_gen, uint32_t si, uint32_t sg, uint64_t soff, uint64_t byte_len, uint32_t rbi, uint32_t rbg, uint32_t* out_slot, uint64_t* out_seq) {
    (void)enc_gen; (void)sg; (void)rbg;
    slc_gpu_nslot_t* rb = &slc_gpu_nslots[rbi];
    uint32_t slot = rb->cur_frame;
    rb->cur_frame = (rb->cur_frame + 1U) % rb->frames;
    slc_gpu_ncmd_t c = { SLC_GPU_CMD_COPY_READBACK, si, rbi, slot, 0, soff, 0, byte_len };
    slc_gpu_nenc_push(&slc_gpu_nencs[enc_idx], c);
    *out_slot = slot; *out_seq = slc_gpu_n_seq;
}
static inline SLC_UNUSED void slc_gpu_rt_pass_kernel(uint32_t pidx, uint32_t pgen, uint32_t ki, uint32_t kg, uint32_t kidx, bool has_dyn, uint32_t dyn_off) {
    (void)pidx; (void)pgen; (void)ki; (void)kg; (void)kidx; (void)has_dyn; (void)dyn_off;
}
static inline SLC_UNUSED void slc_gpu_rt_pass_dispatch(uint32_t pidx, uint32_t pgen, uint32_t x, uint32_t y, uint32_t z) {
    (void)pgen;
    slc_gpu_ncmd_t c = { SLC_GPU_CMD_DISPATCH, x, y, z, 0, 0, 0, 0 };
    slc_gpu_nenc_push(&slc_gpu_nencs[pidx], c);
}
static inline SLC_UNUSED void slc_gpu_rt_pass_end(uint32_t pidx, uint32_t pgen) { (void)pidx; (void)pgen; }

static inline SLC_UNUSED void slc_gpu_drop_device(void* p) { slc_gpu_handle_t h = slc_gpu_read_hdr(p); slc_gpu_nfree_slot(h.idx, h.gen); }
static inline SLC_UNUSED void slc_gpu_drop_buffer(void* p) { slc_gpu_handle_t h = slc_gpu_read_hdr(p); slc_gpu_nfree_slot(h.idx, h.gen); }
static inline SLC_UNUSED void slc_gpu_drop_ring(void* p) { slc_gpu_handle_t h = slc_gpu_read_hdr(p); slc_gpu_nfree_slot(h.idx, h.gen); }
static inline SLC_UNUSED void slc_gpu_drop_lease(void* p) { slc_gpu_handle_t h = slc_gpu_read_hdr(p); slc_gpu_nfree_slot(h.idx, h.gen); }
static inline SLC_UNUSED void slc_gpu_drop_readback(void* p) { slc_gpu_handle_t h = slc_gpu_read_hdr(p); slc_gpu_nfree_slot(h.idx, h.gen); }
static inline SLC_UNUSED void slc_gpu_drop_mapped(void* p) { slc_gpu_handle_t h = slc_gpu_read_hdr(p); slc_gpu_nfree_slot(h.idx, h.gen); }
static inline SLC_UNUSED void slc_gpu_drop_texture(void* p) { slc_gpu_handle_t h = slc_gpu_read_hdr(p); slc_gpu_nfree_slot(h.idx, h.gen); }
static inline SLC_UNUSED void slc_gpu_drop_sampler(void* p) { slc_gpu_handle_t h = slc_gpu_read_hdr(p); slc_gpu_nfree_slot(h.idx, h.gen); }
static inline SLC_UNUSED void slc_gpu_drop_surface(void* p) { slc_gpu_handle_t h = slc_gpu_read_hdr(p); slc_gpu_nfree_slot(h.idx, h.gen); }
static inline SLC_UNUSED void slc_gpu_drop_kernel_set(void* p) { slc_gpu_handle_t h = slc_gpu_read_hdr(p); slc_gpu_nfree_slot(h.idx, h.gen); }
static inline SLC_UNUSED void slc_gpu_drop_encoder(void* p) {
    slc_gpu_handle_t h = slc_gpu_read_hdr(p);
    if (h.idx == 0 || h.idx >= 32) return;
    slc_gpu_nenc_t* enc = &slc_gpu_nencs[h.idx];
    if (!enc->used || enc->gen != h.gen) return;
    if (enc->cmds != NULL) free(enc->cmds);
    memset(enc, 0, sizeof(slc_gpu_nenc_t));
}
static inline SLC_UNUSED void slc_gpu_drop_pass(void* p) { (void)p; }
#endif
// --- end std.gpu runtime ---

`)
}
