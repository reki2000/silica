package codegen

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"silica/internal/ast"
	"silica/internal/bindgen"
	"silica/internal/hir"
	"silica/internal/parser"
	"silica/internal/pat"
	"silica/internal/span"
)

func parseAndCheckFile(t *testing.T, relPath string) *hir.Program {
	t.Helper()
	return parseAndCheckFiles(t, []string{relPath})
}

func parseAndCheckFiles(t *testing.T, relPaths []string) *hir.Program {
	t.Helper()
	sm := span.NewSourceMap()
	diags := &span.DiagBag{}
	files := make([]*ast.File, 0, len(relPaths))
	for _, relPath := range relPaths {
		full := filepath.Join("..", "..", relPath)
		data, err := os.ReadFile(full)
		if err != nil {
			t.Fatalf("read %s: %v", full, err)
		}
		src := string(data)
		fid := sm.AddFile(relPath, src)
		file := parser.Parse(fid, src, diags)
		if diags.HasErrors() {
			t.Fatalf("parse errors in %s:\n%s", relPath, span.RenderAll(sm, diags))
		}
		files = append(files, file)
	}
	prog := hir.CheckFiles(files, diags)
	if diags.HasErrors() {
		t.Fatalf("typecheck errors in %v:\n%s", relPaths, span.RenderAll(sm, diags))
	}
	return prog
}

func parseAndCheckSource(t *testing.T, name, src string) *hir.Program {
	t.Helper()
	sm := span.NewSourceMap()
	fid := sm.AddFile(name, src)
	diags := &span.DiagBag{}
	file := parser.Parse(fid, src, diags)
	if diags.HasErrors() {
		t.Fatalf("parse errors in %s:\n%s", name, span.RenderAll(sm, diags))
	}
	prog := hir.Check(file, diags)
	if diags.HasErrors() {
		t.Fatalf("typecheck errors in %s:\n%s", name, span.RenderAll(sm, diags))
	}
	return prog
}

func runBinary(t *testing.T, binPath string, args ...string) string {
	t.Helper()
	cmd := exec.Command(binPath, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("running %s failed: %v\nstdout:\n%s\nstderr:\n%s", binPath, err, stdout.String(), stderr.String())
	}
	return strings.TrimSpace(stdout.String())
}

func TestSM83Execute(t *testing.T) {
	prog := parseAndCheckFile(t, "examples/sm83/sm83.slc")
	cSrc, err := EmitC23(prog)
	if err != nil {
		t.Fatalf("EmitC23 failed: %v", err)
	}

	binPath := filepath.Join(t.TempDir(), "sm83")
	if err := CompileC23(cSrc, BuildOptions{
		OutputPath: binPath,
		OptLevel:   "-O2",
		ExtraFlags: []string{"-Werror"},
	}); err != nil {
		t.Fatalf("CompileC23 failed: %v", err)
	}

	out := runBinary(t, binPath)
	if out != "0x10" {
		t.Fatalf("sm83 output = %q, want %q", out, "0x10")
	}
}

func TestExportedFunctionsAreMarkedForEveryTarget(t *testing.T) {
	for _, portable := range []bool{false, true} {
		cSrc, err := EmitC(parseAndCheckFile(t, "examples/sm83/sm83.slc"), EmitOptions{PortableC: portable})
		if err != nil {
			t.Fatalf("EmitC failed: %v", err)
		}
		for _, want := range []string{"__declspec(dllexport)", "SLC_EXPORT GameBoy *gb_create(void) {"} {
			if !strings.Contains(cSrc, want) {
				t.Errorf("portable=%v: generated C is missing %q", portable, want)
			}
		}
	}
}

func TestFunctionNamesOfTheCLibrary(t *testing.T) {
	prog := parseAndCheckSource(t, "names.slc", `package names

fn pow(a u32, b u32) u32 { a * b }
fn finite(v f64) f64 { v + 1.0 }

pub fn main() {
    if pow(6, 7) != 42 || finite(1.5) != 2.5 { os.exit(1) }
    os.println("ok")
}
`)
	cSrc, err := EmitC23(prog)
	if err != nil {
		t.Fatalf("EmitC23 failed: %v", err)
	}
	bin := filepath.Join(t.TempDir(), "names")
	if err := CompileC23(cSrc, BuildOptions{OutputPath: bin, ExtraFlags: []string{"-Werror"}}); err != nil {
		t.Fatalf("CompileC23 failed: %v", err)
	}
	if out := runBinary(t, bin); out != "ok" {
		t.Fatalf("output = %q, want %q", out, "ok")
	}
}

