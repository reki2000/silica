package borrowck

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"silica/internal/ast"
	"silica/internal/hir"
	"silica/internal/parser"
	"silica/internal/span"
)

func checkSource(t *testing.T, name, src string) (*hir.Program, *span.DiagBag, *span.SourceMap) {
	t.Helper()
	sm := span.NewSourceMap()
	fid := sm.AddFile(name, src)
	diags := &span.DiagBag{}
	file := parser.Parse(fid, src, diags)
	if diags.HasErrors() {
		t.Fatalf("unexpected parse error(s) in %s:\n%s", name, span.RenderAll(sm, diags))
	}
	prog := hir.Check(file, diags)
	if diags.HasErrors() {
		t.Fatalf("unexpected HIR error(s) in %s:\n%s", name, span.RenderAll(sm, diags))
	}
	Check(prog, diags)
	return prog, diags, sm
}

func checkFile(t *testing.T, relPath string) (*hir.Program, *span.DiagBag, *span.SourceMap) {
	t.Helper()
	full := filepath.Join("..", "..", relPath)
	data, err := os.ReadFile(full)
	if err != nil {
		t.Fatalf("read %s: %v", full, err)
	}
	return checkSource(t, relPath, string(data))
}

func checkFiles(t *testing.T, relPaths ...string) (*hir.Program, *span.DiagBag, *span.SourceMap) {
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
			t.Fatalf("unexpected parse error(s) in %s:\n%s", relPath, span.RenderAll(sm, diags))
		}
		files = append(files, file)
	}
	prog := hir.CheckFiles(files, diags)
	if diags.HasErrors() {
		t.Fatalf("unexpected HIR error(s) in %v:\n%s", relPaths, span.RenderAll(sm, diags))
	}
	Check(prog, diags)
	return prog, diags, sm
}

func hasDiagCode(diags *span.DiagBag, code string) bool {
	for _, d := range diags.Items {
		if d.Code == code {
			return true
		}
	}
	return false
}

func countDiagCode(diags *span.DiagBag, code string) int {
	n := 0
	for _, d := range diags.Items {
		if d.Code == code {
			n++
		}
	}
	return n
}

func assertOnlyCode(t *testing.T, diags *span.DiagBag, sm *span.SourceMap, code string) {
	t.Helper()
	if !hasDiagCode(diags, code) {
		t.Fatalf("expected diagnostic %s, got:\n%s", code, span.RenderAll(sm, diags))
	}
	for _, d := range diags.Items {
		if d.Code != code {
			t.Errorf("unexpected extra diagnostic %s (wanted only %s):\n%s", d.Code, code, span.RenderAll(sm, diags))
		}
	}
}

func TestExamplesPass(t *testing.T) {
	for _, path := range []string{
		"examples/sm83/sm83.slc",
		"examples/interp/threaded.slc",
	} {
		t.Run(path, func(t *testing.T) {
			_, diags, sm := checkFile(t, path)
			if diags.HasErrors() {
				t.Fatalf("expected 0 errors for %s, got:\n%s", path, span.RenderAll(sm, diags))
			}
		})
	}

	t.Run("examples/mini_psp", func(t *testing.T) {
		_, diags, sm := checkFiles(t,
			"examples/mini_psp/cpu.slc",
			"examples/mini_psp/vfpu.slc",
		)
		if diags.HasErrors() {
			t.Fatalf("expected 0 errors for mini_psp, got:\n%s", span.RenderAll(sm, diags))
		}
	})

	t.Run("examples/mini_lang", func(t *testing.T) {
		_, diags, sm := checkFiles(t,
			"examples/mini_lang/ast.slc",
			"examples/mini_lang/lexer.slc",
			"examples/mini_lang/main.slc",
		)
		if diags.HasErrors() {
			t.Fatalf("expected 0 errors for mini_lang, got:\n%s", span.RenderAll(sm, diags))
		}
	})
}

func TestUIFixtures(t *testing.T) {
	cases := []struct {
		file string
		code string
	}{
		{"tests/ui/e0301_view_in_struct.slc", "E0301"},
		{"tests/ui/e0302_view_overlap.slc", "E0302"},
		{"tests/ui/e0305_use_after_move.slc", "E0305"},
		{"tests/ui/e0306_become_escape.slc", "E0306"},
		{"tests/ui/e0308_unsafe_required.slc", "E0308"},
	}
	for _, tc := range cases {
		t.Run(tc.file, func(t *testing.T) {
			_, diags, sm := checkFile(t, tc.file)
			assertOnlyCode(t, diags, sm, tc.code)
		})
	}
}

func TestOverlapsHelper(t *testing.T) {
	gb := AccessPath{Root: "gb"}
	gbCpu := AccessPath{Root: "gb", Fields: []string{"cpu"}}
	gbPpu := AccessPath{Root: "gb", Fields: []string{"ppu"}}
	gbPpuVram0 := AccessPath{Root: "gb", Fields: []string{"ppu", "vram", "0"}}
	gbPpuVram1 := AccessPath{Root: "gb", Fields: []string{"ppu", "vram", "1"}}
	gbPpuVramWild := AccessPath{Root: "gb", Fields: []string{"ppu", "vram", "*"}, HasWildcard: true}
	gbPpuVramFlag := AccessPath{Root: "gb", Fields: []string{"ppu", "vram"}, HasWildcard: true}
	other := AccessPath{Root: "other", Fields: []string{"ppu"}}
	empty := AccessPath{}

	cases := []struct {
		name string
		a, b AccessPath
		want bool
	}{
		{"root_and_field", gb, gbPpu, true},
		{"field_and_root", gbPpu, gb, true},
		{"field_and_wildcard_child", gbPpu, gbPpuVramWild, true},
		{"wildcard_flag_and_elem", gbPpuVramFlag, gbPpuVram0, true},
		{"wildcard_seg_and_elem", gbPpuVramWild, gbPpuVram0, true},
		{"distinct_const_indices", gbPpuVram0, gbPpuVram1, false},
		{"disjoint_fields", gbCpu, gbPpu, false},
		{"different_roots", gbPpu, other, false},
		{"empty_path", empty, gb, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Overlaps(tc.a, tc.b); got != tc.want {
				t.Errorf("Overlaps(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
			}
		})
	}
}

