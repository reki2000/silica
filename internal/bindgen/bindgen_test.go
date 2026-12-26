package bindgen

import (
	"strings"
	"testing"

	"silica/internal/ast"
	"silica/internal/hir"
	"silica/internal/parser"
	"silica/internal/span"
)

func sm83TestModule() ExportModule {
	return ExportModule{
		Name:    "sm83",
		LibName: "sm83",
		Opaques: []string{"GameBoy"},
		Structs: []ExportStruct{
			{
				Name: "CpuSnapshot",
				Fields: []ExportField{
					{Name: "a", CType: "uint8_t"},
					{Name: "pc", CType: "uint16_t"},
					{Name: "cycles", CType: "uint32_t"},
					{Name: "total_cycles", CType: "uint64_t"},
					{Name: "s8", CType: "int8_t"},
					{Name: "s16", CType: "int16_t"},
					{Name: "s32", CType: "int32_t"},
					{Name: "s64", CType: "int64_t"},
					{Name: "fps", CType: "float"},
					{Name: "clock_mhz", CType: "double"},
					{Name: "rom_len", CType: "size_t"},
					{Name: "offset", CType: "intptr_t"},
					{Name: "halted", CType: "bool"},
					{Name: "vram_ptr", CType: "uint8_t*"},
				},
			},
		},
		Funcs: []ExportFunc{
			{
				Name:       "gb_create",
				ReturnType: "GameBoy*",
				IsCreator:  true,
				Doc:        "Allocate and initialize a new GameBoy instance.",
			},
			{
				Name:         "gb_destroy",
				Params:       []ExportParam{{Name: "gb", CType: "GameBoy*", IsOpaque: true}},
				ReturnType:   "void",
				IsDestructor: true,
				Doc:          "Destroy a GameBoy instance and free its memory.",
			},
			{
				Name: "gb_load_rom",
				Params: []ExportParam{
					{Name: "gb", CType: "GameBoy*", IsOpaque: true},
					{Name: "data", CType: "const uint8_t*"},
					{Name: "len", CType: "size_t"},
				},
				ReturnType: "void",
			},
			{
				Name:       "gb_step",
				Params:     []ExportParam{{Name: "gb", CType: "GameBoy*", IsOpaque: true}},
				ReturnType: "uint32_t",
			},
			{
				Name:       "gb_get_a",
				Params:     []ExportParam{{Name: "gb", CType: "const GameBoy*", IsOpaque: true}},
				ReturnType: "uint8_t",
			},
			{
				Name:       "gb_get_pc",
				Params:     []ExportParam{{Name: "gb", CType: "const GameBoy*", IsOpaque: true}},
				ReturnType: "uint16_t",
			},
			{
				Name:       "gb_get_flags",
				Params:     []ExportParam{{Name: "gb", CType: "const GameBoy*", IsOpaque: true}},
				ReturnType: "uint8_t",
			},
			{
				Name: "gb_colorize_row",
				Params: []ExportParam{
					{Name: "indices", CType: "const uint8_t*"},
					{Name: "palette", CType: "const uint32_t*"},
					{Name: "out_rgba", CType: "uint32_t*"},
				},
				ReturnType: "void",
			},
		},
	}
}

func TestGenerateCHeaderSM83(t *testing.T) {
	hdr := GenerateCHeader(sm83TestModule())

	required := []string{
		"#pragma once",
		"#include <stdint.h>",
		"#include <stdbool.h>",
		"#include <stddef.h>",
		"#ifdef __cplusplus\nextern \"C\" {\n#endif",
		"typedef struct GameBoy GameBoy;",
		"typedef struct CpuSnapshot {",
		"    uint8_t a;",
		"    uint16_t pc;",
		"    size_t rom_len;",
		"    bool halted;",
		"    uint8_t* vram_ptr;",
		"} CpuSnapshot;",
		"GameBoy* gb_create(void);",
		"void gb_destroy(GameBoy* gb);",
		"void gb_load_rom(GameBoy* gb, const uint8_t* data, size_t len);",
		"uint32_t gb_step(GameBoy* gb);",
		"uint8_t gb_get_a(const GameBoy* gb);",
		"uint16_t gb_get_pc(const GameBoy* gb);",
		"uint8_t gb_get_flags(const GameBoy* gb);",
		"void gb_colorize_row(const uint8_t* indices, const uint32_t* palette, uint32_t* out_rgba);",
		"#ifdef __cplusplus\n}\n#endif",
	}

	for _, want := range required {
		if !strings.Contains(hdr, want) {
			t.Errorf("C header missing %q\n--- header ---\n%s", want, hdr)
		}
	}
}