func TestSM83SharedAndExportModule(t *testing.T) {
	prog := parseAndCheckFile(t, "examples/sm83/sm83.slc")
	cSrc, err := EmitC23(prog)
	if err != nil {
		t.Fatalf("EmitC23 failed: %v", err)
	}

	soPath := filepath.Join(t.TempDir(), "libsm83.so")
	if err := CompileC23(cSrc, BuildOptions{
		OutputPath: soPath,
		Shared:     true,
		OptLevel:   "-O2",
		ExtraFlags: []string{"-Werror"},
	}); err != nil {
		t.Fatalf("CompileC23 shared failed: %v", err)
	}
	info, err := os.Stat(soPath)
	if err != nil || info.Size() == 0 {
		t.Fatalf("expected non-empty shared library at %s (err=%v)", soPath, err)
	}

	mod := ExtractExportModule(prog, "sm83")
	if mod.Name != "sm83" || mod.LibName != "sm83" {
		t.Fatalf("unexpected module identity: %+v", mod)
	}
	wantFuncs := map[string]bool{
		"gb_create":       false,
		"gb_destroy":      false,
		"gb_load_rom":     false,
		"gb_step":         false,
		"gb_get_a":        false,
		"gb_get_pc":       false,
		"gb_get_flags":    false,
		"gb_colorize_row": false,
	}
	if len(mod.Funcs) != len(wantFuncs) {
		t.Fatalf("got %d exports, want %d: %+v", len(mod.Funcs), len(wantFuncs), mod.Funcs)
	}
	for _, fn := range mod.Funcs {
		if _, ok := wantFuncs[fn.Name]; !ok {
			t.Errorf("unexpected exported func %q", fn.Name)
		}
		wantFuncs[fn.Name] = true
		if fn.Name == "gb_create" && (!fn.IsCreator || fn.ReturnType != "GameBoy*") {
			t.Errorf("gb_create metadata mismatch: %+v", fn)
		}
		if fn.Name == "gb_destroy" && (!fn.IsDestructor || len(fn.Params) != 1 || !fn.Params[0].IsOpaque) {
			t.Errorf("gb_destroy metadata mismatch: %+v", fn)
		}
	}
	for name, seen := range wantFuncs {
		if !seen {
			t.Errorf("missing exported func %q", name)
		}
	}

	if len(mod.Opaques) != 1 || mod.Opaques[0] != "GameBoy" {
		t.Errorf("Opaques = %v, want [GameBoy]", mod.Opaques)
	}

	header := bindgen.GenerateCHeader(mod)
	if !strings.Contains(header, "typedef struct GameBoy GameBoy;") || !strings.Contains(header, "gb_colorize_row(") {
		t.Errorf("generated C header missing expected declarations:\n%s", header)
	}
	dart := bindgen.GenerateDartFFI(mod)
	if !strings.Contains(dart, "gb_create") || !strings.Contains(dart, "GameBoy") {
		t.Errorf("generated Dart FFI missing expected bindings:\n%s", dart)
	}
}

func TestThreadedInterpreterExecuteAndMusttailAsm(t *testing.T) {
	prog := parseAndCheckFile(t, "examples/interp/threaded.slc")
	cSrc, err := EmitC23(prog)
	if err != nil {
		t.Fatalf("EmitC23 failed: %v", err)
	}

	tmp := t.TempDir()
	binPath := filepath.Join(tmp, "threaded")
	if err := CompileC23(cSrc, BuildOptions{
		OutputPath: binPath,
		OptLevel:   "-O2",
		ExtraFlags: []string{"-Werror"},
	}); err != nil {
		t.Fatalf("CompileC23 exec failed: %v", err)
	}
	out := runBinary(t, binPath)
	if out != "25" {
		t.Fatalf("threaded output = %q, want %q", out, "25")
	}

	asmPath := filepath.Join(tmp, "threaded.s")
	if err := CompileC23(cSrc, BuildOptions{
		OutputPath: asmPath,
		EmitAsm:    true,
		OptLevel:   "-O2",
		ExtraFlags: []string{"-Werror"},
	}); err != nil {
		t.Fatalf("CompileC23 asm failed: %v", err)
	}
	asmBytes, err := os.ReadFile(asmPath)
	if err != nil {
		t.Fatalf("read asm: %v", err)
	}
	asm := string(asmBytes)
	if !strings.Contains(asm, "# TAILCALL") && !strings.Contains(asm, "\tjmp\t") {
		t.Fatalf("expected TAILCALL or jmp in generated assembly:\n%s", asm)
	}
}