func TestSecondClassOptionTupleAndEnum(t *testing.T) {
	t.Run("opt_slice_in_struct", func(t *testing.T) {
		src := `package test
struct Bad { opt []u8 | None }
`
		_, diags, sm := checkSource(t, "bad_opt.slc", src)
		assertOnlyCode(t, diags, sm, "E0301")
	})

	t.Run("tuple_slice_in_struct", func(t *testing.T) {
		src := `package test
struct Bad2 { t (u8, []u8) }
`
		_, diags, sm := checkSource(t, "bad_tuple.slc", src)
		assertOnlyCode(t, diags, sm, "E0301")
	})

	t.Run("array_mut_slice_in_struct", func(t *testing.T) {
		src := `package test
struct Holder { rows [4]mut []u8 }
`
		_, diags, sm := checkSource(t, "bad_arr.slc", src)
		assertOnlyCode(t, diags, sm, "E0301")
	})

	t.Run("slice_in_enum_payload", func(t *testing.T) {
		src := `package test
enum BadEnum {
    Borrowed([]u8)
    Empty
}
`
		_, diags, sm := checkSource(t, "bad_enum.slc", src)
		assertOnlyCode(t, diags, sm, "E0301")
	})

	t.Run("nested_opt_tuple_view_in_struct", func(t *testing.T) {
		src := `package test
struct S { x u8 }
view V of S { mut x }
struct Bad3 { p (u8, V) | None }
`
		_, diags, sm := checkSource(t, "bad_view_nested.slc", src)
		assertOnlyCode(t, diags, sm, "E0301")
	})
}

func TestNestedViewExpandAndPtrViewChecks(t *testing.T) {
	src := `package test

struct Leaf {
    a u8
    b u8
    c u8
}

struct Root {
    leaf Leaf
    extra u8
}

view Inner of Leaf {
    mut a
    b
}

view InnerRO of Leaf {
    a
    b
}

view OuterMut of Root {
    mut leaf as Inner
}

view OuterRO of Root {
    leaf as InnerRO
}

fn take_mut(mut v OuterMut, mut x u8) {}
fn take_mut_in_leaf(mut v OuterMut, x u8) {}
fn take_two_read_views(v1 OuterMut, v2 OuterMut) {}
fn take_two_ro_views(mut v1 OuterRO, mut v2 OuterRO) {}

pub fn ok_disjoint() {
    var r = Root{leaf: Leaf{a: 1, b: 2, c: 3}, extra: 4}
    take_mut(mut r, mut r.extra)
    take_mut(mut r, mut r.leaf.c)
    take_mut_in_leaf(mut r, r.leaf.b)
    take_two_read_views(r, r)
    take_two_ro_views(mut r, mut r)
}
`
	prog, diags, sm := checkSource(t, "nested_ok.slc", src)
	if diags.HasErrors() {
		t.Fatalf("expected 0 errors, got:\n%s", span.RenderAll(sm, diags))
	}

	base := AccessPath{Root: "r"}
	reads, writes := ExpandViewPaths(prog, base, "OuterMut")
	if len(reads) != 1 || reads[0].String() != "r.leaf.b" {
		t.Errorf("OuterMut reads = %v, want [r.leaf.b]", reads)
	}
	if len(writes) != 1 || writes[0].String() != "r.leaf.a" {
		t.Errorf("OuterMut writes = %v, want [r.leaf.a]", writes)
	}

	roReads, roWrites := ExpandViewPaths(prog, base, "OuterRO")
	if len(roWrites) != 0 || len(roReads) != 2 {
		t.Errorf("OuterRO reads=%v writes=%v, want 2 reads and 0 writes", roReads, roWrites)
	}

	// Verify ExpandViewPaths downgrades inner `mut` fields when outer view field is read-only.
	synthProg := &hir.Program{
		Views: map[string]*hir.ViewDef{
			"Inner": {
				Name:  "Inner",
				Order: []string{"a", "b"},
				Fields: map[string]*hir.ViewFieldDef{
					"a": {Mode: hir.ModeMut, Name: "a"},
					"b": {Mode: hir.ModeRead, Name: "b"},
				},
			},
			"OuterDowngraded": {
				Name:  "OuterDowngraded",
				Order: []string{"leaf"},
				Fields: map[string]*hir.ViewFieldDef{
					"leaf": {Mode: hir.ModeRead, Name: "leaf", SubView: "Inner"},
				},
			},
		},
	}
	dgReads, dgWrites := ExpandViewPaths(synthProg, base, "OuterDowngraded")
	if len(dgWrites) != 0 || len(dgReads) != 2 || dgReads[0].String() != "r.leaf.a" || dgReads[1].String() != "r.leaf.b" {
		t.Errorf("OuterDowngraded reads=%v writes=%v, want [r.leaf.a r.leaf.b] and no writes", dgReads, dgWrites)
	}

	badSrc := strings.Replace(src, "take_mut(mut r, mut r.extra)", "take_mut(mut r, mut r.leaf.a)", 1)
	_, badDiags, badSM := checkSource(t, "nested_bad_write.slc", badSrc)
	assertOnlyCode(t, badDiags, badSM, "E0302")

	badSrc2 := strings.Replace(src, "take_mut_in_leaf(mut r, r.leaf.b)", "take_mut(mut r, mut r.leaf.b)", 1)
	_, badDiags2, badSM2 := checkSource(t, "nested_bad_read_write.slc", badSrc2)
	assertOnlyCode(t, badDiags2, badSM2, "E0302")
}

