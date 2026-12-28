// The WebGPU host of a program built with `slc build --target=wasm32-webgpu`.
// The program records its commands into a tape in the Wasm memory, and `submit_tape` runs it.
export const CMD_END = 0;
export const CMD_WRITE_BUF = 1;
export const CMD_BEGIN_COMPUTE = 2;
export const CMD_SET_KERNEL = 3;
export const CMD_SET_KERNEL_DYN = 4;
export const CMD_DISPATCH = 5;
export const CMD_END_COMPUTE = 6;
export const CMD_COPY_BUF = 7;
export const CMD_PRESENT_BUF = 8;
export const CMD_PRESENT_TEX = 9;
export const CMD_COPY_READBACK = 10;

// Draws a texture or a buffer of packed RGBA8 pixels over the whole viewport. It filters by itself,
// so that it works for a buffer and for a texture format that has no filtering.
const blitWgsl = (isBuffer) => `
struct Blit { origin: vec2<f32>, extent: vec2<f32>, size: vec2<u32>, offset: u32, stride: u32, linear: u32, swapRB: u32 }
@group(0) @binding(0) var<uniform> blit: Blit;
@group(0) @binding(1) var${isBuffer ? '<storage, read> src: array<u32>' : ' src: texture_2d<f32>'};
fn texel(at: vec2<i32>) -> vec4<f32> {
  let c = vec2<u32>(clamp(at, vec2<i32>(0), vec2<i32>(blit.size) - 1));
  return ${isBuffer ? 'unpack4x8unorm(src[blit.offset + c.y * blit.stride + c.x])' : 'textureLoad(src, c, 0)'};
}
@vertex fn vs(@builtin(vertex_index) i: u32) -> @builtin(position) vec4<f32> {
  return vec4<f32>(f32((i << 1u) & 2u) * 2.0 - 1.0, f32(i & 2u) * 2.0 - 1.0, 0.0, 1.0);
}
@fragment fn fs(@builtin(position) p: vec4<f32>) -> @location(0) vec4<f32> {
  let at = (p.xy - blit.origin) / blit.extent * vec2<f32>(blit.size);
  var c: vec4<f32>;
  if (blit.linear != 0u) {
    let base = floor(at - 0.5);
    let f = at - 0.5 - base;
    let b = vec2<i32>(base);
    c = mix(mix(texel(b), texel(b + vec2<i32>(1, 0)), f.x), mix(texel(b + vec2<i32>(0, 1)), texel(b + vec2<i32>(1, 1)), f.x), f.y);
  } else {
    c = texel(vec2<i32>(floor(at)));
  }
  return vec4<f32>(select(c.rgb, c.bgr, blit.swapRB != 0u), 1.0);
}
`;

const PRESENT_LINEAR = 1;
const PRESENT_KEEP_ASPECT = 2;
const PRESENT_SWAP_RB = 4;