func TestMiniPSPExecute(t *testing.T) {
	prog := parseAndCheckFiles(t, []string{
		"examples/mini_psp/cpu.slc",
		"examples/mini_psp/vfpu.slc",
	})
	cSrc, err := EmitC23(prog)
	if err != nil {
		t.Fatalf("EmitC23 failed: %v", err)
	}

	binPath := filepath.Join(t.TempDir(), "mini_psp")
	if err := CompileC23(cSrc, BuildOptions{
		OutputPath: binPath,
		OptLevel:   "-O2",
		ExtraFlags: []string{"-Werror"},
	}); err != nil {
		t.Fatalf("CompileC23 failed: %v", err)
	}

	out := runBinary(t, binPath)
	if !strings.Contains(out, "MINI_PSP_OK") {
		t.Fatalf("mini_psp output = %q, want containing MINI_PSP_OK", out)
	}
}

func TestMiniLangCompilerExecute(t *testing.T) {
	prog := parseAndCheckFiles(t, []string{
		"examples/mini_lang/ast.slc",
		"examples/mini_lang/lexer.slc",
		"examples/mini_lang/main.slc",
	})
	cSrc, err := EmitC23(prog)
	if err != nil {
		t.Fatalf("EmitC23 failed: %v", err)
	}

	binPath := filepath.Join(t.TempDir(), "mini_lang")
	if err := CompileC23(cSrc, BuildOptions{
		OutputPath: binPath,
		OptLevel:   "-O2",
		ExtraFlags: []string{"-Werror"},
	}); err != nil {
		t.Fatalf("CompileC23 failed: %v", err)
	}

	out := runBinary(t, binPath)
	if !strings.Contains(out, "25") || !strings.Contains(out, "MINI_LANG_OK") {
		t.Fatalf("mini_lang output = %q, want containing 25 and MINI_LANG_OK", out)
	}

	// Also verify custom input file passed through os.argc / os.argv / os.read_file.
	inPath := filepath.Join(t.TempDir(), "in.expr")
	if err := os.WriteFile(inPath, []byte("x * 4 + 1"), 0644); err != nil {
		t.Fatalf("write input file: %v", err)
	}
	out2 := runBinary(t, binPath, inPath)
	if !strings.Contains(out2, "25") || !strings.Contains(out2, "MINI_LANG_OK") {
		t.Fatalf("mini_lang argv output = %q, want containing 25 and MINI_LANG_OK", out2)
	}

	asanBin := filepath.Join(t.TempDir(), "mini_lang_asan")
	if err := CompileC23(cSrc, BuildOptions{
		OutputPath: asanBin,
		OptLevel:   "-O1",
		ExtraFlags: []string{"-Werror", "-fsanitize=address,undefined"},
	}); err != nil {
		t.Fatalf("CompileC23 asan failed: %v", err)
	}
	outAsan := runBinary(t, asanBin, inPath)
	if !strings.Contains(outAsan, "25") || !strings.Contains(outAsan, "MINI_LANG_OK") {
		t.Fatalf("mini_lang asan output = %q, want containing 25 and MINI_LANG_OK", outAsan)
	}
}