func TestPtrFieldViewDisjointAndConflict(t *testing.T) {
	srcBase := `package test

struct Cpu { a u8 }
struct Ppu { mode u8 }
struct GameBoy {
    cpu Cpu
    ppu Ppu
    ram [4]u8
}

view CpuBus of GameBoy {
    mut ppu
    mut ram
}

impl Cpu {
    fn step_one(mut self, mut bus CpuBus) {}
}

impl Ppu {
    fn tick(mut self, mut bus CpuBus) {}
}

pub fn ok_ptr(gb *mut GameBoy) {
    unsafe {
        gb->cpu.step_one(mut *gb)
    }
}
`
	_, okDiags, okSM := checkSource(t, "ptr_view_ok.slc", srcBase)
	if okDiags.HasErrors() {
		t.Fatalf("expected 0 errors for gb->cpu.step_one(mut *gb), got:\n%s", span.RenderAll(okSM, okDiags))
	}

	srcBad := strings.Replace(srcBase, "gb->cpu.step_one(mut *gb)", "gb->ppu.tick(mut *gb)", 1)
	_, badDiags, badSM := checkSource(t, "ptr_view_bad.slc", srcBad)
	assertOnlyCode(t, badDiags, badSM, "E0302")

	srcUnsafe := `package test
struct Box { x u8 }
pub fn bad(p *mut Box) u8 = p->x
`
	_, uDiags, uSM := checkSource(t, "ptr_field_unsafe.slc", srcUnsafe)
	assertOnlyCode(t, uDiags, uSM, "E0308")
}

func TestReadViewDowngradesWrites(t *testing.T) {
	src := `package test

struct S {
    a u8
    b u8
}

view V of S {
    mut a
    mut b
}

fn read_both(v1 V, v2 V) {}
fn read_and_write(v1 V, mut v2 V) {}

pub fn ok() {
    var s = S{a: 1, b: 2}
    read_both(s, s)
}

pub fn bad() {
    var s = S{a: 1, b: 2}
    read_and_write(s, mut s)
}
`
	_, diags, sm := checkSource(t, "read_view_downgrade.slc", src)
	if countDiagCode(diags, "E0302") != 1 {
		t.Fatalf("expected exactly 1 E0302, got:\n%s", span.RenderAll(sm, diags))
	}
}

func TestListMapAndStringOwnership(t *testing.T) {
	t.Run("list_string_push_then_use", func(t *testing.T) {
		src := `package test

pub fn bad() {
    var xs = List[String].new
    let s = String.from("hello")
    xs.push(s)
    os.println(s)
}
`
		_, diags, sm := checkSource(t, "list_push_use.slc", src)
		assertOnlyCode(t, diags, sm, "E0305")
	})

	t.Run("list_string_explicit_move_then_use", func(t *testing.T) {
		src := `package test

pub fn bad() {
    var xs = List[String].new
    let s = String.from("hello")
    xs.push(move s)
    let n = s.len
    n.u64.print_u64
}
`
		_, diags, sm := checkSource(t, "list_push_move_use.slc", src)
		assertOnlyCode(t, diags, sm, "E0305")
	})

	t.Run("map_set_key_move_then_use", func(t *testing.T) {
		src := `package test

pub fn bad() {
    var m = Map[String, u64].new
    let k = String.from("key")
    m.set(k, 42)
    os.println(k)
}
`
		_, diags, sm := checkSource(t, "map_set_use.slc", src)
		assertOnlyCode(t, diags, sm, "E0305")
	})

	t.Run("map_get_and_push_string_do_not_move", func(t *testing.T) {
		src := `package test

pub fn ok() {
    var m = Map[String, u64].new
    m.set(String.from("x"), 7)
    let name = String.from("x")
    let v = m.get(name) ?? 0
    var out = String.new
    out.push_string(name)
    out.push_u64(v)
    os.println(name)
    os.println(out)
}
`
		_, diags, sm := checkSource(t, "map_get_read.slc", src)
		if diags.HasErrors() {
			t.Fatalf("expected 0 errors, got:\n%s", span.RenderAll(sm, diags))
		}
	})

	t.Run("string_push_string_self_conflict", func(t *testing.T) {
		src := `package test

pub fn bad() {
    var s = String.from("hi")
    s.push_string(s)
}
`
		_, diags, sm := checkSource(t, "str_self_conflict.slc", src)
		assertOnlyCode(t, diags, sm, "E0302")
	})

	t.Run("list_as_slice_nll_conflict", func(t *testing.T) {
		src := `package test

fn use_slice(s []u8) {}

pub fn bad() {
    var xs = List[u8].new
    let sl = xs.as_slice
    xs.push(1)
    use_slice(sl)
}
`
		_, diags, sm := checkSource(t, "list_slice_conflict.slc", src)
		assertOnlyCode(t, diags, sm, "E0302")
	})
}

