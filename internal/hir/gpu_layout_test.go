package hir

import (
	"testing"
)

func TestGpuLayoutValidation(t *testing.T) {
	validSrc := `package test
import std.gpu

bitstruct Flags : u32 {
    textured u1
    gouraud u1
    _ u30 = 0
}

@repr(c)
@gpu_layout(storage)
pub struct StorageItem {
    pos [2]f32
    col [2]f32
    flags Flags
    _pad u32
}

@repr(c)
@gpu_layout(uniform)
pub struct UniformParams {
    a u32
    b u32
    c u32
    d u32
}

pub fn main() {
    var cfg = gpu.DeviceConfig.defaults
    var dev = gpu.open(cfg) ?? os.exit(1)
    var _buf = gpu.Buffer[StorageItem].storage_rw(mut dev, 4, "s")
    var _pr = gpu.ParamRing[UniformParams].new(mut dev, 4, 2, "u")
}
`
	prog, diags := checkSource(t, "gpu_valid.slc", validSrc)
	if diags.HasErrors() {
		t.Fatalf("expected valid GPU layout, got errors: %+v", diags.Items)
	}
	if !prog.UsesGpu {
		t.Fatal("expected prog.UsesGpu == true")
	}

	cases := []struct {
		name string
		src  string
	}{
		{
			name: "missing_repr_c",
			src: `package test
@gpu_layout(storage)
pub struct Bad {
    x u32
}
`,
		},
		{
			name: "disallowed_bool",
			src: `package test
@repr(c)
@gpu_layout(storage)
pub struct Bad {
    flag bool
}
`,
		},
		{
			name: "disallowed_string",
			src: `package test
@repr(c)
@gpu_layout(storage)
pub struct Bad {
    s Str
}
`,
		},
		{
			name: "disallowed_u8",
			src: `package test
@repr(c)
@gpu_layout(storage)
pub struct Bad {
    x u8
}
`,
		},
		{
			name: "disallowed_u16",
			src: `package test
@repr(c)
@gpu_layout(storage)
pub struct Bad {
    x u16
}
`,
		},
		{
			name: "disallowed_u64",
			src: `package test
@repr(c)
@gpu_layout(storage)
pub struct Bad {
    x u64
}
`,
		},
		{
			name: "disallowed_ptr",
			src: `package test
@repr(c)
@gpu_layout(storage)
pub struct Bad {
    p *const u32
}
`,
		},
		{
			name: "implicit_padding",
			src: `package test
@repr(c)
@gpu_layout(storage)
pub struct Bad {
    a u32
    b [2]f32
}
`,
		},
		{
			name: "uniform_size_not_multiple_of_16",
			src: `package test
@repr(c)
@gpu_layout(uniform)
pub struct Bad {
    a u32
    b u32
    c u32
}
`,
		},
		{
			name: "buffer_pod_without_gpu_layout",
			src: `package test
import std.gpu
pub struct NotPod {
    flag bool
}
pub fn main() {
    var cfg = gpu.DeviceConfig.defaults
    var dev = gpu.open(cfg) ?? os.exit(1)
    var _buf = gpu.Buffer[NotPod].storage_rw(mut dev, 4, "b")
}
`,
		},
		{
			name: "param_ring_requires_uniform_layout",
			src: `package test
import std.gpu
@repr(c)
@gpu_layout(storage)
pub struct StorageOnly {
    a u32
    b u32
    c u32
}
pub fn main() {
    var cfg = gpu.DeviceConfig.defaults
    var dev = gpu.open(cfg) ?? os.exit(1)
    var _pr = gpu.ParamRing[StorageOnly].new(mut dev, 4, 2, "p")
}
`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, d := checkSource(t, tc.name+".slc", tc.src)
			if !hasDiagCode(d, "E0501") {
				t.Fatalf("%s: expected E0501, got %+v", tc.name, d.Items)
			}
		})
	}
}