func TestLanguageFeaturesCodegenAndRun(t *testing.T) {
	src := `package features

const BASE_OFFSET u32 = 0x100
const TABLE [4]u32 = [10, 20, 30, 40]
const GREETING Str = "hello"

bitstruct Status : u8 {
    en u1
    mode u3
    _ u4 = 0
}

bitstruct SignedBits : u8 {
    _ u4 = 0
    off i4
}

enum Value {
    Empty
    Num(u64)
    Pair(u32, String)
}

struct Box[T] {
    val T
}

impl Box[T] {
    fn make(move v T) Box[T] = Box{val: move v}
    fn get(self) T = self.val
}

struct Node {
    tag u32
    label String
}

fn swap[T](mut a T, mut b T) {
    let tmp = a
    a = b
    b = tmp
}

fn double_u32(x u32) u32 = x * 2

fn classify(x u32) u32 =
    switch {
    case x < 10: 1
    case x < 20: 2
    default: 3
    }

fn sign_ext_rel(rel u8, pc u16) u16 = (pc.i16 + rel.i8.i16).u16

fn make_opt(flag bool) ?u32 {
    if flag {
        some(77)
    } else {
        none
    }
}

fn make_str_opt(flag bool) ?String {
    if flag {
        some(String.from("owned"))
    } else {
        none
    }
}

fn make_pair(a u32, b u32) (u32, u32) = (a + 1, b + 2)

fn make_node(tag u32, s Str) Node = Node{tag: tag, label: String.from(s)}

pub fn main() {
    // 1. bitstruct auto-pack, fixed = 0 normalization, signed bitfield extraction
    var st = Status{en: 1, mode: 5}
    assert_eq(st.raw.u64, 0xD0)
    st ..mode = 3 ..en = 0
    assert_eq(st.raw.u64, 0x30)
    assert_eq(st.en.u64, 0)
    assert_eq(st.mode.u64, 3)

    // RValue cascade
    let st2 = Status{} ..en = 1 ..mode = 2
    assert_eq(st2.raw.u64, 0xA0)

    var sb = SignedBits{off: 0 - 3}
    assert_eq(sb.raw.u64, 0x0D)
    assert_eq(sb.off.i64.u64, 0xFFFFFFFFFFFFFFFD)

    // 2. endian u16be / u32le / u32be
    let be16 = u16be.from(0x1234)
    assert_eq(be16.native.u64, 0x1234)
    let le32 = u32le.from(0xDEADBEEF)
    assert_eq(le32.native.u64, 0xDEADBEEF)
    let be32 = u32be.from(0x11223344)
    assert_eq(be32.native.u64, 0x11223344)

    // 3. alu.add / alu.sub / carry_at
    let z0 u8 = 0x00
    let z1 u8 = 0xFF
    let a1 = z0.alu_add(z1, 1)
    assert_eq(a1.val.u64, 0x00)
    assert_eq(a1.c.u64, 1)
    assert_eq(a1.z.u64, 1)
    assert_eq(a1.h.u64, 1)
    assert_eq(a1.v.u64, 0)

    let x0 u8 = 0x7F
    let x1 u8 = 0x01
    let a2 = alu.add(x0, x1, 0)
    assert_eq(a2.val.u64, 0x80)
    assert_eq(a2.c.u64, 0)
    assert_eq(a2.h.u64, 1)
    assert_eq(a2.v.u64, 1)
    assert_eq(a2.n.u64, 1)

    let s1 = z0.alu_sub(z1, 1)
    assert_eq(s1.val.u64, 0x00)
    assert_eq(s1.c.u64, 1)
    assert_eq(s1.h.u64, 1)
    assert_eq(s1.z.u64, 1)
    assert_eq(bits.carry_at(3, 0x0F.u8, 0x01.u8, 0).u64, 1)

    // 4. bits.* helpers + sat_add/sat_sub + x.bit(n)
    let hi u8 = 0xAB
    let lo u8 = 0xCD
    let w16 u16 = bits.concat(hi, lo)
    assert_eq(w16.u64, 0xABCD)
    assert_eq(bits.extract(w16, 11, 4).u64, 0xBC)
    assert_eq(bits.rol(0x81.u8, 1).u64, 0x03)
    assert_eq(bits.ror(0x81.u8, 1).u64, 0xC0)
    assert_eq(bits.rcl(0x80.u8, 1).u64, 0x01)
    assert_eq(bits.rcr(0x01.u8, 1).u64, 0x80)
    assert_eq(bits.clz(0.u8).u64, 8)
    assert_eq(bits.clz(0x10.u8).u64, 3)
    assert_eq(bits.popcnt(0xB5.u8).u64, 5)
    assert_eq(bits.rev(0xB0.u8).u64, 0x0D)
    assert_eq(sat_add(250.u8, 20.u8).u64, 255)
    assert_eq(sat_sub(5.u8, 20.u8).u64, 0)
    assert_true(w16.bit(15))
    assert_true(!w16.bit(14))

    // 5. Wrapping math, masked shifts, rel.i8.i16
    var wrap u8 = 250
    wrap += 10
    assert_eq(wrap.u64, 4)
    wrap -= 10
    assert_eq(wrap.u64, 250)
    let sh u8 = 1 << 8
    assert_eq(sh.u64, 1)
    let neg u8 = 0xFE
    assert_eq(sign_ext_rel(neg, 100).u64, 98)

    // 6. Function pointer (&fn), raw pointer ->, and tagless switch
    let _fp = &double_u32
    var nd = Node{tag: 7, label: String.from("ptr")}
    unsafe {
        let p = &mut nd
        p->tag = 9
        assert_eq(p->tag.u64, 9)
        let pst = &mut st
        pst->en = 1
        assert_eq(pst->en.u64, 1)
        pst->en = 0
        assert_eq(pst->raw.u64, 0x30)
    }
    assert_eq(classify(5).u64, 1)
    assert_eq(classify(15).u64, 2)
    assert_eq(classify(25).u64, 3)

    // 7. SIMD u8x16 splat, load, store, swizzle_dyn
    let lut_arr [16]u8 = [10, 20, 30, 40, 50, 60, 70, 80, 90, 100, 110, 120, 130, 140, 150, 160]
    let idx_arr [16]u8 = [3, 0, 15, 0x80, 1, 2, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13]
    let lut = u8x16.load(lut_arr)
    let idx = u8x16.load(idx_arr)
    let swz = lut.swizzle_dyn(idx)
    var out_arr [16]u8 = [0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0]
    swz.store(mut out_arr)
    assert_eq(out_arr[0].u64, 40)
    assert_eq(out_arr[1].u64, 10)
    assert_eq(out_arr[2].u64, 160)
    assert_eq(out_arr[3].u64, 0)
    let masked = swz & u8x16.splat(0x0F)
    masked.store(mut out_arr)
    assert_eq(out_arr[0].u64, 40 & 0x0F)

    // 8. const, for loops (..<, ..=, collection, 3-clause), else-if
    var sum u32 = BASE_OFFSET
    for i in 0..<4 {
        sum += TABLE[i]
    }
    assert_eq(sum.u64, 0x100 + 100)

    var inc_sum u8 = 0
    for k in 253..=255 {
        inc_sum += 1
    }
    assert_eq(inc_sum.u64, 3)

    var coll_sum u32 = 0
    for i, v in TABLE {
        coll_sum += v + i.u32
    }
    assert_eq(coll_sum.u64, 106)

    var c_sum u32 = 0
    for var j u32 = 0; j < 5; j += 1 {
        if j == 2 {
            continue
        } else if j == 4 {
            break
        }
        c_sum += j
    }
    assert_eq(c_sum.u64, 4)

    // 9. math.* (f32 and f64)
    let f1 f32 = 9.0
    assert_eq(f1.sqrt.u32.u64, 3)
    assert_eq(math.abs(-4.5).floor.i64.u64, 4)
    assert_eq(math.ceil(2.1).i64.u64, 3)
    assert_eq(math.trunc(2.9).i64.u64, 2)
    assert_eq(math.round(2.6).i64.u64, 3)
    assert_true(!math.is_nan(f1))
    assert_true(!math.is_inf(f1))
    assert_eq(math.clamp(12.0, 0.0, 5.0).i64.u64, 5)

    // 10. Unaligned endian read/write on [N]u8 and List[u8]
    var buf [8]u8 = [0, 0, 0, 0, 0, 0, 0, 0]
    buf.write_u16le(1, 0x1234)
    assert_eq(buf.read_u16le(1).u64, 0x1234)
    assert_eq(buf.read_u16be(1).u64, 0x3412)
    buf.write_u32be(3, 0xAABBCCDD)
    assert_eq(buf.read_u32be(3).u64, 0xAABBCCDD)
    assert_eq(buf.read_u32le(3).u64, 0xDDCCBBAA)

    var bvec = List[u8].new
    for _i in 0..<8 {
        bvec.push(0)
    }
    bvec.write_u16le(1, 0x5678)
    assert_eq(bvec.read_u16le(1).u64, 0x5678)
    assert_eq(bvec.read_u16be(1).u64, 0x7856)
    bvec.write_u32le(2, 0xCAFEBABE)
    assert_eq(bvec.read_u32le(2).u64, 0xCAFEBABE)
    assert_eq(bvec.read_u32be(2).u64, 0xBEBAFECA)

    // 11. Tuples, Optionals, ??, if let, unwrap
    let (pa, pb) = make_pair(10, 20)
    assert_eq(pa.u64, 11)
    assert_eq(pb.u64, 22)
    let tup = make_pair(3, 4)
    assert_eq(tup.0.u64, 4)
    assert_eq(tup.1.u64, 6)

    assert_true(make_opt(true).is_some)
    assert_true(make_opt(false).is_none)
    assert_eq(make_opt(true).unwrap.u64, 77)
    assert_eq((make_opt(false) ?? 55).u64, 55)
    if let s = make_str_opt(true) {
        assert_true(s == "owned")
    } else {
        assert_true(false)
    }

    // 12. Tagged enum & recursive drop
    let ev = Value.Pair(9, String.from("hi"))
    switch ev {
    case Value.Empty:
        assert_true(false)
    case Value.Num(n):
        n.assert_eq(0)
        assert_true(false)
    case Value.Pair(k, txt):
        k.u64.assert_eq(9)
        assert_true(txt == "hi")
    }

    // 13. Generics Box[T] and swap[T]
    let bx = Box[u32].make(move 88)
    assert_eq(bx.get.u64, 88)
    var swa u32 = 1
    var swb u32 = 2
    swap(mut swa, mut swb)
    assert_eq(swa.u64, 2)
    assert_eq(swb.u64, 1)

    // 14. List[String], Map[String, u64], String, Str ==, recursive drop on structs
    var items = List[String].new
    items.push(String.from("alpha"))
    items.push(String.from("beta"))
    assert_eq(items.len.u64, 2)
    assert_true(items[0] == "alpha")
    var str_sum usize = 0
    for item in items {
        str_sum += item.len
    }
    assert_eq(str_sum.u64, 9)
    if let popped = items.pop {
        assert_true(popped == "beta")
    } else {
        assert_true(false)
    }

    var m = Map[String, u64].new
    m.set(String.from("k1"), 100)
    m.set("k2", 200)
    assert_true(m.has("k1"))
    assert_eq((m.get("k1") ?? 0).u64, 100)
    assert_eq((m.get(String.from("k2")) ?? 0).u64, 200)
    m.set("k1", 101)
    assert_eq((m.get("k1") ?? 0).u64, 101)
    assert_eq((m.remove("k2") ?? 0).u64, 200)
    assert_eq(m.len.u64, 1)

    assert_true(GREETING == "hello")
    var gs = GREETING.to_string
    gs.push_str(" world")
    assert_true(gs == "hello world")
    assert_true(gs != "bye")

    var nodes = List[Node].new
    nodes.push(make_node(1, "one"))
    nodes.push(make_node(2, "two"))
    nodes.clear

    // 15. os.exec_args safe POSIX spawn
    var args = List[String].new
    args.push(String.from("true"))
    assert_eq(os.exec_args(args).u64, 0)

    print_u64(42)
}
`
	prog := parseAndCheckSource(t, "features.slc", src)
	cSrc, err := EmitC23(prog)
	if err != nil {
		t.Fatalf("EmitC23 failed: %v", err)
	}

	for _, tc := range []struct {
		name  string
		flags []string
	}{
		{"default", []string{"-Werror"}},
		{"ssse3", []string{"-mssse3", "-Werror"}},
		{"asan_ubsan", []string{"-Werror", "-fsanitize=address,undefined"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := filepath.Join(t.TempDir(), "features")
			if err := CompileC23(cSrc, BuildOptions{
				OutputPath: bin,
				OptLevel:   "-O2",
				ExtraFlags: tc.flags,
			}); err != nil {
				t.Fatalf("CompileC23 (%s) failed: %v", tc.name, err)
			}
			out := runBinary(t, bin)
			if out != "42" {
				t.Fatalf("output = %q, want %q", out, "42")
			}
		})
	}
}