func TestForInBorrowAndForClause(t *testing.T) {
	t.Run("for_in_list_mutate_conflict", func(t *testing.T) {
		src := `package test

pub fn bad() {
    var xs = List[u8].new
    xs.push(1)
    for x in xs {
        xs.push(x)
    }
}
`
		_, diags, sm := checkSource(t, "for_in_mut.slc", src)
		assertOnlyCode(t, diags, sm, "E0302")
	})

	t.Run("for_in_indexed_list_mutate_conflict", func(t *testing.T) {
		src := `package test

pub fn bad() {
    var xs = List[u8].new
    xs.push(1)
    for i, x in xs {
        xs.clear()
    }
}
`
		_, diags, sm := checkSource(t, "for_in_idx_mut.slc", src)
		assertOnlyCode(t, diags, sm, "E0302")
	})

	t.Run("for_in_list_read_ok", func(t *testing.T) {
		src := `package test

pub fn ok() usize {
    var xs = List[u8].new
    xs.push(1)
    var total usize = 0
    for x in xs {
        total += xs.len + x.usize
    }
    total
}
`
		_, diags, sm := checkSource(t, "for_in_read_ok.slc", src)
		if diags.HasErrors() {
			t.Fatalf("expected 0 errors, got:\n%s", span.RenderAll(sm, diags))
		}
	})

	t.Run("for_clause_move_reentry", func(t *testing.T) {
		src := `package test

fn consume(move x Own[u64]) {}

pub fn bad(n usize, move x Own[u64]) {
    for var i usize = 0; i < n; i += 1 {
        consume(move x)
    }
}
`
		_, diags, sm := checkSource(t, "for_clause_move.slc", src)
		assertOnlyCode(t, diags, sm, "E0305")
	})
}

func TestCascadeChecks(t *testing.T) {
	t.Run("cascade_disjoint_ok_and_conflict", func(t *testing.T) {
		src := `package test

struct Cpu { a u8 }
struct Ppu { mode u8 }
struct GameBoy {
    cpu Cpu
    ppu Ppu
    ram [4]u8
}

view CpuBus of GameBoy {
    mut ppu
    mut ram
}

impl Cpu {
    fn step_one(mut self, mut bus CpuBus) {}
}

impl Ppu {
    fn tick(mut self, mut bus CpuBus) {}
}

pub fn ok() {
    var gb = GameBoy{cpu: Cpu{a: 0}, ppu: Ppu{mode: 0}, ram: [0, 0, 0, 0]}
    gb.cpu ..step_one(mut gb)
}

pub fn bad() {
    var gb = GameBoy{cpu: Cpu{a: 0}, ppu: Ppu{mode: 0}, ram: [0, 0, 0, 0]}
    gb.ppu ..tick(mut gb)
}
`
		_, diags, sm := checkSource(t, "cascade_view.slc", src)
		if countDiagCode(diags, "E0302") != 1 {
			t.Fatalf("expected exactly 1 E0302, got:\n%s", span.RenderAll(sm, diags))
		}
	})

	t.Run("cascade_rvalue_no_double_move", func(t *testing.T) {
		src := `package test

struct Pair {
    s String
    n u64
}

pub fn ok() {
    let s = String.from("abc")
    let p = Pair{s: move s, n: 0}
        ..n = 1
        ..n = 2
    os.println(p.s)
    let built = String.new
        ..push_str("a")
        ..push_str("b")
    os.println(built)
}
`
		_, diags, sm := checkSource(t, "cascade_rvalue.slc", src)
		if diags.HasErrors() {
			t.Fatalf("expected 0 errors for RValue cascade, got:\n%s", span.RenderAll(sm, diags))
		}
	})

	t.Run("cascade_ptr_field_requires_unsafe", func(t *testing.T) {
		src := `package test
struct Gb { ram [4]u8 }
pub fn bad(gb *mut Gb) {
    gb->ram
        ..[0] = 1
        ..[1] = 2
}
`
		_, diags, sm := checkSource(t, "cascade_unsafe.slc", src)
		assertOnlyCode(t, diags, sm, "E0308")
	})
}

func TestIfLetAndTaglessSwitchMoveMerge(t *testing.T) {
	t.Run("narrow_move_merge_bad", func(t *testing.T) {
		src := `package test

fn consume(move x Own[u64]) {}

pub fn bad(opt u32 | None, move x Own[u64]) {
    if opt != none {
        consume(move x)
    }
    consume(move x)
}
`
		_, diags, sm := checkSource(t, "if_narrow_bad.slc", src)
		assertOnlyCode(t, diags, sm, "E0305")
	})

	t.Run("narrow_diverge_ok", func(t *testing.T) {
		src := `package test

fn consume(move x Own[u64]) {}

pub fn ok(opt u32 | None, move x Own[u64]) {
    if opt != none {
        consume(move x)
        return
    }
    consume(move x)
}
`
		_, diags, sm := checkSource(t, "if_narrow_ok.slc", src)
		if diags.HasErrors() {
			t.Fatalf("expected 0 errors, got:\n%s", span.RenderAll(sm, diags))
		}
	})

	t.Run("tagless_switch_move_merge_bad", func(t *testing.T) {
		src := `package test

fn consume(move x Own[u64]) {}

pub fn bad(a bool, b bool, move x Own[u64]) {
    if {
    case a:
        consume(move x)
    case b:
    else:
    }
    consume(move x)
}
`
		_, diags, sm := checkSource(t, "tagless_bad.slc", src)
		assertOnlyCode(t, diags, sm, "E0305")
	})

	t.Run("tagless_switch_no_default_fallthrough_bad", func(t *testing.T) {
		src := `package test

fn consume(move x Own[u64]) {}

pub fn bad(a bool, move x Own[u64]) {
    if {
    case a:
        consume(move x)
    }
    consume(move x)
}
`
		_, diags, sm := checkSource(t, "tagless_fallthrough.slc", src)
		assertOnlyCode(t, diags, sm, "E0305")
	})

	t.Run("tagless_switch_all_arms_move_ok_at_become", func(t *testing.T) {
		src := `package test

fn consume(move x Own[u64]) {}

@interp
fn next() u64 = 0

@interp
pub fn ok(a bool, move x Own[u64]) u64 {
    if {
    case a:
        consume(move x)
    else:
        consume(move x)
    }
    become next()
}
`
		_, diags, sm := checkSource(t, "tagless_all_move.slc", src)
		if diags.HasErrors() {
			t.Fatalf("expected 0 errors, got:\n%s", span.RenderAll(sm, diags))
		}
	})
}