export function createWebGpuImports(getMemory, gpuCtx) {
  const { device, queue, GPUBufferUsage = { STORAGE: 0x80, UNIFORM: 0x40, COPY_SRC: 0x04, COPY_DST: 0x08, MAP_READ: 0x01 }, GPUMapMode = { READ: 0x01 }, GPUTextureUsage = { TEXTURE_BINDING: 0x04, STORAGE_BINDING: 0x08, RENDER_ATTACHMENT: 0x10, COPY_SRC: 0x01, COPY_DST: 0x02 } } = gpuCtx;
  const handles = [null, { device, queue }];
  const freeIds = [];
  const allocHandle = (obj) => {
    const id = freeIds.length ? freeIds.pop() : handles.length;
    handles[id] = obj;
    return id;
  };
  const dropHandle = (id) => {
    const obj = handles[id];
    handles[id] = null;
    if (id > 1) freeIds.push(id);
    return obj;
  };

  let u8 = null;
  let u32 = null;
  const syncViews = () => {
    const mem = getMemory();
    if (!u8 || u8.byteLength === 0 || u8.buffer !== mem.buffer) {
      u8 = new Uint8Array(mem.buffer);
      u32 = new Uint32Array(mem.buffer);
    }
  };
  const dec = new TextDecoder();
  const readStr = (ptr, len) => {
    syncViews();
    return dec.decode(u8.subarray(ptr, ptr + len));
  };
  // A buffer has a multiple of 4 bytes, as copies need it.
  const align4 = (n) => (n + 3) & ~3;

  // Draws `source`, which is a texture or a buffer, to the canvas of the surface `surf`.
  const present = (enc, surf, source, isBuffer, offset, w, h, stride, flags, clear) => {
    const { device, queue } = surf;
    const key = isBuffer ? 'buffer' : 'texture';
    let blit = surf.blits[key];
    if (!blit) {
      const module = device.createShaderModule({ code: blitWgsl(isBuffer) });
      const pipeline = device.createRenderPipeline({
        layout: 'auto',
        vertex: { module, entryPoint: 'vs' },
        fragment: { module, entryPoint: 'fs', targets: [{ format: surf.format }] },
      });
      const params = device.createBuffer({ size: 48, usage: GPUBufferUsage.UNIFORM | GPUBufferUsage.COPY_DST });
      blit = surf.blits[key] = { pipeline, params, source: null, group: null };
    }
    if (blit.source !== source) {
      blit.source = source;
      blit.group = device.createBindGroup({
        layout: blit.pipeline.getBindGroupLayout(0),
        entries: [
          { binding: 0, resource: { buffer: blit.params } },
          { binding: 1, resource: isBuffer ? { buffer: source } : source.createView() },
        ],
      });
    }
    const target = surf.ctx.getCurrentTexture();
    let vw = target.width, vh = target.height;
    if (flags & PRESENT_KEEP_ASPECT) {
      const scale = Math.min(vw / w, vh / h);
      vw = Math.max(1, Math.round(w * scale));
      vh = Math.max(1, Math.round(h * scale));
    }
    const vx = (target.width - vw) >> 1, vy = (target.height - vh) >> 1;
    const f = surf.blitF32, u = surf.blitU32;
    f[0] = vx; f[1] = vy; f[2] = vw; f[3] = vh;
    u[4] = w; u[5] = h; u[6] = offset; u[7] = stride;
    u[8] = flags & PRESENT_LINEAR; u[9] = flags & PRESENT_SWAP_RB;
    queue.writeBuffer(blit.params, 0, u);
    const pass = enc.beginRenderPass({
      colorAttachments: [{
        view: target.createView(), loadOp: 'clear', storeOp: 'store',
        clearValue: { r: (clear >>> 24) / 255, g: ((clear >>> 16) & 255) / 255, b: ((clear >>> 8) & 255) / 255, a: (clear & 255) / 255 },
      }],
    });
    pass.setPipeline(blit.pipeline);
    pass.setBindGroup(0, blit.group);
    pass.setViewport(vx, vy, vw, vh, 0, 1);
    pass.draw(3);
    pass.end();
  };

  // Reads the staging buffer of a submitted copy into the Wasm memory, and then sets the status.
  const finishReadback = ({ ring, stage, byteLen, dstPtr, statusPtr }) => {
    const done = (status) => {
      if (ring.dropped) { stage.destroy(); return; } // the program has freed the memory
      ring.free.push(stage);
      syncViews();
      u32[statusPtr >>> 2] = status;
    };
    stage.mapAsync(GPUMapMode.READ, 0, align4(byteLen)).then(() => {
      if (!ring.dropped) {
        syncViews();
        u8.set(new Uint8Array(stage.getMappedRange(0, align4(byteLen)), 0, byteLen), dstPtr);
      }
      stage.unmap();
      done(1);
    }, () => done(2));
  };

  const makeUsage = (kind) => {
    if (kind === 1) return GPUBufferUsage.STORAGE | GPUBufferUsage.COPY_SRC | GPUBufferUsage.COPY_DST;
    if (kind === 2) return GPUBufferUsage.STORAGE | GPUBufferUsage.COPY_SRC | GPUBufferUsage.COPY_DST;
    if (kind === 3) return GPUBufferUsage.UNIFORM | GPUBufferUsage.COPY_DST;
    if (kind === 4) return GPUBufferUsage.MAP_READ | GPUBufferUsage.COPY_DST;
    return GPUBufferUsage.STORAGE | GPUBufferUsage.COPY_SRC | GPUBufferUsage.COPY_DST;
  };

  const texFormat = (fmt) => {
    switch (fmt) {
      case 0: return 'rgba8unorm';
      case 1: return 'bgra8unorm';
      case 2: return 'rgba8uint';
      case 3: return 'rgba16float';
      case 4: return 'r32uint';
      case 5: return 'r32float';
      case 6: return 'depth24plus';
      case 7: return 'depth32float';
      default: return 'rgba8unorm';
    }
  };

  const sampleType = (format) => {
    if (format.endsWith('uint')) return 'uint';
    if (format.startsWith('depth')) return 'depth';
    return format === 'r32float' ? 'unfilterable-float' : 'float';
  };

  return {
    slc_gpu: {
      create_buffer(devId, byteSize, usageKind) {
        const { device } = handles[devId];
        const desc = { size: align4(Math.max(byteSize, 16)), usage: makeUsage(usageKind) };
        // a readback ring takes a staging buffer for each copy, as one that is mapped cannot be written
        if (usageKind === 4) return allocHandle({ device, desc, free: [], dropped: false });
        return allocHandle(device.createBuffer(desc));
      },
      drop_buffer(id) {
        const obj = dropHandle(id);
        if (!obj) return;
        if (!obj.free) { obj.destroy(); return; }
        obj.dropped = true;
        for (const stage of obj.free) stage.destroy();
      },
      create_texture(devId, w, h, mip, fmt, usageBits) {
        const { device } = handles[devId];
        // `TextureUsage` of gpu.slc, whose first field is the highest bit
        let usage = 0;
        if ((usageBits >>> 31) & 1) usage |= GPUTextureUsage.TEXTURE_BINDING;
        if ((usageBits >>> 29) & 3) usage |= GPUTextureUsage.STORAGE_BINDING;
        if ((usageBits >>> 28) & 1) usage |= GPUTextureUsage.RENDER_ATTACHMENT;
        if ((usageBits >>> 27) & 1) usage |= GPUTextureUsage.COPY_SRC;
        if ((usageBits >>> 26) & 1) usage |= GPUTextureUsage.COPY_DST;
        return allocHandle(device.createTexture({ size: [w, h, 1], mipLevelCount: Math.max(mip, 1), format: texFormat(fmt), usage }));
      },
      drop_texture(id) { dropHandle(id)?.destroy?.(); },
      create_sampler(devId, filter) {
        const { device } = handles[devId];
        const mode = filter === 1 ? 'linear' : 'nearest';
        return allocHandle(device.createSampler({ magFilter: mode, minFilter: mode }));
      },
      drop_sampler(id) { dropHandle(id); },
      surface_canvas(devId, ptr, len) {
        const { device, queue } = handles[devId];
        const selector = readStr(ptr, len);
        const canvas = typeof document !== 'undefined' ? document.querySelector(selector) : null;
        if (!canvas) return 0;
        const ctx = canvas.getContext('webgpu');
        if (!ctx) return 0;
        const format = typeof navigator !== 'undefined' && navigator.gpu?.getPreferredCanvasFormat ? navigator.gpu.getPreferredCanvasFormat() : 'bgra8unorm';
        ctx.configure({ device, format, alphaMode: 'opaque' });
        const params = new ArrayBuffer(48);
        return allocHandle({ device, queue, ctx, canvas, format, blits: {}, blitF32: new Float32Array(params), blitU32: new Uint32Array(params) });
      },
      surface_resize(id, w, h) {
        const s = handles[id];
        if (s && s.canvas) { s.canvas.width = w; s.canvas.height = h; }
      },
      drop_surface(id) {
        const s = dropHandle(id);
        if (!s) return;
        for (const blit of Object.values(s.blits)) blit.params.destroy();
        s.ctx.unconfigure();
      },
      ks_begin(devId, wgslPtr, wgslLen) {
        const { device } = handles[devId];
        const module = device.createShaderModule({ code: readStr(wgslPtr, wgslLen) });
        return allocHandle({ device, module, entries: [], layoutEntries: [], groupEntries: [], pipes: [], group: null });
      },
      ks_add_entry(id, ptr, len) {
        handles[id].entries.push(readStr(ptr, len));
      },
      ks_add_bind(id, binding, access, resKind, rId, offset, size) {
        const ks = handles[id];
        const res = handles[rId];
        if (resKind <= 1) {
          const type = access === 0 ? 'storage' : access === 1 ? 'read-only-storage' : 'uniform';
          ks.layoutEntries.push({ binding, visibility: 4 /* COMPUTE */, buffer: { type, hasDynamicOffset: access === 3 } });
          ks.groupEntries.push({ binding, resource: { buffer: res, offset, size: size || undefined } });
        } else if (resKind === 2) {
          ks.layoutEntries.push({ binding, visibility: 4, ...(access === 4 ? { storageTexture: { access: 'write-only', format: res.format } } : { texture: { sampleType: sampleType(res.format) } }) });
          ks.groupEntries.push({ binding, resource: res.createView() });
        } else if (resKind === 3) {
          ks.layoutEntries.push({ binding, visibility: 4, sampler: {} });
          ks.groupEntries.push({ binding, resource: res });
        }
      },
      ks_finish(id) {
        const ks = handles[id];
        const bgl = ks.device.createBindGroupLayout({ entries: ks.layoutEntries });
        const layout = ks.device.createPipelineLayout({ bindGroupLayouts: [bgl] });
        ks.pipes = ks.entries.map((entryPoint) => ks.device.createComputePipeline({ layout, compute: { module: ks.module, entryPoint } }));
        ks.group = ks.device.createBindGroup({ layout: bgl, entries: ks.groupEntries });
        return 1;
      },
      drop_kernel_set(id) { dropHandle(id); },
      submit_tape(devId, tapeBytePtr, tapeWordLen) {
        syncViews();
        const { device, queue } = handles[devId];
        const enc = device.createCommandEncoder();
        const readbacks = [];
        let pass = null;
        let i = tapeBytePtr >>> 2;
        const end = i + tapeWordLen;

        while (i < end) {
          const op = u32[i++];
          switch (op) {
            case CMD_WRITE_BUF: {
              const buf = handles[u32[i++]];
              const dstOff = u32[i++];
              const srcPtr = u32[i++];
              const byteLen = u32[i++];
              // 5-arg writeBuffer: reads directly from cached Wasm linear memory view (0 JS allocs).
              queue.writeBuffer(buf, dstOff, u8, srcPtr, align4(byteLen));
              break;
            }
            case CMD_BEGIN_COMPUTE:
              pass = enc.beginComputePass();
              break;
            case CMD_SET_KERNEL: {
              const ks = handles[u32[i++]];
              const kIdx = u32[i++];
              pass.setPipeline(ks.pipes[kIdx]);
              pass.setBindGroup(0, ks.group);
              break;
            }
            case CMD_SET_KERNEL_DYN: {
              const ks = handles[u32[i++]];
              const kIdx = u32[i++];
              const dynOffWordIdx = i++;
              pass.setPipeline(ks.pipes[kIdx]);
              // 5-arg setBindGroup: reads dynamic offset directly from tape u32 slot (0 JS array allocs).
              pass.setBindGroup(0, ks.group, u32, dynOffWordIdx, 1);
              break;
            }
            case CMD_DISPATCH:
              pass.dispatchWorkgroups(u32[i++], u32[i++], u32[i++]);
              break;
            case CMD_END_COMPUTE:
              pass.end();
              pass = null;
              break;
            case CMD_COPY_BUF: {
              const src = handles[u32[i++]], srcOff = u32[i++];
              const dst = handles[u32[i++]], dstOff = u32[i++], len = u32[i++];
              enc.copyBufferToBuffer(src, srcOff, dst, dstOff, len);
              break;
            }
            case CMD_PRESENT_BUF: {
              const buf = handles[u32[i++]], surf = handles[u32[i++]];
              const flags = u32[i++], clear = u32[i++];
              const offset = u32[i++], w = u32[i++], h = u32[i++], stride = u32[i++];
              present(enc, surf, buf, true, offset, w, h, stride, flags, clear);
              break;
            }
            case CMD_PRESENT_TEX: {
              const tex = handles[u32[i++]], surf = handles[u32[i++]];
              const flags = u32[i++], clear = u32[i++];
              present(enc, surf, tex, false, 0, tex.width, tex.height, 0, flags, clear);
              break;
            }
            case CMD_COPY_READBACK: {
              const src = handles[u32[i++]], srcOff = u32[i++];
              const ring = handles[u32[i++]], byteLen = u32[i++];
              const dstPtr = u32[i++], statusPtr = u32[i++];
              const stage = ring.free.pop() ?? ring.device.createBuffer(ring.desc);
              enc.copyBufferToBuffer(src, srcOff, stage, 0, align4(byteLen));
              readbacks.push({ ring, stage, byteLen, dstPtr, statusPtr });
              break;
            }
            case CMD_END:
              i = end;
              break;
          }
        }
        queue.submit([enc.finish()]);
        for (const rb of readbacks) finishReadback(rb);
      },
    },
  };
}

