package codegen

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"silica/internal/ast"
	"silica/internal/hir"
	"silica/internal/parser"
	"silica/internal/span"
)

func checkGpuProg(t *testing.T, src string) *hir.Program {
	t.Helper()
	diags := &span.DiagBag{}
	f := parser.Parse(span.FileID(1), src, diags)
	prog := hir.CheckFiles([]*ast.File{f}, diags)
	if diags.HasErrors() {
		t.Fatalf("HIR check failed: %+v", diags.Items)
	}
	return prog
}

func TestNonGpuProgramOmitsGpuRuntime(t *testing.T) {
	prog := checkGpuProg(t, "package plain\npub fn main() { os.println(\"hi\") }\n")
	if prog.UsesGpu {
		t.Fatal("expected UsesGpu == false")
	}
	csrc, err := EmitC23(prog)
	if err != nil {
		t.Fatalf("EmitC23: %v", err)
	}
	if strings.Contains(csrc, "slc_gpu_rt_") {
		t.Fatal("non-GPU program unexpectedly emitted slc_gpu_rt_ runtime")
	}
}

func TestGpuNativeDebugAndWasmWebGpu(t *testing.T) {
	src := `package gpu_test
import std.gpu

@repr(c)
@gpu_layout(uniform)
pub struct Params {
    count u32
    _pad0 u32
    _pad1 u32
    _pad2 u32
}

pub fn main() {
    var cfg = gpu.DeviceConfig.defaults
    var dev = gpu.open(cfg) ?? os.exit(1)
    var dst = gpu.Buffer[u32].storage_rw(mut dev, 4, "dst")
    var ring = gpu.Ring[u32].new(mut dev, 4, 2, "stage")
    var pr = gpu.ParamRing[Params].new(mut dev, 4, 2, "params")
    var rb = gpu.ReadbackRing[u32].new(mut dev, 4, 2, "rb")

    ring.next_frame()
    pr.next_frame()
    var lease = ring.alloc(2) ?? os.exit(1)
    let s = lease.slice()
    s[0] = 0x11223344
    s[1] = 0x55667788
    let span = ring.commit(move lease)
    assert_true(ring.alloc(100) == none)
    let _off = pr.push(Params{count: 2, _pad0: 0, _pad1: 0, _pad2: 0}) ?? os.exit(1)
    let _o1 = pr.push(Params{count: 3, _pad0: 0, _pad1: 0, _pad2: 0}) ?? os.exit(1)
    let _o2 = pr.push(Params{count: 4, _pad0: 0, _pad1: 0, _pad2: 0}) ?? os.exit(1)
    let _o3 = pr.push(Params{count: 5, _pad0: 0, _pad1: 0, _pad2: 0}) ?? os.exit(1)
    assert_true(pr.push(Params{count: 6, _pad0: 0, _pad1: 0, _pad2: 0}) == none)

    var enc = dev.encoder()
    enc.copy_buffer(span, mut dst, 0)
    let ticket = enc.copy_to_readback(dst, 0, 2, mut rb)
    let _sub = dev.submit(move enc)

    let poll = rb.wait(mut dev, ticket)
    assert_true(poll.is_ready)
    let guard = poll.take()
    if guard != none {
        let px = guard.slice
        assert_eq(px[0].u64, 0x11223344)
        assert_eq(px[1].u64, 0x55667788)
    } else {
        assert_true(false)
    }
    os.println("GPU_TEST_OK")
}
`
	prog := checkGpuProg(t, src)
	if !prog.UsesGpu {
		t.Fatal("expected UsesGpu == true")
	}

	tmp := t.TempDir()
	for _, debug := range []bool{false, true} {
		mode := "release"
		if debug {
			mode = "debug"
		}
		t.Run("native_"+mode, func(t *testing.T) {
			csrc, err := EmitC(prog, EmitOptions{Debug: debug})
			if err != nil {
				t.Fatalf("EmitC: %v", err)
			}
			bin := filepath.Join(tmp, "gpu_"+mode)
			if err := CompileC23(csrc, BuildOptions{OutputPath: bin, Debug: debug}); err != nil {
				t.Fatalf("CompileC23(%s): %v", mode, err)
			}
			out, err := exec.Command(bin).CombinedOutput()
			if err != nil {
				t.Fatalf("run %s failed: %v\n%s", mode, err, string(out))
			}
			if !strings.Contains(string(out), "GPU_TEST_OK") {
				t.Fatalf("unexpected output: %s", string(out))
			}
		})
	}

	t.Run("wasm32_webgpu_clang_and_node_bridge", func(t *testing.T) {
		clangPath, err := exec.LookPath("clang")
		if err != nil {
			t.Skip("clang not on PATH")
		}
		csrc, err := EmitC(prog, EmitOptions{Target: "wasm32-webgpu"})
		if err != nil {
			t.Fatalf("EmitC(wasm32-webgpu): %v", err)
		}
		cFile := filepath.Join(tmp, "gpu_wasm.c")
		oFile := filepath.Join(tmp, "gpu_wasm.o")
		if err := os.WriteFile(cFile, []byte(csrc), 0o644); err != nil {
			t.Fatalf("write c: %v", err)
		}
		cmd := exec.Command(clangPath,
			"--target=wasm32", "-std=c23", "-O2", "-fno-math-errno",
			"-msimd128", "-mtail-call", "-mbulk-memory", "-nostdlib",
			"-DSLC_WASM_FREESTANDING", "-DSLC_WASM_REACTOR", "-DSLC_GPU_WASM=1",
			"-Wall", "-Wextra", "-Werror", "-Wno-unused-parameter", "-Wno-unused-function",
			"-c", cFile, "-o", oFile,
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("clang wasm32-webgpu failed: %v\n%s", err, string(out))
		}

		nodePath, err := exec.LookPath("node")
		if err != nil {
			t.Skip("node not on PATH")
		}
		mjsFile := filepath.Join(tmp, "gpu_wasm.webgpu.mjs")
		if err := os.WriteFile(mjsFile, []byte(EmitWebGpuJS()), 0o644); err != nil {
			t.Fatalf("write mjs: %v", err)
		}
		jsTest := `
import assert from 'node:assert/strict';
import { pathToFileURL } from 'node:url';
const mod = await import(pathToFileURL(process.argv[1]).href);
const mem = new WebAssembly.Memory({ initial: 2 });
const u32 = new Uint32Array(mem.buffer);
const calls = [];
let nextObj = 1;
const queue = {
  writeBuffer: (...a) => calls.push(['writeBuffer', a.length, a[3], a[4]]),
  submit: (l) => calls.push(['submit', l.length]),
};
const device = {
  createBuffer: (desc) => ({ id: nextObj++, desc, mapAsync: async () => {}, getMappedRange: () => new ArrayBuffer(desc.size), unmap: () => {}, destroy: () => {} }),
  createTexture: () => ({ id: nextObj++, createView: () => ({}), destroy: () => {} }),
  createSampler: () => ({ id: nextObj++ }),
  createShaderModule: () => ({ id: nextObj++ }),
  createBindGroupLayout: () => ({ id: nextObj++ }),
  createPipelineLayout: () => ({ id: nextObj++ }),
  createComputePipeline: () => ({ id: nextObj++ }),
  createBindGroup: () => ({ id: nextObj++ }),
  createCommandEncoder: () => ({
    copyBufferToBuffer: () => calls.push(['copyBufferToBuffer']),
    beginComputePass: () => ({
      setPipeline: () => {},
      setBindGroup: (...a) => calls.push(['setBindGroup', a.length]),
      dispatchWorkgroups: (x) => calls.push(['dispatch', x]),
      end: () => {},
    }),
    finish: () => ({}),
  }),
};
const g = mod.createWebGpuImports(() => mem, { device, queue }).slc_gpu;
const b1 = g.create_buffer(1, 64, 1);
const b2 = g.create_buffer(1, 64, 2);
const rb = g.create_buffer(1, 16, 4);
const enc = new TextEncoder();
const wgsl = enc.encode('@compute @workgroup_size(1) fn main_cs() {}');
new Uint8Array(mem.buffer).set(wgsl, 256);
const ks = g.ks_begin(1, 256, wgsl.length);
const ep = enc.encode('main_cs');
new Uint8Array(mem.buffer).set(ep, 512);
g.ks_add_entry(ks, 512, ep.length);
g.ks_add_bind(ks, 0, 0, 0, b1, 0, 64);
g.ks_add_bind(ks, 1, 3, 1, b2, 0, 64);
assert.equal(g.ks_finish(ks), 1);
u32.set([1, b2, 0, 1024, 8, 7, b2, 0, b1, 0, 8, 2, 4, ks, 0, 256, 5, 3, 1, 1, 6, 10, b1, 0, rb, 16, 4096, 4088, 0], 512);
g.submit_tape(1, 2048, 29);
await new Promise(r => setTimeout(r, 10));
assert.ok(calls.some(c => c[0] === 'writeBuffer' && c[1] === 5));
assert.ok(calls.some(c => c[0] === 'setBindGroup' && c[1] === 5));
assert.ok(calls.some(c => c[0] === 'dispatch' && c[1] === 3));
assert.equal(u32[4088 / 4], 1);
`
		ncmd := exec.Command(nodePath, "--input-type=module", "-e", jsTest, mjsFile)
		if out, err := ncmd.CombinedOutput(); err != nil {
			t.Fatalf("node webgpu bridge test failed: %v\n%s", err, string(out))
		}
	})
}