func TestBecomeLiveDropTypesAndUninit(t *testing.T) {
	t.Run("live_string", func(t *testing.T) {
		src := `package test
@interp
fn next() u64 = 0
@interp
pub fn bad() u64 {
    var s = String.from("live")
    become next()
}
`
		_, diags, sm := checkSource(t, "become_live_str.slc", src)
		assertOnlyCode(t, diags, sm, "E0306")
	})

	t.Run("live_list", func(t *testing.T) {
		src := `package test
@interp
fn next() u64 = 0
@interp
pub fn bad() u64 {
    var xs = List[u8].new
    become next()
}
`
		_, diags, sm := checkSource(t, "become_live_list.slc", src)
		assertOnlyCode(t, diags, sm, "E0306")
	})

	t.Run("live_map", func(t *testing.T) {
		src := `package test
@interp
fn next() u64 = 0
@interp
pub fn bad() u64 {
    var m = Map[u64, u64].new
    become next()
}
`
		_, diags, sm := checkSource(t, "become_live_map.slc", src)
		assertOnlyCode(t, diags, sm, "E0306")
	})

	t.Run("uninit_own_no_false_positive", func(t *testing.T) {
		src := `package test
@interp
fn next() u64 = 0
@interp
pub fn ok() u64 {
    var x Own[u64]
    become next()
}
`
		_, diags, sm := checkSource(t, "become_uninit_own.slc", src)
		if diags.HasErrors() {
			t.Fatalf("expected 0 errors for uninitialized Own local before become, got:\n%s", span.RenderAll(sm, diags))
		}
	})

	t.Run("conditionally_assigned_uninit_own", func(t *testing.T) {
		src := `package test
@interp
fn next() u64 = 0
@interp
pub fn bad(cond bool, move src Own[u64]) u64 {
    var x Own[u64]
    if cond {
        x = move src
    }
    become next()
}
`
		_, diags, sm := checkSource(t, "become_cond_own.slc", src)
		assertOnlyCode(t, diags, sm, "E0306")
	})

	t.Run("tainted_local_escape", func(t *testing.T) {
		src := `package test
@interp
fn target(p *const u64) u64 = unsafe { *p }
@interp
pub fn bad() u64 {
    var local u64 = 42
    let r = &local
    become target(r)
}
`
		_, diags, sm := checkSource(t, "become_tainted.slc", src)
		assertOnlyCode(t, diags, sm, "E0306")
	})

	t.Run("fn_ref_safe_at_become", func(t *testing.T) {
		src := `package test
fn helper(x u64) u64 = x + 1
@interp
fn target(p *const u8) u64 = 0
@interp
pub fn ok() u64 {
    let f = &helper
    let g = &helper
    let p = bitcast(*const u8, f)
    let _ = g
    become target(p)
}
`
		_, diags, sm := checkSource(t, "fn_ref_ok.slc", src)
		if diags.HasErrors() {
			t.Fatalf("expected 0 errors for FnRefExpr, got:\n%s", span.RenderAll(sm, diags))
		}
	})

	t.Run("string_as_bytes_nll_and_endian_conflict", func(t *testing.T) {
		src := `package test
fn use_bytes(b []u8) {}
pub fn bad_str() {
    var s = String.from("abcd")
    let b = s.as_bytes
    s.push_byte(65)
    use_bytes(b)
}
pub fn ok_endian() u32 {
    var buf [8]u8 = [0, 0, 0, 0, 0, 0, 0, 0]
    buf.write_u32le(0, 123)
    buf.read_u32le(0)
}
`
		_, diags, sm := checkSource(t, "str_bytes_endian.slc", src)
		assertOnlyCode(t, diags, sm, "E0302")
	})
}

// The code after `x ?? return` still runs, so it must be checked.
func TestCoalesceDivergeKeepsChecking(t *testing.T) {
	for _, stop := range []string{"return", "os.exit(1)"} {
		src := `package test
fn eat(move s String) {}
fn f(x u32 | None) {
    let s = String.from("a")
    let _ = x ?? ` + stop + `
    eat(move s)
    eat(move s)
}
`
		_, diags, sm := checkSource(t, "coalesce_diverge.slc", src)
		assertOnlyCode(t, diags, sm, "E0305")
	}

	src := `package test
fn eat(move s String) {}
fn f() {
    for i in 0..<3 {
        let s = String.from("a")
        let x u32 | None = i.u32
        let _ = x ?? continue
        eat(move s)
        eat(move s)
    }
}
`
	_, diags, sm := checkSource(t, "coalesce_continue.slc", src)
	assertOnlyCode(t, diags, sm, "E0305")
}