func TestSelfHostingOsAndStringClear(t *testing.T) {
	src := `package selftest

pub fn main() {
    let pid = os.pid
    assert_true(pid > 0)
    assert_eq(pid, os.pid())

    var base = String.from("/tmp/slc_os_test_")
    base.push_u64(pid)
    var nested = base.clone
    nested.push_str("/sub/dir")

    assert_true(os.mkdir_all(nested))
    assert_true(os.is_dir(base))
    assert_true(os.is_dir(nested))

    var fa = nested.clone
    fa.push_str("/a.txt")
    var fb = nested.clone
    fb.push_str("/b.txt")
    var fc = nested.clone
    fc.push_str("/c.txt")

    assert_true(os.write_file(fc, "c"))
    assert_true(os.write_file(fa, "a"))
    assert_true(os.write_file(fb, "b"))
    assert_true(!os.is_dir(fa))

    if let entries = os.list_dir(nested) {
        assert_eq(entries.len.u64, 3)
        assert_true(entries[0] == "a.txt")
        assert_true(entries[1] == "b.txt")
        assert_true(entries[2] == "c.txt")
    } else {
        assert_true(false)
    }

    assert_true(os.remove_file(fa))
    assert_true(os.remove_file(fb))
    assert_true(os.remove_file(fc))
    assert_true(os.remove_file(nested))
    var sub = base.clone
    sub.push_str("/sub")
    assert_true(os.remove_file(sub))
    assert_true(os.remove_file(base))
    assert_true(!os.is_dir(base))

    var s = String.from("hello")
    assert_eq(s.len.u64, 5)
    s.clear
    assert_eq(s.len.u64, 0)
    assert_true(s.is_empty)
    assert_true(s == "")
    s.push_str("ok")
    assert_true(s == "ok")
    os.println(s)
}
`
	prog := parseAndCheckSource(t, "os_selftest.slc", src)
	cSrc, err := EmitC(prog, EmitOptions{})
	if err != nil {
		t.Fatalf("EmitC failed: %v", err)
	}
	for _, tc := range []struct {
		name  string
		flags []string
	}{
		{"default", []string{"-Werror"}},
		{"asan_ubsan", []string{"-Werror", "-fsanitize=address,undefined"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := filepath.Join(t.TempDir(), "os_selftest")
			if err := CompileC23(cSrc, BuildOptions{
				OutputPath: bin,
				OptLevel:   "-O2",
				ExtraFlags: tc.flags,
			}); err != nil {
				t.Fatalf("CompileC23 (%s) failed: %v", tc.name, err)
			}
			out := runBinary(t, bin)
			if out != "ok" {
				t.Fatalf("output = %q, want %q", out, "ok")
			}
		})
	}
}

