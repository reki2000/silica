// Runs the WebGPU host of `slc build --target=wasm32-webgpu` on a stand-in device.
// usage: node webgpu.test.mjs app.webgpu.mjs [app.wasm]
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { pathToFileURL } from 'node:url';

const { createWebGpuImports } = await import(pathToFileURL(process.argv[2]).href);
const calls = [];
const count = (name) => calls.filter((c) => c[0] === name).length;
const buffers = [];
const device = {
  createBuffer(desc) {
    const buf = {
      desc, mapped: false, destroyed: false,
      async mapAsync() { assert.ok(!buf.mapped); buf.mapped = true; },
      getMappedRange: (off, len) => new Uint8Array(len).fill(0xAB).buffer,
      unmap() { buf.mapped = false; },
      destroy() { buf.destroyed = true; },
    };
    buffers.push(buf);
    return buf;
  },
  createTexture: (d) => ({ width: d.size[0], height: d.size[1], format: d.format, usage: d.usage, createView: () => ({}), destroy() {} }),
  createSampler: () => ({}),
  createShaderModule: () => ({}),
  createBindGroupLayout: (d) => { calls.push(['layout', d.entries]); return {}; },
  createPipelineLayout: () => ({}),
  createComputePipeline: () => ({}),
  createRenderPipeline: () => ({ getBindGroupLayout: () => ({}) }),
  createBindGroup: () => ({}),
  createCommandEncoder: () => ({
    copyBufferToBuffer(src, srcOff, dst) { assert.ok(!dst.mapped, 'a copy into a mapped buffer'); calls.push(['copy']); },
    beginComputePass: () => ({
      setPipeline() {},
      setBindGroup: (...a) => calls.push(['setBindGroup', a.length, a.length === 5 ? a[2][a[3]] : 0]),
      dispatchWorkgroups: (...a) => calls.push(['dispatch', ...a]),
      end() {},
    }),
    beginRenderPass: () => ({ setPipeline() {}, setBindGroup() {}, setViewport: (...a) => calls.push(['viewport', ...a]), draw() {}, end() {} }),
    finish: () => ({}),
  }),
};
const queue = {
  writeBuffer: (...a) => calls.push(['write', a.length, a[4]]),
  submit: () => calls.push(['submit']),
};
globalThis.document = {
  querySelector: () => ({ getContext: () => ({ configure() {}, unconfigure() {}, getCurrentTexture: () => ({ width: 200, height: 96, createView: () => ({}) }) }) }),
};
const settle = () => new Promise((resolve) => setTimeout(resolve, 5));

// a tape that has commands after the copy to a readback ring
const memory = new WebAssembly.Memory({ initial: 1 });
const u32 = new Uint32Array(memory.buffer);
const gpu = createWebGpuImports(() => memory, { device, queue }).slc_gpu;
const a = gpu.create_buffer(1, 64, 1), b = gpu.create_buffer(1, 64, 2), ring = gpu.create_buffer(1, 14, 4);
const tape = [1, b, 0, 1024, 7, 10, a, 0, ring, 14, 4096, 4092, 7, b, 0, a, 0, 8, 0];
u32.set(tape, 512);
gpu.submit_tape(1, 2048, tape.length);
assert.deepEqual(calls, [['write', 5, 8], ['copy'], ['copy'], ['submit']]);
u32[4092 / 4] = 0;
gpu.submit_tape(1, 2048, tape.length); // the first copy is still in flight
await settle();
assert.equal(u32[4092 / 4], 1);
assert.equal(new Uint8Array(memory.buffer)[4096 + 13], 0xAB);
assert.equal(new Uint8Array(memory.buffer)[4096 + 14], 0);
u32[4092 / 4] = 0;
gpu.submit_tape(1, 2048, tape.length);
gpu.drop_buffer(ring);
await settle();
assert.equal(u32[4092 / 4], 0, 'a write to memory that the program has freed');
assert.ok(buffers.filter((x) => x.desc.size === 16).every((x) => x.destroyed));

if (process.argv[3]) {
  calls.length = 0;
  let mem = null;
  const env = { slc_write_stdout() {}, slc_write_stderr() {}, slc_exit() { throw new Error('exit'); } };
  const { instance } = await WebAssembly.instantiate(await readFile(process.argv[3]), { ...createWebGpuImports(() => mem, { device, queue }), env });
  const app = instance.exports;
  mem = app.memory;
  const at = app.slc_alloc(16);
  new Uint8Array(mem.buffer, at, 16).fill(0);
  assert.equal(app.app_init(at), 1);
  assert.equal(calls.find((c) => c[0] === 'layout')[1].length, 4);
  for (let i = 0; i < 5; i++) app.app_frame(at, i);
  assert.equal(count('submit'), 5);
  assert.deepEqual(calls.find((c) => c[0] === 'setBindGroup'), ['setBindGroup', 5, 256]);
  assert.deepEqual(calls.find((c) => c[0] === 'dispatch'), ['dispatch', 8, 6, 1]);
  assert.deepEqual(calls.find((c) => c[0] === 'viewport'), ['viewport', 36, 0, 128, 96, 0, 1]);
  await settle();
  assert.equal(app.app_result(at) >>> 0, 0xABABABAB);
  app.app_close(at);
}
console.log('WEBGPU_HOST_OK');