func TestGpuSliceBorrowAndUnsafe(t *testing.T) {
	t.Run("move_lease_while_slice_borrowed", func(t *testing.T) {
		src := `package test
import std.gpu
pub fn bad() {
    var cfg = gpu.DeviceConfig.defaults
    var dev = gpu.open(cfg) ?? os.exit(1)
    var ring = gpu.Ring[u32].new(mut dev, 8, 2, "r")
    var lease = ring.alloc(2) ?? os.exit(1)
    let s = lease.slice()
    let _span = ring.commit(move lease)
    s[0] = 42
}
`
		_, diags, sm := checkSource(t, "gpu_lease_move.slc", src)
		assertOnlyCode(t, diags, sm, "E0302")
	})

	t.Run("aliasing_mut_slice_on_lease", func(t *testing.T) {
		src := `package test
import std.gpu
pub fn bad() {
    var cfg = gpu.DeviceConfig.defaults
    var dev = gpu.open(cfg) ?? os.exit(1)
    var ring = gpu.Ring[u32].new(mut dev, 8, 2, "r")
    var lease = ring.alloc(2) ?? os.exit(1)
    let s = lease.slice()
    let s2 = lease.slice()
    s[0] = 1
    s2[0] = 2
}
`
		_, diags, sm := checkSource(t, "gpu_lease_alias.slc", src)
		assertOnlyCode(t, diags, sm, "E0302")
	})

	t.Run("move_mapped_read_while_slice_borrowed", func(t *testing.T) {
		src := `package test
import std.gpu
fn drop_guard(move g gpu.MappedRead[u32]) {}
pub fn bad() {
    var cfg = gpu.DeviceConfig.defaults
    var dev = gpu.open(cfg) ?? os.exit(1)
    var buf = gpu.Buffer[u32].storage_rw(mut dev, 4, "b")
    var rb = gpu.ReadbackRing[u32].new(mut dev, 4, 2, "rb")
    var enc = dev.encoder()
    let ticket = enc.copy_to_readback(buf, 0, 4, mut rb)
    let _sub = dev.submit(move enc)
    let poll = rb.wait(mut dev, ticket)
    let guard = poll.take()
    if guard != none {
        let px = guard.slice
        drop_guard(move guard)
        let _x = px[0]
    }
}
`
		_, diags, sm := checkSource(t, "gpu_mapped_move.slc", src)
		assertOnlyCode(t, diags, sm, "E0302")
	})

	t.Run("use_lease_after_commit", func(t *testing.T) {
		src := `package test
import std.gpu
pub fn bad() {
    var cfg = gpu.DeviceConfig.defaults
    var dev = gpu.open(cfg) ?? os.exit(1)
    var ring = gpu.Ring[u32].new(mut dev, 8, 2, "r")
    var lease = ring.alloc(2) ?? os.exit(1)
    let _span = ring.commit(move lease)
    let _s = lease.slice()
}
`
		_, diags, sm := checkSource(t, "gpu_lease_after_commit.slc", src)
		assertOnlyCode(t, diags, sm, "E0305")
	})

	t.Run("slice_field_in_struct", func(t *testing.T) {
		src := `package test
pub struct Holder {
    data []u32
}
`
		_, diags, sm := checkSource(t, "gpu_slice_struct.slc", src)
		assertOnlyCode(t, diags, sm, "E0301")
	})

	t.Run("slice_from_raw_requires_unsafe", func(t *testing.T) {
		src := `package test
pub fn bad(p *const u32) []u32 = slice_from_raw(p, 4)
`
		_, diags, sm := checkSource(t, "gpu_slice_from_raw.slc", src)
		assertOnlyCode(t, diags, sm, "E0308")
	})

	t.Run("mapped_lease_slice_aliasing_conflict", func(t *testing.T) {
		src := `package test
import std.gpu
pub fn bad(raw *mut u8) {
    var ring = gpu.MappedRing[u32].from_raw(raw, 8, 2)
    var lease = ring.alloc(2) ?? os.exit(1)
    let s1 = lease.slice()
    let s2 = lease.slice()
    s1[0] = 1
    s2[0] = 2
}
`
		_, diags, sm := checkSource(t, "gpu_mapped_lease_alias.slc", src)
		assertOnlyCode(t, diags, sm, "E0302")
	})
}

func TestOsSafeAndReadBorrows(t *testing.T) {
	src := `package test

pub fn ok() {
    let path = String.from("/tmp/x.txt")
    let data = String.from("hello")
    assert_true(os.write_file(path, data))
    os.println(path)
    os.println(data)
    var args = List[String].new
    args.push(String.from("echo"))
    let rc = os.exec_args(args)
    rc.u64.print_u64
    let n = args.len
    n.u64.print_u64
}
`
	_, diags, sm := checkSource(t, "os_safe.slc", src)
	if diags.HasErrors() {
		t.Fatalf("expected 0 errors for safe os.* operations, got:\n%s", span.RenderAll(sm, diags))
	}
}

func TestUnsafeRequiredExternAsmAndPtrIndex(t *testing.T) {
	srcExtern := `package test
extern "C" {
    fn danger(x u64) u64
}
pub fn foo() u64 = danger(1)
`
	_, diags, sm := checkSource(t, "extern_unsafe.slc", srcExtern)
	assertOnlyCode(t, diags, sm, "E0308")

	srcAsm := `package test
pub fn foo() {
    asm("nop")
}
`
	_, asmDiags, asmSM := checkSource(t, "asm_unsafe.slc", srcAsm)
	assertOnlyCode(t, asmDiags, asmSM, "E0308")

	srcPtrIdx := `package test
pub fn foo(p *const u8) u8 = p[0]
`
	_, idxDiags, idxSM := checkSource(t, "ptr_idx_unsafe.slc", srcPtrIdx)
	assertOnlyCode(t, idxDiags, idxSM, "E0308")
}