func TestGenerateDartFFISM83(t *testing.T) {
	dart := GenerateDartFFI(sm83TestModule())

	required := []string{
		"import 'dart:ffi' as ffi;",
		"final class GameBoy extends ffi.Opaque {}",
		"final class CpuSnapshot extends ffi.Struct {",
		"@ffi.Uint8()\n  external int a;",
		"@ffi.Uint16()\n  external int pc;",
		"@ffi.Uint32()\n  external int cycles;",
		"@ffi.Uint64()\n  external int total_cycles;",
		"@ffi.Int8()\n  external int s8;",
		"@ffi.Int16()\n  external int s16;",
		"@ffi.Int32()\n  external int s32;",
		"@ffi.Int64()\n  external int s64;",
		"@ffi.Float()\n  external double fps;",
		"@ffi.Double()\n  external double clock_mhz;",
		"@ffi.Size()\n  external int rom_len;",
		"@ffi.IntPtr()\n  external int offset;",
		"@ffi.Bool()\n  external bool halted;",
		"  external ffi.Pointer<ffi.Uint8> vram_ptr;",
		"class Sm83Bindings {",
		"  final ffi.DynamicLibrary _lib;",
		"  Sm83Bindings(this._lib);",
		"  factory Sm83Bindings.open(String path) =>\n      Sm83Bindings(ffi.DynamicLibrary.open(path));",
		"ffi.Pointer<GameBoy> Function()",
		"ffi.Void Function(ffi.Pointer<GameBoy>)",
		"ffi.Void Function(ffi.Pointer<GameBoy>, ffi.Pointer<ffi.Uint8>, ffi.Size)",
		"void Function(ffi.Pointer<GameBoy>, ffi.Pointer<ffi.Uint8>, int)",
		"ffi.Uint32 Function(ffi.Pointer<GameBoy>)",
		"int Function(ffi.Pointer<GameBoy>)",
		"ffi.Uint8 Function(ffi.Pointer<GameBoy>)",
		"ffi.Uint16 Function(ffi.Pointer<GameBoy>)",
		"ffi.Void Function(ffi.Pointer<ffi.Uint8>, ffi.Pointer<ffi.Uint32>, ffi.Pointer<ffi.Uint32>)",
		"('gb_create');",
		"('gb_destroy');",
		"('gb_load_rom');",
		"('gb_step');",
		"('gb_get_a');",
		"('gb_get_pc');",
		"('gb_get_flags');",
		"('gb_colorize_row');",
		"ffi.Pointer<GameBoy> gbCreate() => _gbCreate();",
		"void gbDestroy(ffi.Pointer<GameBoy> gb) => _gbDestroy(gb);",
		"void gbLoadRom(ffi.Pointer<GameBoy> gb, ffi.Pointer<ffi.Uint8> data, int len) => _gbLoadRom(gb, data, len);",
		"int gbStep(ffi.Pointer<GameBoy> gb) => _gbStep(gb);",
		"int gbGetA(ffi.Pointer<GameBoy> gb) => _gbGetA(gb);",
		"int gbGetPc(ffi.Pointer<GameBoy> gb) => _gbGetPc(gb);",
		"int gbGetFlags(ffi.Pointer<GameBoy> gb) => _gbGetFlags(gb);",
		"void gbColorizeRow(ffi.Pointer<ffi.Uint8> indices, ffi.Pointer<ffi.Uint32> palette, ffi.Pointer<ffi.Uint32> outRgba) => _gbColorizeRow(indices, palette, outRgba);",
		"_lib.lookup<ffi.NativeFunction<ffi.Void Function(ffi.Pointer<GameBoy>)>>(\n          'gb_destroy');",
		"ffi.NativeFinalizer(",
		"final class GameBoyHandle implements ffi.Finalizable {",
		"bool _disposed = false;",
		"factory GameBoyHandle.create(Sm83Bindings bindings) =>",
		"void dispose() {",
		"if (_disposed) return;",
		"_disposed = true;",
		"detach(this);",
		"_bindings.gbDestroy(_ptr);",
	}

	for _, want := range required {
		if !strings.Contains(dart, want) {
			t.Errorf("Dart FFI missing %q\n--- dart ---\n%s", want, dart)
		}
	}
}

func TestGenerateNativeAssetsHook(t *testing.T) {
	hook := GenerateNativeAssetsHook(sm83TestModule())

	required := []string{
		"import 'dart:io';",
		"const String _moduleName = 'sm83';",
		"const String _libName = 'sm83';",
		"Process.run(",
		"'slc',",
		"'build',",
		"'--shared',",
		"lib$_libName.so",
		"lib$_libName.dylib",
		"$_libName.dll",
		"Native Assets",
		"native_assets_cli",
	}

	for _, want := range required {
		if !strings.Contains(hook, want) {
			t.Errorf("hook/build.dart missing %q\n--- hook ---\n%s", want, hook)
		}
	}
}