func TestGpuMappedRingAndCmdTape(t *testing.T) {
	src := `package gpu_mapped_test
import std.gpu

@repr(c)
@gpu_layout(uniform)
pub struct DrawParams {
    prim_count u32
    stride u32
    _pad0 u32
    _pad1 u32
}

pub fn main() {
    var backing [1024]u8
    var pbacking [1024]u8
    var ring = gpu.MappedRing[u32].from_raw(&mut backing[0], 16, 2)
    var pr = gpu.MappedParamRing[DrawParams].from_raw(&mut pbacking[0], 2, 2)

    var lease = ring.alloc(3) ?? os.exit(1)
    let dst = lease.slice()
    dst[0] = 0x11112222
    dst[1] = 0x33334444
    dst[2] = 0x55556666
    assert_eq(lease.elem_offset.u64, 0)
    assert_eq(lease.byte_offset.u64, 0)
    assert_eq(ring.used_bytes.u64, 12)
    assert_true(ring.alloc(100) == none)
    assert_true(ring.alloc(0xFFFFFFFFFFFFFFFF) == none)

    let off0 = pr.push(DrawParams{prim_count: 3, stride: 4, _pad0: 0, _pad1: 0}) ?? os.exit(1)
    let off1 = pr.push(DrawParams{prim_count: 7, stride: 4, _pad0: 0, _pad1: 0}) ?? os.exit(1)
    assert_eq(off0.u64, 0)
    assert_eq(off1.u64, 256)
    assert_true(pr.push(DrawParams{prim_count: 9, stride: 4, _pad0: 0, _pad1: 0}) == none)

    ring.next_frame()
    pr.next_frame()
    assert_eq(ring.current_frame.u64, 1)
    assert_eq(ring.frame_byte_offset.u64, 64)
    assert_true(ring.alloc(2) != none)
    assert_true(pr.push(DrawParams{prim_count: 1, stride: 4, _pad0: 0, _pad1: 0}) != none)

    var tape = gpu.CmdTape.new(8)
    tape.push4(1, 0, off1, 3)
    let w = tape.words
    assert_eq(w.len.u64, 4)
    assert_eq(w[2].u64, 256)
    os.println("MAPPED_RING_OK")
}
`
	prog := checkGpuProg(t, src)
	tmp := t.TempDir()
	for _, debug := range []bool{false, true} {
		mode := "release"
		if debug {
			mode = "debug"
		}
		t.Run(mode, func(t *testing.T) {
			csrc, err := EmitC(prog, EmitOptions{Debug: debug})
			if err != nil {
				t.Fatalf("EmitC: %v", err)
			}
			bin := filepath.Join(tmp, "mapped_"+mode)
			if err := CompileC23(csrc, BuildOptions{OutputPath: bin, Debug: debug}); err != nil {
				t.Fatalf("CompileC23(%s): %v", mode, err)
			}
			out, err := exec.Command(bin).CombinedOutput()
			if err != nil {
				t.Fatalf("run %s failed: %v\n%s", mode, err, string(out))
			}
			if !strings.Contains(string(out), "MAPPED_RING_OK") {
				t.Fatalf("unexpected output: %s", string(out))
			}
		})
	}
}