func TestBranchMoveMergeAndLoopEdgeCases(t *testing.T) {
	srcBad := `package test
fn consume(move x Own[u64]) {}
pub fn test(cond bool, move x Own[u64]) {
    if cond {
        consume(move x)
    }
    consume(move x)
}
`
	_, diags, sm := checkSource(t, "branch_move_bad.slc", srcBad)
	assertOnlyCode(t, diags, sm, "E0305")

	srcOk := `package test
fn consume(move x Own[u64]) {}
pub fn test(cond bool, move x Own[u64]) {
    if cond {
        consume(move x)
        return
    }
    consume(move x)
}
`
	_, okDiags, okSM := checkSource(t, "branch_move_diverge_ok.slc", srcOk)
	if okDiags.HasErrors() {
		t.Fatalf("expected 0 errors when moving branch returns, got:\n%s", span.RenderAll(okSM, okDiags))
	}

	srcReassign := `package test
fn consume(move x Own[u64]) {}
pub fn test(move x Own[u64], move y Own[u64]) {
    var cur = move x
    consume(move cur)
    cur = move y
    consume(move cur)
}
`
	_, rDiags, rSM := checkSource(t, "reassign_move_ok.slc", srcReassign)
	if rDiags.HasErrors() {
		t.Fatalf("expected 0 errors after reassigning moved var, got:\n%s", span.RenderAll(rSM, rDiags))
	}

	srcLoopBad := `package test
fn consume(move x Own[u64]) {}
pub fn test(cond bool, move x Own[u64]) {
    for cond {
        consume(move x)
    }
}
`
	_, lDiags, lSM := checkSource(t, "loop_move_bad.slc", srcLoopBad)
	assertOnlyCode(t, lDiags, lSM, "E0305")

	srcLoopBreakOk := `package test
fn consume(move x Own[u64]) {}
pub fn test(cond bool, move x Own[u64]) {
    for cond {
        consume(move x)
        break
    }
}
`
	_, lbDiags, lbSM := checkSource(t, "loop_break_ok.slc", srcLoopBreakOk)
	if lbDiags.HasErrors() {
		t.Fatalf("expected 0 errors when loop breaks after move, got:\n%s", span.RenderAll(lbSM, lbDiags))
	}

	srcLoopTaint := `package test
@interp
fn target(p *const u64) u64 = unsafe { *p }
@interp
pub fn foo(cond bool, done bool, init_p *const u64) u64 {
    var p *const u64 = init_p
    for cond {
        var local u64 = 7
        if done {
            become target(p)
        }
        p = &local
    }
    0
}
`
	_, ltDiags, ltSM := checkSource(t, "loop_taint.slc", srcLoopTaint)
	assertOnlyCode(t, ltDiags, ltSM, "E0306")
}

func TestLocalBorrowNLLAndCallConflicts(t *testing.T) {
	srcConflict := `package test
struct Ppu { mode u8 }
fn use_ptr(p *const Ppu) {}
pub fn conflict() {
    var ppu = Ppu{mode: 0}
    let r = &ppu
    ppu.mode = 1
    use_ptr(r)
}
`
	_, diags, sm := checkSource(t, "nll_conflict.slc", srcConflict)
	assertOnlyCode(t, diags, sm, "E0302")

	srcAfterLastUse := `package test
struct Ppu { mode u8 }
fn use_ptr(p *const Ppu) {}
pub fn ok_after_last_use() {
    var ppu = Ppu{mode: 0}
    let r = &ppu
    use_ptr(r)
    ppu.mode = 1
}
`
	_, okDiags, okSM := checkSource(t, "nll_ok.slc", srcAfterLastUse)
	if okDiags.HasErrors() {
		t.Fatalf("expected 0 errors after last use of borrow, got:\n%s", span.RenderAll(okSM, okDiags))
	}

	srcSliceConflict := `package test
fn use_slice(s []u8) {}
pub fn slice_conflict() {
    var buf [8]u8 = [0, 1, 2, 3, 4, 5, 6, 7]
    let s = buf[0..<4]
    buf[2] = 9
    use_slice(s)
}
`
	_, slDiags, slSM := checkSource(t, "nll_slice_conflict.slc", srcSliceConflict)
	assertOnlyCode(t, slDiags, slSM, "E0302")

	srcAlias := `package test
fn use_ptr(p *const u64) {}
pub fn test() {
    var x u64 = 1
    let r = &x
    let s = r
    x = 2
    use_ptr(s)
}
`
	_, aDiags, aSM := checkSource(t, "borrow_alias.slc", srcAlias)
	assertOnlyCode(t, aDiags, aSM, "E0302")

	srcCallConflicts := `package test
fn take_ptrs(a *const u64, b *mut u64) {}
fn take_refs(a u64, mut b u64) {}
fn take_two_in_ptrs(a *const u64, b *const u64) {}
pub fn bad_ptrs() {
    var x u64 = 1
    take_ptrs(&x, &mut x)
}
pub fn bad_refs() {
    var x u64 = 1
    take_refs(x, mut x)
}
pub fn ok_ptrs() {
    var x u64 = 1
    take_two_in_ptrs(&x, &x)
}
`
	_, ccDiags, ccSM := checkSource(t, "call_conflicts.slc", srcCallConflicts)
	if countDiagCode(ccDiags, "E0302") != 2 {
		t.Fatalf("expected exactly 2 E0302 diagnostics, got:\n%s", span.RenderAll(ccSM, ccDiags))
	}

	srcDynIdx := `package test
fn swap_elem(a u8, mut b u8) {}
pub fn bad(i usize) {
    var arr [4]u8 = [1, 2, 3, 4]
    swap_elem(arr[0], mut arr[i])
}
pub fn ok() {
    var arr [4]u8 = [1, 2, 3, 4]
    swap_elem(arr[0], mut arr[1])
}
`
	_, dDiags, dSM := checkSource(t, "dyn_idx.slc", srcDynIdx)
	if countDiagCode(dDiags, "E0302") != 1 {
		t.Fatalf("expected exactly 1 E0302 for dynamic index overlap, got:\n%s", span.RenderAll(dSM, dDiags))
	}
}