func TestBindgenEdgeCases(t *testing.T) {
	mod := ExportModule{
		Name:    "audio_dsp",
		LibName: "dsp",
		Opaques: []string{"FilterState"},
		Structs: []ExportStruct{
			{Name: "EmptyTag"},
			{
				Name: "AudioConfig",
				Fields: []ExportField{
					{Name: "sample_rate", CType: "uint32_t"},
					{Name: "gain", CType: "f32"},
				},
			},
		},
		Funcs: []ExportFunc{
			{
				Name: "process_block",
				Params: []ExportParam{
					{Name: "ctx", CType: "void*"},
					{Name: "in", CType: "const float*"},
					{Name: "default", CType: "usize"},
					{Name: "bypass", CType: "bool"},
				},
				ReturnType: "bool",
			},
			{
				Name:       "make_filter",
				Params:     []ExportParam{{Name: "cfg", CType: "AudioConfig"}},
				ReturnType: "FilterState*",
				IsCreator:  true,
			},
			{
				Name:         "free_filter",
				Params:       []ExportParam{{Name: "f", CType: "FilterState*", IsOpaque: true}},
				ReturnType:   "void",
				IsDestructor: true,
			},
		},
	}

	hdr := GenerateCHeader(mod)
	if !strings.Contains(hdr, "typedef struct FilterState FilterState;") {
		t.Errorf("missing FilterState typedef in header:\n%s", hdr)
	}
	if !strings.Contains(hdr, "typedef struct EmptyTag EmptyTag;") {
		t.Errorf("missing EmptyTag typedef in header:\n%s", hdr)
	}
	if !strings.Contains(hdr, "bool process_block(void* ctx, const float* in, size_t default, bool bypass);") {
		t.Errorf("unexpected process_block C signature:\n%s", hdr)
	}

	dart := GenerateDartFFI(mod)
	dartChecks := []string{
		"final class FilterState extends ffi.Opaque {}",
		"final class EmptyTag extends ffi.Opaque {}",
		"class AudioDspBindings {",
		"bool processBlock(ffi.Pointer<ffi.Void> ctx, ffi.Pointer<ffi.Float> in_, int default_, bool bypass)",
		"ffi.Bool Function(ffi.Pointer<ffi.Void>, ffi.Pointer<ffi.Float>, ffi.Size, ffi.Bool)",
		"bool Function(ffi.Pointer<ffi.Void>, ffi.Pointer<ffi.Float>, int, bool)",
		"final class FilterStateHandle implements ffi.Finalizable {",
		"factory FilterStateHandle.create(AudioDspBindings bindings, AudioConfig cfg) =>",
	}
	for _, want := range dartChecks {
		if !strings.Contains(dart, want) {
			t.Errorf("edge-case Dart FFI missing %q\n--- dart ---\n%s", want, dart)
		}
	}

	hook := GenerateNativeAssetsHook(mod)
	if !strings.Contains(hook, "const String _moduleName = 'audio_dsp';") ||
		!strings.Contains(hook, "const String _libName = 'dsp';") {
		t.Errorf("unexpected module/lib names in hook:\n%s", hook)
	}
}

func TestGenerateWGSL(t *testing.T) {
	src := `package wgsl_test
bitstruct Flags : u32 {
    textured u1
    blend u3
    _ u28 = 0
}

@repr(c)
@gpu_layout(storage)
pub struct Vertex {
    rgba [4]f32
    idx [4]u32
    xy [2]f32
    flags Flags
    _pad u32
}

@repr(c)
@gpu_layout(uniform)
pub struct Params {
    count u32
    _pad0 u32
    _pad1 u32
    _pad2 u32
}
`
	diags := &span.DiagBag{}
	f := parser.Parse(span.FileID(1), src, diags)
	prog := hir.CheckFiles([]*ast.File{f}, diags)
	if diags.HasErrors() {
		t.Fatalf("HIR check failed: %+v", diags.Items)
	}
	wgsl := GenerateWGSL(prog)
	checks := []string{
		"// bitstruct Flags : u32",
		"fn Flags_get_textured(raw: u32) -> u32 { return (raw >> 31u) & 0x1u; }",
		"fn Flags_get_blend(raw: u32) -> u32 { return (raw >> 28u) & 0x7u; }",
		"// @gpu_layout(storage)",
		"struct Vertex {",
		"xy: vec2<f32>,",
		"rgba: vec4<f32>,",
		"idx: vec4<u32>,",
		"flags: u32,",
		"// @gpu_layout(uniform)",
		"struct Params {",
		"count: u32,",
	}
	for _, want := range checks {
		if !strings.Contains(wgsl, want) {
			t.Errorf("WGSL missing %q\n--- wgsl ---\n%s", want, wgsl)
		}
	}
}