func TestNestedListStructMutation(t *testing.T) {
	src := `package nestedmut

struct Bucket {
    count u32
    label String
    items List[u32]
    tags Map[String, u32]
}

pub fn main() {
    var buckets = List[Bucket].new
    buckets.push(move Bucket{
        count: 1,
        label: String.from("init"),
        items: List[u32].new,
        tags: Map[String, u32].new,
    })

    buckets[0].count += 4
    buckets[0].label = String.from("updated")
    buckets[0].items.push(10)
    buckets[0].items.push(20)
    buckets[0].tags.set(String.from("a"), 77)
    buckets[0].tags.set("b", 88)

    assert_eq(buckets[0].count.u64, 5)
    assert_true(buckets[0].label == "updated")
    assert_eq(buckets[0].items.len.u64, 2)
    assert_eq(buckets[0].items[0].u64, 10)
    assert_eq(buckets[0].items[1].u64, 20)
    assert_eq((buckets[0].tags.get("a") ?? 0).u64, 77)
    assert_eq((buckets[0].tags.get("b") ?? 0).u64, 88)
    os.println("NESTED_LIST_MUT_OK")
}
`
	prog := parseAndCheckSource(t, "nestedmut.slc", src)
	cSrc, err := EmitC(prog, EmitOptions{})
	if err != nil {
		t.Fatalf("EmitC failed: %v", err)
	}
	for _, tc := range []struct {
		name  string
		flags []string
	}{
		{"default", []string{"-Werror"}},
		{"asan_ubsan", []string{"-Werror", "-fsanitize=address,undefined"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := filepath.Join(t.TempDir(), "nestedmut")
			if err := CompileC23(cSrc, BuildOptions{
				OutputPath: bin,
				OptLevel:   "-O2",
				ExtraFlags: tc.flags,
			}); err != nil {
				t.Fatalf("CompileC23 (%s) failed: %v", tc.name, err)
			}
			out := runBinary(t, bin)
			if out != "NESTED_LIST_MUT_OK" {
				t.Fatalf("output = %q, want %q", out, "NESTED_LIST_MUT_OK")
			}
		})
	}
}

