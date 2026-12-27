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
    if {
    case x < 10: 1
    case x < 20: 2
    else: 3
    }

fn sign_ext_rel(rel u8, pc u16) u16 = (pc.i16 + rel.i8.i16).u16

fn make_opt(flag bool) u32 | None {
    if flag {
        77
    } else {
        none
    }
}

fn make_str_opt(flag bool) String | None {
    if flag {
        String.from("owned")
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

    // 11. Tuples, Optionals, ??, narrowing
    let (pa, pb) = make_pair(10, 20)
    assert_eq(pa.u64, 11)
    assert_eq(pb.u64, 22)
    let tup = make_pair(3, 4)
    assert_eq(tup.0.u64, 4)
    assert_eq(tup.1.u64, 6)

    assert_true(make_opt(true) != none)
    assert_true(make_opt(false) == none)
    assert_eq((make_opt(true) ?? os.exit(1)).u64, 77)
    assert_eq((make_opt(false) ?? 55).u64, 55)
    let s = make_str_opt(true)
    if s != none {
        assert_true(s == "owned")
    } else {
        assert_true(false)
    }

    // 12. Tagged enum & recursive drop
    let ev = Value.Pair(9, String.from("hi"))
    if ev {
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
    let popped = items.pop()
    if popped != none {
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
    nodes.clear()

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

    let entries = os.list_dir(nested)
    if entries != none {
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
    s.clear()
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

func TestWasm32ExportSIMDInterpAndFreestanding(t *testing.T) {
	src := `package wasmtest

@export(wasm)
pub fn add_u32(a u32, b u32) u32 = a + b

@export(wasm)
pub fn simd_add(p []u8, q []u8, out mut []u8) {
    let a = u8x16.load(p)
    let b = u8x16.load(q)
    let c = a + b
    c.store(mut out)
}

@interp
fn step_a(n u32, acc u32) u32 {
    if n == 0 {
        return acc
    }
    become step_b(n - 1, acc + n)
}

@interp
fn step_b(n u32, acc u32) u32 {
    if n == 0 {
        return acc
    }
    become step_a(n - 1, acc ^ n)
}

@export(wasm)
pub fn run_interp(n u32) u32 = step_a(n, 0)

@export(wasm)
pub fn use_alloc_and_shift(n usize, s usize) usize {
    var xs = List[u8].new
    xs.push((n & 255).u8)
    var msg = String.from("val=")
    msg.push_u64(n.u64)
    let _b = msg.byte_at(0)
    let arr = [1.u8, 2, 3, 4]
    let _v = arr[0]
    let shifted = (n << s) | (n >> 1)
    let _bit = n.bit(1)
    shifted + xs.len + msg.len
}

pub fn main() {
    let _ = add_u32(1, 2)
}
`
	prog := parseAndCheckSource(t, "wasmtest.slc", src)
	tmp := t.TempDir()

	for _, dbg := range []bool{false, true} {
		cSrc, err := EmitC(prog, EmitOptions{Target: "wasm32", Debug: dbg})
		if err != nil {
			t.Fatalf("EmitC(wasm32, debug=%v) failed: %v", dbg, err)
		}
		if !strings.Contains(cSrc, `SLC_EXPORT_WASM("add_u32")`) || !strings.Contains(cSrc, "SLC_WASM_FREESTANDING") {
			t.Fatalf("debug=%v: generated wasm32 C missing export or freestanding markers", dbg)
		}
		if strings.Contains(cSrc, "#include <stdio.h>") || strings.Contains(cSrc, "#include <stdlib.h>") {
			t.Fatalf("debug=%v: freestanding wasm32 C must not include stdio.h or stdlib.h", dbg)
		}
		cPath := filepath.Join(tmp, "wasm.c")
		objPath := filepath.Join(tmp, "wasm.o")
		if err := os.WriteFile(cPath, []byte(cSrc), 0o644); err != nil {
			t.Fatalf("write wasm.c: %v", err)
		}
		opt := "-O2"
		args := []string{"--target=wasm32", "-std=c23", opt, "-fno-math-errno", "-msimd128", "-mtail-call", "-mbulk-memory", "-nostdlib", "-Wall", "-Wextra", "-Werror", "-Wno-unused-parameter", "-Wno-unused-function"}
		if dbg {
			args[2] = "-O0"
			args = append(args, "-g", "-DSLC_DEBUG")
		}
		args = append(args, "-c", cPath, "-o", objPath)
		if out, err := exec.Command("/usr/bin/clang", args...).CombinedOutput(); err != nil {
			t.Fatalf("clang wasm32 -Werror failed (debug=%v): %v\n%s", dbg, err, string(out))
		}
	}

	cRel, err := EmitC(prog, EmitOptions{Target: "wasm32"})
	if err != nil {
		t.Fatalf("EmitC failed: %v", err)
	}
	asmRel := filepath.Join(tmp, "wasm_rel.s")
	if err := CompileC23(cRel, BuildOptions{OutputPath: asmRel, EmitAsm: true, OptLevel: "-O2", Target: "wasm32"}); err != nil {
		t.Fatalf("CompileC23 wasm32 -O2 asm failed: %v", err)
	}
	sRelBytes, err := os.ReadFile(asmRel)
	if err != nil {
		t.Fatalf("read wasm_rel.s: %v", err)
	}
	sRel := string(sRelBytes)
	for _, want := range []string{"v128.load", "v128.store", ".export_name\tadd_u32", ".export_name\tsimd_add", ".export_name\trun_interp", ".export_name\tslc_alloc", ".export_name\tslc_free"} {
		if !strings.Contains(sRel, want) {
			t.Errorf("wasm_rel.s missing %q", want)
		}
	}

	asmO0 := filepath.Join(tmp, "wasm_o0.s")
	if err := CompileC23(cRel, BuildOptions{OutputPath: asmO0, EmitAsm: true, OptLevel: "-O0", Target: "wasm32"}); err != nil {
		t.Fatalf("CompileC23 wasm32 -O0 asm failed: %v", err)
	}
	sO0Bytes, err := os.ReadFile(asmO0)
	if err != nil {
		t.Fatalf("read wasm_o0.s: %v", err)
	}
	if !strings.Contains(string(sO0Bytes), "return_call") {
		t.Errorf("expected return_call in wasm32 -O0 asm")
	}
}

func TestCodegenOptimizations(t *testing.T) {
	prog := parseAndCheckFiles(t, []string{
		"examples/mini_psp/cpu.slc",
		"examples/mini_psp/vfpu.slc",
	})
	cRel, err := EmitC(prog, EmitOptions{})
	if err != nil {
		t.Fatalf("EmitC release failed: %v", err)
	}
	if !strings.Contains(cRel, "SLC_COLD") || !strings.Contains(cRel, "SLC_UNLIKELY") {
		t.Errorf("expected SLC_COLD and SLC_UNLIKELY in generated C")
	}
	if idx := strings.Index(cRel, "struct slc_union_Lu32_CNone_R {"); idx >= 0 {
		body := cRel[idx:]
		if end := strings.Index(body, "};"); end > 0 {
			body = body[:end]
		}
		uPos := strings.Index(body, "} u;")
		tagPos := strings.Index(body, "uint8_t tag;")
		if uPos < 0 || tagPos < 0 || uPos >= tagPos {
			t.Errorf("expected union struct payload `} u;` before `uint8_t tag;`, got:\n%s", body)
		}
	} else {
		t.Errorf("expected struct slc_union_Lu32_CNone_R definition in mini_psp C")
	}
	if !strings.Contains(cRel, "SLC_ASSUME(") {
		t.Errorf("expected SLC_ASSUME for sub-width internal params in release build")
	}

	// Ensure exported functions and debug builds do NOT emit SLC_ASSUME in their body.
	expSrc := `package assumetest
@export(c)
pub fn pub_u5(x u5) u32 = x.u32
fn priv_u5(x u5) u32 = x.u32
pub fn main() {
    assert_eq(priv_u5(3).u64, 3)
}
`
	expProg := parseAndCheckSource(t, "assumetst.slc", expSrc)
	expRel, err := EmitC(expProg, EmitOptions{})
	if err != nil {
		t.Fatalf("EmitC assumetst release failed: %v", err)
	}
	if i := strings.Index(expRel, "SLC_EXPORT uint32_t pub_u5("); i < 0 {
		t.Fatalf("missing exported pub_u5 definition")
	} else {
		pubBody := expRel[i:]
		if end := strings.Index(pubBody, "\n}"); end > 0 {
			pubBody = pubBody[:end]
		}
		if strings.Contains(pubBody, "SLC_ASSUME(") {
			t.Errorf("exported function must not contain SLC_ASSUME:\n%s", pubBody)
		}
	}
	if i := strings.Index(expRel, "static uint32_t slc_fn_priv_u5(uint8_t x) {"); i < 0 {
		t.Fatalf("missing priv_u5 definition")
	} else {
		privBody := expRel[i:]
		if end := strings.Index(privBody, "\n}"); end > 0 {
			privBody = privBody[:end]
		}
		if !strings.Contains(privBody, "SLC_ASSUME(") {
			t.Errorf("internal sub-width function should contain SLC_ASSUME:\n%s", privBody)
		}
	}
	expDbg, err := EmitC(expProg, EmitOptions{Debug: true})
	if err != nil {
		t.Fatalf("EmitC assumetst debug failed: %v", err)
	}
	if strings.Contains(expDbg, "\n    SLC_ASSUME(") {
		t.Errorf("debug build must not emit SLC_ASSUME calls")
	}

	// Verify --target-cpu=x86-64-v2 builds cleanly and inspect mini_psp asm optimizations.
	tmp := t.TempDir()
	asmPath := filepath.Join(tmp, "mini_psp.s")
	if err := CompileC23(cRel, BuildOptions{
		OutputPath: asmPath,
		EmitAsm:    true,
		OptLevel:   "-O2",
		TargetCPU:  "x86-64-v2",
	}); err != nil {
		t.Fatalf("CompileC23 mini_psp asm (-march=x86-64-v2) failed: %v", err)
	}
	asmBytes, err := os.ReadFile(asmPath)
	if err != nil {
		t.Fatalf("read mini_psp.s: %v", err)
	}
	asmStr := string(asmBytes)
	if i := strings.Index(asmStr, "Allegrex__read_or_default:"); i >= 0 {
		fnAsm := asmStr[i:]
		if end := strings.Index(fnAsm, ".Lfunc_end"); end > 0 {
			fnAsm = fnAsm[:end]
		}
		if strings.Contains(fnAsm, "shlq\t$32") || strings.Contains(fnAsm, "shrq\t$32") {
			t.Errorf("Allegrex__read_or_default still contains 32-bit pack shifts:\n%s", fnAsm)
		}
	}
	// Verify an exported `u32 | None` with `??` function is present in asm and has no 32-bit pack shifts.
	optProg := parseAndCheckSource(t, "opt_t.slc", `package optt
@export(c)
pub fn read_opt_or(flag bool, v u32) u32 {
    let o u32 | None = if flag { v } else { none }
    o ?? 99
}
pub fn main() {
    assert_eq(read_opt_or(true, 7).u64, 7)
}
`)
	optC, err := EmitC(optProg, EmitOptions{})
	if err != nil {
		t.Fatalf("EmitC opt_t failed: %v", err)
	}
	optS := filepath.Join(tmp, "opt_t.s")
	if err := CompileC23(optC, BuildOptions{OutputPath: optS, EmitAsm: true, OptLevel: "-O2"}); err != nil {
		t.Fatalf("CompileC23 opt_t asm failed: %v", err)
	}
	optAsmBytes, err := os.ReadFile(optS)
	if err != nil {
		t.Fatalf("read opt_t.s: %v", err)
	}
	optAsm := string(optAsmBytes)
	optIdx := strings.Index(optAsm, "read_opt_or:")
	if optIdx < 0 {
		t.Fatalf("expected exported symbol read_opt_or in opt_t.s:\n%s", optAsm)
	}
	optFnAsm := optAsm[optIdx:]
	if end := strings.Index(optFnAsm, ".Lfunc_end"); end > 0 {
		optFnAsm = optFnAsm[:end]
	}
	if strings.Contains(optFnAsm, "shlq\t$32") || strings.Contains(optFnAsm, "shrq\t$32") || strings.Contains(optFnAsm, "shl ") || strings.Contains(optFnAsm, "shr ") {
		t.Errorf("read_opt_or contains unexpected pack shifts:\n%s", optFnAsm)
	}
	// Verify -fno-math-errno removes libm errno branch for raw sqrtf.
	sqrtProg := parseAndCheckSource(t, "sqrt_t.slc", `package sqrtt
pub fn my_sqrt(x f32) f32 = x.sqrt
pub fn main() { let _ = my_sqrt(4.0); }
`)
	sqrtC, err := EmitC(sqrtProg, EmitOptions{})
	if err != nil {
		t.Fatalf("EmitC sqrt failed: %v", err)
	}
	sqrtS := filepath.Join(tmp, "sqrt.s")
	if err := CompileC23(sqrtC, BuildOptions{OutputPath: sqrtS, EmitAsm: true, OptLevel: "-O2"}); err != nil {
		t.Fatalf("CompileC23 sqrt asm failed: %v", err)
	}
	sqrtAsmBytes, err := os.ReadFile(sqrtS)
	if err != nil {
		t.Fatalf("read sqrt.s: %v", err)
	}
	if strings.Contains(string(sqrtAsmBytes), "sqrtf@PLT") {
		t.Errorf("expected -fno-math-errno to eliminate sqrtf@PLT branch:\n%s", string(sqrtAsmBytes))
	}
}

func TestNativeTargetCPUFlag(t *testing.T) {
	if got := nativeTargetCPUFlag("arm64", "apple-m1"); got != "-mcpu=apple-m1" {
		t.Fatalf("arm64 flag = %q, want -mcpu=apple-m1", got)
	}
	if got := nativeTargetCPUFlag("arm", "cortex-a76"); got != "-mcpu=cortex-a76" {
		t.Fatalf("arm flag = %q, want -mcpu=cortex-a76", got)
	}
	if got := nativeTargetCPUFlag("amd64", "x86-64-v2"); got != "-march=x86-64-v2" {
		t.Fatalf("amd64 flag = %q, want -march=x86-64-v2", got)
	}
}

func TestShiftAssignInlineConstArrayAndOffsetOf(t *testing.T) {
	prog := parseAndCheckSource(t, "ma_run.slc", `package marun
const N usize = 2
const M usize = N * 2

@repr(c)
struct Pair {
    tag u8
    _pad [3]u8
    vals [M]u32
}

@inline(always)
fn fast_sh(mut x u32, amt u8) u32 {
    x <<= amt
    x >>= 1
    x
}

@inline(never)
fn slow_sh(mut x i32) i32 {
    x >>= 33
    x
}

pub fn main() {
    var a u32 = 3
    a = fast_sh(mut a, 2)
    assert_eq(a.u64, 6)
    var s i32 = -16
    s = slow_sh(mut s)
    assert_true(s == -8)
    assert_eq(offset_of(Pair, vals).u64, 4)
    assert_eq(size_of(Pair).u64, 20)
    os.println("MA_OK")
}
`)
	csrc, err := EmitC(prog, EmitOptions{})
	if err != nil {
		t.Fatalf("EmitC: %v", err)
	}
	if !strings.Contains(csrc, "SLC_ALWAYS_INLINE") || !strings.Contains(csrc, "SLC_NOINLINE") {
		t.Fatalf("expected SLC_ALWAYS_INLINE and SLC_NOINLINE in emitted C")
	}
	tmp := t.TempDir()
	for _, debug := range []bool{false, true} {
		mode := "rel"
		if debug {
			mode = "dbg"
		}
		bin := filepath.Join(tmp, "ma_"+mode)
		cs, err := EmitC(prog, EmitOptions{Debug: debug})
		if err != nil {
			t.Fatalf("EmitC(%s): %v", mode, err)
		}
		if err := CompileC23(cs, BuildOptions{OutputPath: bin, Debug: debug}); err != nil {
			t.Fatalf("CompileC23(%s): %v", mode, err)
		}
		out, err := exec.Command(bin).CombinedOutput()
		if err != nil {
			t.Fatalf("run %s failed: %v\n%s", mode, err, string(out))
		}
		if !strings.Contains(string(out), "MA_OK") {
			t.Fatalf("unexpected output (%s): %s", mode, string(out))
		}
	}
}

func TestSimdB1RuntimeAndPortability(t *testing.T) {
	prog := parseAndCheckSource(t, "simd_b1.slc", `package simdb1
pub fn main() {
    // Scalar constructors + constant lane read/write/compound assign
    var fv = f32x4(-3.0, 1.5, 4.0, 10.0)
    assert_true(fv[0] == -3.0)
    fv[1] = 2.0
    fv[2] += 1.0
    assert_true(fv[1] == 2.0)
    assert_true(fv[2] == 5.0)

    let dv = f64x2(-0.0, -7.5).abs
    assert_true(dv[0] == 0.0 && dv[1] == 7.5)

    // Comparisons, select, min/max/clamp, mask reductions
    let thr = f32x4.splat(3.0)
    let ge_m = fv.ge(thr)
    let lt_m = fv.lt(thr)
    assert_true(ge_m.any)
    assert_true(!ge_m.all)
    assert_eq(ge_m.bitmask.u64, 0b1100)
    assert_eq(lt_m.bitmask.u64, 0b0011)
    assert_true(fv.eq(fv).all)
    assert_true(!fv.ne(fv).any)
    assert_eq(fv.le(thr).bitmask.u64, 0b0011)
    assert_eq(fv.gt(thr).bitmask.u64, 0b1100)

    let sel = ge_m.select(fv, f32x4.splat(-1.0))
    assert_true(sel[0] == -1.0 && sel[1] == -1.0 && sel[2] == 5.0 && sel[3] == 10.0)

    let cl = fv.clamp(f32x4.splat(0.0), f32x4.splat(6.0))
    assert_true(cl[0] == 0.0 && cl[1] == 2.0 && cl[2] == 5.0 && cl[3] == 6.0)
    let mn = fv.min(f32x4.splat(4.0))
    let mx = fv.max(f32x4.splat(4.0))
    assert_true(mn[3] == 4.0 && mx[0] == 4.0)

    // Signed integer abs (including INT32_MIN wrapping) and conversions
    let iv = i32x4(-2147483648, -5, 0, 7)
    let ia = iv.abs
    assert_eq(ia[1].i64.u64, 5)
    assert_eq(ia[2].i64.u64, 0)
    assert_eq(ia[3].i64.u64, 7)
    assert_true(cl.to_i32x4[2] == 5 && cl.to_u32x4[3] == 6)
    let fconv = i32x4(1, 2, 3, 4).to_f32x4
    assert_true(fconv[3] == 4.0)
    let f64c = i64x2(-3, 9).to_f64x2
    assert_true(f64c[0] == -3.0 && f64c[1] == 9.0)

    // Saturating pack
    let pu16 = i32x4(-10, 100, 70000, 65535).pack_u16_sat(i32x4(0, 1, 2, 3))
    assert_eq(pu16[0].u64, 0)
    assert_eq(pu16[1].u64, 100)
    assert_eq(pu16[2].u64, 65535)
    let pi16 = i32x4(-40000, 40000, -1, 1).pack_i16_sat(i32x4(0, 0, 0, 0))
    assert_true(pi16[0] == -32768 && pi16[1] == 32767)
    let pu8 = i16x8(-5, 0, 128, 300, 255, 1, 2, 3).pack_u8_sat(i16x8.splat(42))
    assert_eq(pu8[0].u64, 0)
    assert_eq(pu8[3].u64, 255)
    assert_eq(pu8[8].u64, 42)
    let pi8 = i16x8(-200, 200, 0, 1, -1, 127, -128, 5).pack_i8_sat(i16x8.splat(0))
    assert_true(pi8[0] == -128 && pi8[1] == 127)

    // Widening
    let wlo = u8x16.splat(200).widen_lo
    let whi = f32x4(1.0, 2.0, 3.0, 4.0).widen_hi
    assert_eq(wlo[0].u64, 200)
    assert_true(whi[0] == 3.0 && whi[1] == 4.0)

    os.println("SIMD_B1_OK")
}
`)

	tmp := t.TempDir()
	for _, debug := range []bool{false, true} {
		mode := "release"
		if debug {
			mode = "debug"
		}
		t.Run("clang_"+mode, func(t *testing.T) {
			csrc, err := EmitC(prog, EmitOptions{Debug: debug})
			if err != nil {
				t.Fatalf("EmitC: %v", err)
			}
			bin := filepath.Join(tmp, "simd_"+mode)
			if err := CompileC23(csrc, BuildOptions{OutputPath: bin, Debug: debug}); err != nil {
				t.Fatalf("CompileC23(%s): %v", mode, err)
			}
			out, err := exec.Command(bin).CombinedOutput()
			if err != nil {
				t.Fatalf("run %s failed: %v\n%s", mode, err, string(out))
			}
			if !strings.Contains(string(out), "SIMD_B1_OK") {
				t.Fatalf("unexpected output: %s", string(out))
			}
		})
	}

	t.Run("gcc_portable", func(t *testing.T) {
		gccPath, err := exec.LookPath("gcc")
		if err != nil {
			t.Skip("gcc not on PATH")
		}
		csrc, err := EmitC(prog, EmitOptions{PortableC: true})
		if err != nil {
			t.Fatalf("EmitC(portable): %v", err)
		}
		cFile := filepath.Join(tmp, "simd_port.c")
		bin := filepath.Join(tmp, "simd_gcc")
		if err := os.WriteFile(cFile, []byte(csrc), 0o644); err != nil {
			t.Fatalf("write c: %v", err)
		}
		cmd := exec.Command(gccPath, "-std=gnu11", "-O2", "-Wall", "-Wextra", "-Werror", "-Wno-unused-parameter", "-Wno-unused-function", cFile, "-lm", "-o", bin)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("gcc portable failed: %v\n%s", err, string(out))
		}
		out, err := exec.Command(bin).CombinedOutput()
		if err != nil {
			t.Fatalf("run gcc failed: %v\n%s", err, string(out))
		}
		if !strings.Contains(string(out), "SIMD_B1_OK") {
			t.Fatalf("unexpected gcc output: %s", string(out))
		}
	})

	t.Run("wasm32_simd128", func(t *testing.T) {
		clangPath, err := exec.LookPath("clang")
		if err != nil {
			t.Skip("clang not on PATH")
		}
		csrc, err := EmitC(prog, EmitOptions{Target: "wasm32"})
		if err != nil {
			t.Fatalf("EmitC(wasm32): %v", err)
		}
		cFile := filepath.Join(tmp, "simd_wasm.c")
		oFile := filepath.Join(tmp, "simd_wasm.o")
		if err := os.WriteFile(cFile, []byte(csrc), 0o644); err != nil {
			t.Fatalf("write c: %v", err)
		}
		cmd := exec.Command(clangPath,
			"--target=wasm32", "-std=c23", "-O2", "-fno-math-errno",
			"-msimd128", "-mtail-call", "-mbulk-memory", "-nostdlib",
			"-DSLC_WASM_FREESTANDING", "-DSLC_WASM_REACTOR",
			"-Wall", "-Wextra", "-Werror", "-Wno-unused-parameter", "-Wno-unused-function",
			"-c", cFile, "-o", oFile,
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("clang wasm32 simd128 failed: %v\n%s", err, string(out))
		}
	})
}

func TestUnionCodegenAndRuntime(t *testing.T) {
	src := `package unionrt

struct ErrMsg {
    code u32
    msg String
}

fn make_res(kind u32) String | ErrMsg {
    if kind == 0 {
        return String.from("hello_owned")
    }
    ErrMsg{code: kind, msg: String.from("boom_owned")}
}

fn take_and_drop_str(move s String) usize = s.len

fn move_out_narrow(kind u32) usize {
    let r = make_res(kind)
    if r is String {
        return take_and_drop_str(move r)
    }
    let e = r
    assert_eq(e.code.u64, kind.u64)
    assert_true(e.msg == "boom_owned")
    e.msg.len
}

fn switch_break_in_loop() u32 {
    var i u32 = 0
    var sum u32 = 0
    for i < 10 {
        let cur u32 | None = if i == 5 { none } else { i }
        if cur {
        case None:
            break
        case v u32:
            sum += v
        }
        i += 1
    }
    sum
}

fn arr_union(flag bool) [4]u8 | ErrMsg {
    if flag {
        let a [4]u8 = [10, 20, 30, 40]
        return a
    }
    ErrMsg{code: 9, msg: String.from("err")}
}

fn coalesce_multi(x u32 | ErrMsg | None) u32 {
    let r = x ?? 99
    if r {
    case u32: r
    case ErrMsg: r.code
    }
}

pub fn main() {
    assert_eq(move_out_narrow(0).u64, 11)
    assert_eq(move_out_narrow(7).u64, 10)
    assert_eq(switch_break_in_loop().u64, 10)

    let au = arr_union(true)
    if au is [4]u8 {
        assert_eq(au[0].u64, 10)
        assert_eq(au[3].u64, 40)
    } else {
        assert_true(false)
    }
    let au2 = arr_union(false)
    if au2 is ErrMsg {
        assert_eq(au2.code.u64, 9)
    } else {
        assert_true(false)
    }

    // List[u32 | None].pop & Map[String, u32 | None].get
    var lst = List[u32 | None].new
    lst.push(42)
    lst.push(none)
    let p1 = lst.pop()
    assert_true(p1 == none)
    let p2 = lst.pop()
    if p2 != none {
        assert_eq(p2.u64, 42)
    } else {
        assert_true(false)
    }

    var mp = Map[String, u32 | None].new
    mp.set(String.from("k"), 123)
    let g1 = mp.get("k")
    if g1 != none {
        assert_eq(g1.u64, 123)
    } else {
        assert_true(false)
    }
    assert_true(mp.get("missing") == none)

    // Multi-member ??
    assert_eq(coalesce_multi(none).u64, 99)
    assert_eq(coalesce_multi(7).u64, 7)

    // Switch on owned local union (must inspect tag directly without temp copy)
    let loc u32 | None = 55
    let lv = if loc {
    case v u32: v
    else: 0
    }
    assert_eq(lv.u64, 55)

    // Unified tagless if { case ...: ... else: ... } as expression
    let sign = if {
    case lv < 10: 0
    case lv > 10: 2
    else: 1
    }
    assert_eq(sign.u64, 2)

    // Nested plain if right before outer else: in pattern if
    var nested_out u32 = 0
    if loc {
    case u32:
        if loc > 50 {
            nested_out = loc
        }
    else:
        nested_out = 999
    }
    assert_eq(nested_out.u64, 55)

    os.println("UNION_RT_OK")
}
`
	prog := parseAndCheckSource(t, "unionrt.slc", src)
	cDbg, err := EmitC(prog, EmitOptions{Debug: true})
	if err != nil {
		t.Fatalf("EmitC debug failed: %v", err)
	}
	// Verify zero-copy switch on local union `loc`.
	if !strings.Contains(cDbg, "if (loc.tag == ") {
		t.Errorf("expected zero-copy `if (loc.tag == ...)` in generated C")
	}

	tmp := t.TempDir()
	bin := filepath.Join(tmp, "unionrt_dbg")
	if err := CompileC23(cDbg, BuildOptions{OutputPath: bin, Debug: true}); err != nil {
		t.Fatalf("CompileC23 debug failed: %v", err)
	}
	cmd := exec.Command(bin)
	cmd.Env = append(os.Environ(), "ASAN_OPTIONS=detect_leaks=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("run unionrt_dbg (ASan+LSan) failed: %v\n%s", err, string(out))
	}
	if !strings.Contains(string(out), "UNION_RT_OK") {
		t.Fatalf("unexpected output: %s", string(out))
	}
}

func TestForUnificationStructShorthandAndNicheOwn(t *testing.T) {
	src := `package nichetest

struct Point {
    x u32
    y u32
}

struct Node {
    val u32
    next Own[Node] | None
}

fn make_opt_own(v u32, some_flag bool) Own[u64] | None {
    if some_flag {
        return Own[u64].new(v.u64)
    }
    none
}

pub fn main() {
    // 1. Unified for cond / infinite for + struct field shorthand
    var x u32 = 0
    for x < 4 {
        x += 1
    }
    var y u32 = 0
    for {
        y += 2
        if y == 6 {
            break
        }
    }
    let pt = Point{x, y}
    assert_eq(pt.x.u64, 4)
    assert_eq(pt.y.u64, 6)

    // 2. Own[T] | None 8-byte niche layout (0 tag bytes, NULL == None)
    assert_eq(size_of(Own[u64] | None).u64, 8)
    assert_eq(size_of(Own[Node] | None).u64, 8)

    let o1 = make_opt_own(77, true)
    assert_true(o1 != none)
    assert_true(o1 != none)
    if o1 != none {
        assert_eq(*o1, 77)
    } else {
        assert_true(false)
    }

    let o2 = make_opt_own(0, false)
    assert_true(o2 == none)
    assert_true(o2 == none)
    let fb = o2 ?? Own[u64].new(99)
    assert_eq(*fb, 99)

    // 3. Recursive Own[Node] | None linked list with automatic recursive drop
    let tail = Own[Node].new(Node{val: 20, next: none})
    let head = Node{val: 10, next: move tail}
    assert_eq(head.val.u64, 10)
    if head.next != none {
        // verify non-null via ?? / switch
    }
    let n2 = head.next
    if n2 {
    case Own[Node]:
        assert_eq(n2.val.u64, 20)
    else:
        assert_true(false)
    }

    os.println("NICHE_FOR_SHORTHAND_OK")
}
`
	prog := parseAndCheckSource(t, "nichetest.slc", src)
	cDbg, err := EmitC(prog, EmitOptions{Debug: true})
	if err != nil {
		t.Fatalf("EmitC debug failed: %v", err)
	}
	// Verify Own[T] | None is typedef'd directly to T* (8-byte nullable pointer, not a struct).
	if !strings.Contains(cDbg, "typedef uint64_t *slc_union_Lown_Lu64_R_CNone_R;") {
		t.Errorf("expected 8-byte pointer typedef for Own[u64] | None in generated C")
	}
	if !strings.Contains(cDbg, "typedef Node *slc_union_Lown_LNode_R_CNone_R;") {
		t.Errorf("expected 8-byte pointer typedef for Own[Node] | None in generated C")
	}

	tmp := t.TempDir()
	bin := filepath.Join(tmp, "nichetest_dbg")
	if err := CompileC23(cDbg, BuildOptions{OutputPath: bin, Debug: true}); err != nil {
		t.Fatalf("CompileC23 debug failed: %v", err)
	}
	cmd := exec.Command(bin)
	cmd.Env = append(os.Environ(), "ASAN_OPTIONS=detect_leaks=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("run nichetest_dbg (ASan+LSan) failed: %v\n%s", err, string(out))
	}
	if !strings.Contains(string(out), "NICHE_FOR_SHORTHAND_OK") {
		t.Fatalf("unexpected output: %s", string(out))
	}
}

func TestErrorTypeTryAndDivergingCoalesce(t *testing.T) {
	src := `
package errtest

error IoErr {
    NotFound
    Denied
}

error ParseErr {
    BadLine(u32)
}

error AppErr {
    Io(IoErr)
    Parse(ParseErr)
}

fn read_text(ok bool) String | IoErr {
    if !ok {
        return IoErr.NotFound
    }
    String.from("42")
}

fn parse_num(s String, ok bool) u64 | ParseErr {
    if !ok {
        return ParseErr.BadLine(7)
    }
    42 + s.len.u64 - s.len.u64
}

fn load_chained(io_ok bool, parse_ok bool) u64 | IoErr | ParseErr {
    // Own a heap String before ? so ASan+LSan verifies automatic drop on early return!
    let scratch = String.from("temp-buffer-dropped-on-try")
    let text = read_text(io_ok)?
    let n = parse_num(text, parse_ok)?
    n + scratch.len.u64 - scratch.len.u64
}

fn load_wrapped(io_ok bool, parse_ok bool) u64 | AppErr {
    let text = read_text(io_ok)
    if text is IoErr { return AppErr.Io(text) }
    let n = parse_num(text, parse_ok)
    if n is ParseErr { return AppErr.Parse(n) }
    n
}

fn try_niche_own(has bool) u64 | None {
    let scratch = Own[u64].new(123)
    let opt Own[u64] | None = if has { Own[u64].new(88) } else { none }
    let v = opt?
    *v + *scratch - *scratch
}

fn coalesce_return(opt u64 | None) u64 | None {
    let scratch = String.from("dropped-on-coalesce-return")
    let x = opt ?? return none
    x + scratch.len.u64 - scratch.len.u64
}

fn sum_until_none(arr [4](u64 | None)) u64 {
    var total u64 = 0
    var i usize = 0
    for i < 4 {
        let item = arr[i] ?? break
        total += item
        i += 1
    }
    total
}

fn sum_skip_none(arr [4](u64 | None)) u64 {
    var total u64 = 0
    var i usize = 0
    for i < 4 {
        let cur = arr[i]
        i += 1
        let item = cur ?? continue
        total += item
    }
    total
}

pub fn main() {
    // 1. ? propagation (success, IoErr, ParseErr) + is Error flow narrowing
    let r1 = load_chained(true, true)
    if r1 is Error {
        assert_true(false)
    } else {
        assert_eq(r1, 42)
    }

    let r2 = load_chained(false, true)
    assert_true(r2 is Error)
    if r2 {
    case v u64: assert_true(false)
    case e Error:
        assert_true(e is IoErr)
    }

    let r3 = load_chained(true, false)
    assert_true(r3 is Error)
    if r3 {
    case v u64: assert_true(false)
    case e Error:
        if e {
        case IoErr: assert_true(false)
        case pe ParseErr:
            if pe {
            case ParseErr.BadLine(line): assert_eq(line.u64, 7)
            }
        }
    }

    // 2. Explicit wrapping via flow narrowing
    let w1 = load_wrapped(true, true)
    assert_true(!(w1 is Error))
    let w2 = load_wrapped(false, true)
    assert_true(w2 is AppErr)
    assert_true(w2 is Error)

    // 3. ? on Own[T] | None niche with active heap local drop
    let n1 = try_niche_own(true)
    assert_eq(n1 ?? 0, 88)
    let n2 = try_niche_own(false)
    assert_true(n2 == none)

    // 4. Diverging ?? return / ?? break / ?? continue
    assert_eq(coalesce_return(15) ?? 0, 15)
    assert_true(coalesce_return(none) == none)

    let a [4](u64 | None) = [10, 20, none, 40]
    assert_eq(sum_until_none(a), 30)
    assert_eq(sum_skip_none(a), 70)

    os.println("ERROR_TRY_DIVERGE_OK")
}
`
	prog := parseAndCheckSource(t, "errtest.slc", src)
	cDbg, err := EmitC(prog, EmitOptions{Debug: true})
	if err != nil {
		t.Fatalf("EmitC debug failed: %v", err)
	}
	tmp := t.TempDir()
	bin := filepath.Join(tmp, "errtest_dbg")
	if err := CompileC23(cDbg, BuildOptions{OutputPath: bin, Debug: true}); err != nil {
		t.Fatalf("CompileC23 debug failed: %v", err)
	}
	cmd := exec.Command(bin)
	cmd.Env = append(os.Environ(), "ASAN_OPTIONS=detect_leaks=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("run errtest_dbg (ASan+LSan) failed: %v\n%s", err, string(out))
	}
	if !strings.Contains(string(out), "ERROR_TRY_DIVERGE_OK") {
		t.Fatalf("unexpected output: %s", string(out))
	}
}

func TestFStringInterpolationAndPadding(t *testing.T) {
	src := `
package fstrtest

fn greet(name Str) String {
    f"hello {name}"
}

pub fn main() {
    let pc u16 = 0x00A4
    let addr u32 = 0x089000FF
    let flags u8 = 0b01010011
    let neg i32 = -42
    let mnem Str = "ADDIU"
    let fps f64 = 59.94
    let ok bool = true

    // Hex, binary, decimal zero-padding
    let s1 = f"pc={pc:04x} addr={addr:08X} f={flags:08b}"
    assert_true(s1.eq_str("pc=00a4 addr=089000FF f=01010011"))

    // Signed negative zero-padding & right alignment
    let s2 = f"n={neg:05} r={neg:>5}"
    assert_true(s2.eq_str("n=-0042 r=  -42"))

    // String left/right alignment, float precision, bool, escaped braces
    let s3 = f"[{mnem:<8}] [{mnem:>8}] {fps:.2} {ok} {{ok}}"
    assert_true(s3.eq_str("[ADDIU   ] [   ADDIU] 59.94 true {ok}"))

    // Owned String rvalue interpolation (must drop temporary with zero leaks under ASan+LSan)
    let owned = String.from("Silica")
    let s4 = f"{greet("world")} from {owned} ({1 + 2:02})"
    assert_true(s4.eq_str("hello world from Silica (03)"))

    os.println("FSTRING_OK")
}
`
	prog := parseAndCheckSource(t, "fstrtest.slc", src)
	cDbg, err := EmitC(prog, EmitOptions{Debug: true})
	if err != nil {
		t.Fatalf("EmitC debug failed: %v", err)
	}
	tmp := t.TempDir()
	bin := filepath.Join(tmp, "fstrtest_dbg")
	if err := CompileC23(cDbg, BuildOptions{OutputPath: bin, Debug: true}); err != nil {
		t.Fatalf("CompileC23 debug failed: %v", err)
	}
	cmd := exec.Command(bin)
	cmd.Env = append(os.Environ(), "ASAN_OPTIONS=detect_leaks=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("run fstrtest_dbg (ASan+LSan) failed: %v\n%s", err, string(out))
	}
	if !strings.Contains(string(out), "FSTRING_OK") {
		t.Fatalf("unexpected output: %s", string(out))
	}
}

func TestDeferBlockScopedLIFO(t *testing.T) {
	src := `
package defertest

error Fail { Boom }

fn push_event(mut log List[u32], ev u32) {
    log.push(ev)
}

fn run_with_early_try(mut log List[u32], should_fail bool) u32 | Fail {
    defer push_event(mut log, 100)
    let tmp = String.from("heap-resource")
    defer {
        push_event(mut log, 200)
        push_event(mut log, tmp.len.u32)
    }
    let res u32 | Fail = if should_fail { Fail.Boom } else { 7 }
    let v = res?
    push_event(mut log, v)
    v
}

pub fn main() {
    var log = List[u32].new

    // 1. Nested block-scoped LIFO order
    {
        defer push_event(mut log, 1)
        {
            defer push_event(mut log, 2)
            push_event(mut log, 0)
        }
        defer push_event(mut log, 3)
        push_event(mut log, 4)
    }
    // Expected: 0, 2, 4, 3, 1
    assert_eq(log.len.u64, 5)
    assert_eq(log[0].u64, 0)
    assert_eq(log[1].u64, 2)
    assert_eq(log[2].u64, 4)
    assert_eq(log[3].u64, 3)
    assert_eq(log[4].u64, 1)

    // 2. Loop-scoped defer with continue and break
    var llog = List[u32].new
    var i u32 = 0
    for i < 4 {
        let cur = i
        i += 1
        defer push_event(mut llog, cur + 10)
        if cur == 1 { continue }
        if cur == 2 { break }
        push_event(mut llog, cur)
    }
    // Iter 0: 0, 10; Iter 1 (continue): 11; Iter 2 (break): 12
    assert_eq(llog.len.u64, 4)
    assert_eq(llog[0].u64, 0)
    assert_eq(llog[1].u64, 10)
    assert_eq(llog[2].u64, 11)
    assert_eq(llog[3].u64, 12)

    // 3. Early return via ? executes defers in LIFO order before dropping earlier locals
    var elog = List[u32].new
    let r = run_with_early_try(mut elog, true)
    assert_true(r is Fail)
    // Expected: 200, 13 (len of "heap-resource"), 100
    assert_eq(elog.len.u64, 3)
    assert_eq(elog[0].u64, 200)
    assert_eq(elog[1].u64, 13)
    assert_eq(elog[2].u64, 100)

    os.println("DEFER_OK")
}
`
	prog := parseAndCheckSource(t, "defertest.slc", src)
	cDbg, err := EmitC(prog, EmitOptions{Debug: true})
	if err != nil {
		t.Fatalf("EmitC debug failed: %v", err)
	}
	tmp := t.TempDir()
	bin := filepath.Join(tmp, "defertest_dbg")
	if err := CompileC23(cDbg, BuildOptions{OutputPath: bin, Debug: true}); err != nil {
		t.Fatalf("CompileC23 debug failed: %v", err)
	}
	cmd := exec.Command(bin)
	cmd.Env = append(os.Environ(), "ASAN_OPTIONS=detect_leaks=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("run defertest_dbg (ASan+LSan) failed: %v\n%s", err, string(out))
	}
	if !strings.Contains(string(out), "DEFER_OK") {
		t.Fatalf("unexpected output: %s", string(out))
	}
}

func TestImplOnPrimitiveAndBuiltinTypes(t *testing.T) {
	src := `
package extimpltest

impl u32 {
    fn is_even(self) bool = (self & 1) == 0
    fn bit(self, idx u5) bool = ((self >> idx.u32) & 1) != 0
    fn add_assign(mut self, delta u32) {
        self += delta
    }
    fn mask(width u5) u32 = (1 << width.u32) - 1
}

impl Str {
    fn starts_with_byte(self, b u8) bool {
        if self.len == 0 { return false }
        self.byte_at(0) == b
    }
}

impl String {
    fn push_bang(mut self) {
        self.push_byte('!'.u8)
    }
}

pub fn main() {
    var x u32 = 10
    assert_true(x.is_even)
    assert_true(x.bit(1))
    assert_true(!x.bit(0))
    x.add_assign(5)
    assert_eq(x.u64, 15)
    assert_true(!x.is_even)
    assert_eq(u32.mask(4).u64, 15)

    let s Str = "silica"
    assert_true(s.starts_with_byte('s'.u8))
    assert_true(!s.starts_with_byte('x'.u8))

    var msg = String.from("hi")
    msg.push_bang()
    assert_true(msg.eq_str("hi!"))

    os.println("EXT_IMPL_OK")
}
`
	prog := parseAndCheckSource(t, "extimpltest.slc", src)
	cDbg, err := EmitC(prog, EmitOptions{Debug: true})
	if err != nil {
		t.Fatalf("EmitC debug failed: %v", err)
	}
	tmp := t.TempDir()
	bin := filepath.Join(tmp, "extimpltest_dbg")
	if err := CompileC23(cDbg, BuildOptions{OutputPath: bin, Debug: true}); err != nil {
		t.Fatalf("CompileC23 debug failed: %v", err)
	}
	cmd := exec.Command(bin)
	cmd.Env = append(os.Environ(), "ASAN_OPTIONS=detect_leaks=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("run extimpltest_dbg (ASan+LSan) failed: %v\n%s", err, string(out))
	}
	if !strings.Contains(string(out), "EXT_IMPL_OK") {
		t.Fatalf("unexpected output: %s", string(out))
	}
}

// The portable C must build with GCC too, which accepts less than Clang.
func TestPortableCArrayArgAndFnPointerBitcast(t *testing.T) {
	prog := parseAndCheckSource(t, "args.slc", `package args

extern "C" {
    fn call(cb *const u8, v u32) u32
}

@export(C)
pub fn on_done(v u32) u32 = v + 1

struct S {
    sum u32
}

impl S {
    fn put(mut self, k u32, p [4]u32) { self.sum += p[k & 3] }
    fn outer(mut self, n u32) { self.put(0, [n, 2, 3, 4]) }
}

pub fn main() {
    var s = S{sum: 0}
    s.outer(2)
    s.sum.u64.assert_eq(2)
    unsafe { call(bitcast(*const u8, &on_done), 1).u64.assert_eq(2) }
}
`)
	cSrc, err := EmitC(prog, EmitOptions{PortableC: true})
	if err != nil {
		t.Fatal(err)
	}
	cSrc += "\nuint32_t call(const uint8_t *cb, uint32_t v) { return ((uint32_t (*)(uint32_t))cb)(v); }\n"
	dir := t.TempDir()
	cFile := filepath.Join(dir, "args.c")
	if err := os.WriteFile(cFile, []byte(cSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, cc := range []string{"clang", "gcc"} {
		t.Run(cc, func(t *testing.T) {
			path, err := exec.LookPath(cc)
			if err != nil {
				t.Skip(cc + " not on PATH")
			}
			bin := filepath.Join(dir, cc)
			if out, err := exec.Command(path, "-std=gnu11", cFile, "-lm", "-o", bin).CombinedOutput(); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			runBinary(t, bin)
		})
	}
}

// Arrays as arguments and as the value of `if`, a match and a block. The sanitizers find
// a read of a branch that has ended.
func TestArrayExpressions(t *testing.T) {
	prog := parseAndCheckSource(t, "arrays.slc", `package arrays

fn total(p [2][3]u32) u32 {
    var n u32 = 0
    for i in 0..<2.u32 {
        for j in 0..<3.u32 { n += p[i][j] }
    }
    n
}

fn row(p [3]u32) u32 = p[0] + p[2]

fn fill(mut p [2][3]u32, v u32) {
    p[1][2] = v
    p[0] = [v, v, v]
}

struct Grid {
    cells [2][3]u32
}

fn set(mut p [3]u32, v u32) { p[2] = v }
fn deep(p [2][2][2]u32) u32 = p[1][1][0] + p[1][1][1]
fn inner(p [2][3]u32) u32 = total(p)

struct Line {
    cells [3]u32
    n u32
}

fn sum(p [2][3]u32) u32 = p[0][0] + p[1][2]
fn go(n u32) u32 {
    let x = if n == 2 { [n, 0, 1] } else { [0.u32, 0, 0] }
    row(x).u64.assert_eq(3)
    var y = x
    y = if n == 2 { [y[2], 0, y[0]] } else { x }
    (y[0] * 10 + y[2]).u64.assert_eq(12)
    let g = Line{cells: if n == 2 { x } else { y }, n: 1}
    row(g.cells).u64.assert_eq(3)
    row(unsafe { [n, n, n] }).u64.assert_eq(4)
    row(if n { case 2: [n, 0, 1.u32] else: [0.u32, 0, 0] }).u64.assert_eq(3)
    row(if n == 2 { [n, 0, 1] } else { [0.u32, 0, 0] }) + sum([[n, 1, 1], [1, 1, n * 2]])
}

pub fn main() {
    go(2).u64.assert_eq(9)
    var a [2][3]u32 = [[1, 2, 3], [4, 5, 6]]
    total(a).u64.assert_eq(21)
    row(a[1]).u64.assert_eq(10)
    fill(mut a, 7)
    total(a).u64.assert_eq(37)
    var b = Grid{cells: a}
    var last u32 = 0
    let n u32 = 9
    let g = Grid{cells: a}
    total(g.cells).u64.assert_eq(37)
    fill(mut b.cells, 1)
    set(mut b.cells[1], 5)
    row(b.cells[1]).u64.assert_eq(9)
    for r in a { last = row(r) }
    last.u64.assert_eq(11)
    deep([[[1, 2], [3, 4]], [[5, 6], [7, n]]]).u64.assert_eq(16)
    let t = (1.u32, [4.u32, 5, 6])
    row(t.1).u64.assert_eq(10)
    inner(a).u64.assert_eq(37)
}
`)
	cSrc, err := EmitC(prog, EmitOptions{PortableC: true})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	cFile := filepath.Join(dir, "arrays.c")
	if err := os.WriteFile(cFile, []byte(cSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, cc := range []string{"clang", "gcc"} {
		t.Run(cc, func(t *testing.T) {
			path, err := exec.LookPath(cc)
			if err != nil {
				t.Skip(cc + " not on PATH")
			}
			bin := filepath.Join(dir, cc)
			args := []string{"-std=gnu11", "-Wall", "-Werror", "-Wno-unused-function", "-g", "-fsanitize=address,undefined", "-fno-sanitize-recover=all", cFile, "-lm", "-o", bin}
			if out, err := exec.Command(path, args...).CombinedOutput(); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			runBinary(t, bin)
		})
	}
}

func TestCalleeAndBinaryEvalOrder(t *testing.T) {
	prog := parseAndCheckSource(t, "order.slc", `package main
struct C { n u32 }
fn id(x u32) u32 = x
@inline(never)
fn pick(mut c C) fn(u32) u32 {
    c.n += 1
    &id
}
@inline(never)
fn next(mut c C) u32 {
    c.n += 1
    c.n
}
fn main() {
    var c = C{n: 10}
    pick(mut c)(c.n).u64.assert_eq(11)
    c.n = 0
    (next(mut c) * 10 + next(mut c)).u64.assert_eq(12)
}
`)
	cSrc, err := EmitC(prog, EmitOptions{PortableC: true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(cSrc, "__auto_type __op_") {
		t.Fatalf("expected temporary bindings for callee/binary eval order in C:\n%s", cSrc)
	}
	dir := t.TempDir()
	cFile := filepath.Join(dir, "order.c")
	if err := os.WriteFile(cFile, []byte(cSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, cc := range []string{"clang", "gcc"} {
		t.Run(cc, func(t *testing.T) {
			path, err := exec.LookPath(cc)
			if err != nil {
				t.Skip(cc + " not on PATH")
			}
			bin := filepath.Join(dir, cc)
			args := []string{"-std=gnu11", "-O2", "-Wall", "-Werror", "-Wno-unused-function", cFile, "-lm", "-o", bin}
			if out, err := exec.Command(path, args...).CombinedOutput(); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			runBinary(t, bin)
		})
	}
}