func TestTupleEnumCtorAndConst(t *testing.T) {
	src := `package test

const TABLE [4]u32 = [1, 2, 3, 4]

enum Msg {
    Text(String)
    Pair(String, String)
    Empty
}

pub fn ok() {
    let a = TABLE[0]
    let b = TABLE[1]
    let t = (String.from("hi"), a + b)
    let (s, n) = t
    os.println(s)
    n.u64.print_u64
    let m = Msg.Text(String.from("ok"))
    if m {
    case Msg.Text(txt): os.println(txt)
    case Msg.Pair(x, y):
        os.println(x)
        os.println(y)
    case Msg.Empty:
    }
}

pub fn bad_enum_move() {
    let s = String.from("hi")
    let m = Msg.Text(move s)
    os.println(s)
    if m {
    case Msg.Text(txt): os.println(txt)
    case Msg.Pair(x, y):
    case Msg.Empty:
    }
}
`
	_, diags, sm := checkSource(t, "tuple_enum_const.slc", src)
	assertOnlyCode(t, diags, sm, "E0305")
}

func TestUnionBorrowck(t *testing.T) {
	t.Run("move_narrowed_owned_twice_bad", func(t *testing.T) {
		src := `package test
fn take_s(move s String) {}
pub fn bad(x String | None) {
    if x is String {
        take_s(move x)
        take_s(move x)
    }
}
`
		_, diags, sm := checkSource(t, "union_double_move.slc", src)
		assertOnlyCode(t, diags, sm, "E0305")
	})

	t.Run("copy_member_from_noncopy_union_ok", func(t *testing.T) {
		src := `package test
pub fn ok(x u32 | String) u32 {
    if x is u32 {
        let a u32 = x
        let b u32 = x
        return a + b
    }
    0
}
`
		_, diags, sm := checkSource(t, "union_copy_ok.slc", src)
		if diags.HasErrors() {
			t.Fatalf("expected 0 errors, got:\n%s", span.RenderAll(sm, diags))
		}
	})

	t.Run("second_class_union_in_struct_bad", func(t *testing.T) {
		src := `package test
struct Bad {
    s []u8 | None
}
pub fn main() {}
`
		_, diags, sm := checkSource(t, "union_second_class.slc", src)
		assertOnlyCode(t, diags, sm, "E0301")
	})

	t.Run("move_narrowed_while_slice_borrowed_bad", func(t *testing.T) {
		src := `package test
fn consume_list(move l List[u32]) {}
pub fn bad() {
    var x List[u32] | None = List[u32].new
    if x != none {
        let s = x.as_slice
        consume_list(move x)
        let _ = s[0]
    }
}
`
		_, diags, sm := checkSource(t, "union_move_while_borrowed.slc", src)
		assertOnlyCode(t, diags, sm, "E0302")
	})

	t.Run("become_local_slice_in_union_bad", func(t *testing.T) {
		src := `package test
@interp
fn next(s []u8 | None) {}
@interp
pub fn bad() {
    var buf [4]u8
    become next(buf[0..<2])
}
`
		_, diags, sm := checkSource(t, "union_become_escape.slc", src)
		assertOnlyCode(t, diags, sm, "E0306")
	})
}

func TestScalarArgumentFromMutReceiver(t *testing.T) {
	const decls = `package args

struct Big { v [32]u32 }

struct Cpu {
    pc u32
    big Big
    sub [4]u32
}

impl Cpu {
    fn add(mut self, n u32) { self.pc += n }
    fn load(mut self, b Big) { self.pc = b.v[0] }
    fn swap(mut self, mut n u32) { n += self.pc }
    fn read(self, i u32) u32 = self.sub[i]
}

fn both(mut c Cpu, n u32) { c.pc += n }
`
	for _, tc := range []struct {
		name, body string
		ok         bool
	}{
		{"field", "c.add(c.pc)", true},
		{"index", "c.add(c.sub[c.pc & 3])", true},
		{"method", "c.add(c.read(1))", true},
		{"large struct", "c.load(c.big)", false},
		{"mut argument", "c.swap(mut c.pc)", false},
		{"mut parameter of a function", "both(mut c, c.pc)", false},
	} {
		_, diags, sm := checkSource(t, "args.slc", decls+"\nfn run(mut c Cpu) { "+tc.body+" }\n")
		if tc.ok && diags.HasErrors() {
			t.Errorf("%s: unexpected errors:\n%s", tc.name, span.RenderAll(sm, diags))
		}
		if !tc.ok && !hasDiagCode(diags, "E0302") {
			t.Errorf("%s: expected E0302, got:\n%s", tc.name, span.RenderAll(sm, diags))
		}
	}
}