export async function bootSilicaWebGpu(wasmUrl, opts = {}) {
  if (!navigator.gpu) throw new Error('WebGPU is not supported in this browser');
  const adapter = await navigator.gpu.requestAdapter({ powerPreference: opts.powerPreference || 'high-performance' });
  if (!adapter) throw new Error('No WebGPU adapter found');
  const requiredLimits = {};
  // the limits are properties of the prototype, so the object itself does not work as the argument
  for (const name in adapter.limits) {
    if (typeof adapter.limits[name] === 'number') requiredLimits[name] = adapter.limits[name];
  }
  const device = await adapter.requestDevice({ requiredLimits });
  let memory = null;
  const gpuImports = createWebGpuImports(() => memory, { device, queue: device.queue });
  const text = (ptr, len) => new TextDecoder().decode(new Uint8Array(memory.buffer, ptr, len)).trimEnd();
  const envImports = opts.env || {
    slc_write_stdout(ptr, len) { const s = text(ptr, len); if (s) console.log(s); },
    slc_write_stderr(ptr, len) { const s = text(ptr, len); if (s) console.error(s); },
    slc_exit(code) { throw new Error('slc_exit(' + code + ')'); },
  };
  const { instance } = await WebAssembly.instantiateStreaming(fetch(wasmUrl), { ...gpuImports, env: envImports, math: Math });
  memory = instance.exports.memory;
  return instance.exports;
}