func TestDecisionTreeCodegenAndRun(t *testing.T) {
	u16 := hir.IntType(16, false)
	u8 := hir.IntType(8, false)
	u64 := hir.IntType(64, false)

	patterns := []pat.Pattern{
		{
			ArmIndex: 0,
			Segments: []pat.Segment{
				{Width: 4, Mask: 0xF, Value: 0x1},
				{Width: 4, Binding: "reg"},
				{Width: 8, Binding: "imm"},
			},
		},
		{
			ArmIndex: 1,
			Segments: []pat.Segment{
				{Width: 4, Mask: 0xF, Value: 0x2},
				{Width: 12, IsWild: true},
			},
		},
	}
	res := pat.Analyze(16, patterns, true, span.Span{})
	if !res.OK || res.Plan == nil || res.Plan.Kind != pat.PlanDecisionTree {
		t.Fatalf("expected PlanDecisionTree from pat.Analyze, got ok=%v plan=%+v diags=%+v", res.OK, res.Plan, res.Diagnostics)
	}

	me := &hir.SwitchExpr{
		Scrutinee: &hir.IdentExpr{Name: "op", Type: u16},
		PatPlan:   res.Plan,
		Type:      u64,
		Arms: []*hir.SwitchArm{
			{
				Index: 0,
				Items: []hir.SwitchItem{{
					Kind: hir.ArmBitPat,
					Bindings: []hir.SwitchBinding{
						{Name: "reg", Type: hir.IntType(4, false), MSB: 11, LSB: 8},
						{Name: "imm", Type: u8, MSB: 7, LSB: 0},
					},
				}},
				Body: &hir.Block{
					Type: u64,
					TailExpr: &hir.BinaryExpr{
						Op:    hir.BinAdd,
						Left:  &hir.ConvertExpr{Kind: hir.ConvertZX, TargetType: u64, Src: &hir.IdentExpr{Name: "reg", Type: hir.IntType(4, false)}, Type: u64},
						Right: &hir.ConvertExpr{Kind: hir.ConvertZX, TargetType: u64, Src: &hir.IdentExpr{Name: "imm", Type: u8}, Type: u64},
						Type:  u64,
					},
				},
			},
			{
				Index: 1,
				Items: []hir.SwitchItem{{Kind: hir.ArmBitPat}},
				Body: &hir.Block{
					Type:     u64,
					TailExpr: &hir.IntLitExpr{Value: 99, Type: u64},
				},
			},
			{
				Index:     2,
				IsDefault: true,
				Items:     []hir.SwitchItem{{Kind: hir.ArmWildcard}},
				Body: &hir.Block{
					Type:     u64,
					TailExpr: &hir.IntLitExpr{Value: 7, Type: u64},
				},
			},
		},
	}

	decodeFn := &hir.FuncDef{
		Name:        "decode16",
		MangledName: "decode16",
		Params:      []*hir.ParamDef{{Name: "op", Mode: hir.ModeRead, Type: u16}},
		ReturnType:  u64,
		Body: &hir.Block{
			Type:     u64,
			Stmts:    []hir.Stmt{&hir.ReturnStmt{Value: me}},
			Diverges: true,
		},
	}
	mainFn := &hir.FuncDef{
		Name:        "main",
		MangledName: "main",
		ReturnType:  hir.VoidType(),
		Body: &hir.Block{
			Type: hir.VoidType(),
			Stmts: []hir.Stmt{
				&hir.ExprStmt{Expr: &hir.CallExpr{
					CalleeName: "assert_eq", CalleeMangled: "assert_eq", IsBuiltinRuntime: true,
					Args: []hir.Expr{
						&hir.CallExpr{CalleeName: "decode16", CalleeMangled: "decode16", Args: []hir.Expr{&hir.IntLitExpr{Value: 0x130A, Type: u16}}, ArgModes: []hir.ParamMode{hir.ModeRead}, Type: u64},
						&hir.IntLitExpr{Value: 13, Type: u64},
					},
					Type: hir.VoidType(),
				}},
				&hir.ExprStmt{Expr: &hir.CallExpr{
					CalleeName: "assert_eq", CalleeMangled: "assert_eq", IsBuiltinRuntime: true,
					Args: []hir.Expr{
						&hir.CallExpr{CalleeName: "decode16", CalleeMangled: "decode16", Args: []hir.Expr{&hir.IntLitExpr{Value: 0x2FFF, Type: u16}}, ArgModes: []hir.ParamMode{hir.ModeRead}, Type: u64},
						&hir.IntLitExpr{Value: 99, Type: u64},
					},
					Type: hir.VoidType(),
				}},
				&hir.ExprStmt{Expr: &hir.CallExpr{
					CalleeName: "assert_eq", CalleeMangled: "assert_eq", IsBuiltinRuntime: true,
					Args: []hir.Expr{
						&hir.CallExpr{CalleeName: "decode16", CalleeMangled: "decode16", Args: []hir.Expr{&hir.IntLitExpr{Value: 0x5000, Type: u16}}, ArgModes: []hir.ParamMode{hir.ModeRead}, Type: u64},
						&hir.IntLitExpr{Value: 7, Type: u64},
					},
					Type: hir.VoidType(),
				}},
				&hir.ExprStmt{Expr: &hir.CallExpr{
					CalleeName: "print_u64", CalleeMangled: "print_u64", IsBuiltinRuntime: true,
					Args: []hir.Expr{&hir.IntLitExpr{Value: 123, Type: u64}},
					Type: hir.VoidType(),
				}},
			},
		},
	}

	prog := &hir.Program{
		Package:       "dtree",
		Funcs:         []*hir.FuncDef{decodeFn, mainFn},
		FuncByMangled: map[string]*hir.FuncDef{"decode16": decodeFn, "main": mainFn},
	}

	cSrc, err := EmitC23(prog)
	if err != nil {
		t.Fatalf("EmitC23 failed: %v", err)
	}
	bin := filepath.Join(t.TempDir(), "dtree")
	if err := CompileC23(cSrc, BuildOptions{
		OutputPath: bin,
		OptLevel:   "-O2",
		ExtraFlags: []string{"-Werror"},
	}); err != nil {
		t.Fatalf("CompileC23 failed: %v", err)
	}
	out := runBinary(t, bin)
	if out != "123" {
		t.Fatalf("output = %q, want %q", out, "123")
	}
}
