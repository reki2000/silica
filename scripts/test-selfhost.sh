#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "$0")/.." && pwd)"
SLC="${1:-$ROOT_DIR/bin/slc1}"
CC_PORTABLE="${CC_PORTABLE:-}"

if [[ ! -x "$SLC" ]]; then
    echo "error: compiler binary not found or not executable: $SLC" >&2
    echo "hint: run 'make bootstrap' first" >&2
    exit 1
fi

if [[ -z "$CC_PORTABLE" ]]; then
    if command -v gcc >/dev/null 2>&1; then
        CC_PORTABLE="gcc"
    elif command -v clang >/dev/null 2>&1; then
        CC_PORTABLE="clang"
    fi
fi

TMPDIR="$(mktemp -d)"
trap 'rm -rf "$TMPDIR"' EXIT

PASS=0
FAIL=0

pass() {
    PASS=$((PASS + 1))
}

fail() {
    echo "FAIL: $*" >&2
    FAIL=$((FAIL + 1))
}

normalize_ws() {
    tr '\n\r\t' '   ' | awk '{$1=$1; print}'
}

run_slc_stdout() {
    local errfile="$TMPDIR/stderr.txt"
    local out
    if ! out="$("$SLC" "$@" 2>"$errfile")"; then
        echo "command failed: $SLC $*" >&2
        cat "$errfile" >&2
        return 1
    fi
    printf '%s' "$out" | normalize_ws
}

echo "==> Running self-hosted test suite with $SLC"

# 1. Built-in Wave 1-4 self-test
echo "[1/13] --self-test"
if out="$("$SLC" --self-test 2>&1)"; then
    for wave in 1 2 3 4; do
        if grep -q "SLC1_WAVE${wave}_SELF_TEST_OK" <<<"$out"; then
            pass
        else
            fail "--self-test missing SLC1_WAVE${wave}_SELF_TEST_OK"
        fi
    done
else
    fail "--self-test exited non-zero: $out"
fi

# 2. Syntax tests (tests/syntax/ok.txt and tests/syntax/err.txt)
echo "[2/13] syntax (ok.txt / err.txt)"
# Writes each `=== name` section of a file to `NNN_name.slc` in a directory.
split_cases() {
    local file="$1"
    local case_dir="$2"
    mkdir -p "$case_dir"

    awk -v dir="$case_dir" '
        /^=== / {
            if (out != "") close(out)
            name = substr($0, 5)
            gsub(/[^A-Za-z0-9_.-]/, "_", name)
            idx++
            out = sprintf("%s/%03d_%s.slc", dir, idx, name)
            next
        }
        out != "" { print > out }
    ' "$file"
}

run_syntax_file() {
    local file="$1"
    local want_err="$2"
    local case_dir="$TMPDIR/syntax_${want_err}"
    split_cases "$file" "$case_dir"

    local f base out rejected
    for f in "$case_dir"/*.slc; do
        base="$(basename "$f" .slc)"
        out="$("$SLC" parse "$f" 2>&1 || true)"
        if grep -q '\[E0101\]' <<<"$out"; then
            rejected=1
        else
            rejected=0
            if ! grep -qE '\[E0199\]|parsed 1 file' <<<"$out"; then
                fail "syntax/$file/$base: unexpected parser output: $out"
                continue
            fi
        fi
        if [[ "$rejected" -ne "$want_err" ]]; then
            fail "syntax/$file/$base: rejected=$rejected want=$want_err"$'\n'"$out"
        else
            pass
        fi
    done
}

run_syntax_file "$ROOT_DIR/tests/syntax/ok.txt" 0
run_syntax_file "$ROOT_DIR/tests/syntax/err.txt" 1

# 3. Run tests (output verification + -O2 / --debug / --portable-c)
echo "[3/13] run tests"
SYNTAX_CORE_OUT="10 11 12 13 14 15 1 2 3 4 2 3 9 2 1 77 4 0 122 2 26 0"
OPTIONAL_OUT="4 none none 10 20 none 2 none 5 none 1 0 3 none 3 none 7 none 4 5 0 0 4 none other 12 2 104 green none 1 3 label 9 1 known"

check_run_output() {
    local src="$1"
    local want="$2"
    local got
    if got="$(run_slc_stdout run "$src")"; then
        if [[ "$got" == "$want" ]]; then
            pass
        else
            fail "run $(basename "$src"): got '$got', want '$want'"
        fi
    else
        fail "run $(basename "$src") failed"
    fi
}

check_run_output "$ROOT_DIR/tests/run/syntax_core.slc" "$SYNTAX_CORE_OUT"
check_run_output "$ROOT_DIR/tests/run/optional.slc" "$OPTIONAL_OUT"
check_run_output "$ROOT_DIR/tests/run/function_pointers.slc" "3 5 42 24 9 12 2 11 4 4 8 6 hello 42 36 11 same"
check_run_output "$ROOT_DIR/tests/run/syntax_full.slc" "21 11 49 5 0 41 10 24 1 7 1231 123 66 7 2 4 6 5"

check_portable_and_modes() {
    local src="$1"
    local name
    name="$(basename "$src" .slc)"
    local opt
    for opt in -O2 --debug; do
        if "$SLC" run "$opt" "$src" >/dev/null 2>"$TMPDIR/err.txt"; then
            pass
        else
            fail "run $opt $name: $(cat "$TMPDIR/err.txt")"
        fi
    done
    local cfile="$TMPDIR/${name}.c"
    local exe="$TMPDIR/${name}_portable"
    if "$SLC" build --emit-c --portable-c "$src" -o "$cfile" >/dev/null 2>"$TMPDIR/err.txt"; then
        pass
        if [[ -n "$CC_PORTABLE" ]]; then
            if "$CC_PORTABLE" -std=gnu11 "$cfile" -lm -pthread -o "$exe" 2>"$TMPDIR/err.txt" && "$exe" >/dev/null 2>"$TMPDIR/err.txt"; then
                pass
            else
                fail "portable-c ($CC_PORTABLE) $name: $(cat "$TMPDIR/err.txt")"
            fi
        fi
    else
        fail "emit-c --portable-c $name: $(cat "$TMPDIR/err.txt")"
    fi
}

for src in arrays.slc array_values.slc borrowing_v06.slc cascade.slc evaluation_order.slc loop_exits.slc copy.slc v06_issues.slc threads.slc thread_scope.slc thread_device.slc unions.slc \
    alu.slc array_expressions.slc bitcast.slc associated_fns.slc bit_helpers.slc bitstruct_literals.slc call_order.slc collect.slc container_growth.slc defer.slc error_unions.slc f_strings.slc features.slc fn_pointer_bitcast.slc \
    generics.slc gpu_buffers.slc gpu_layout.slc gpu_ring.slc impl_builtin_types.slc iterators.slc map_get.slc moves.slc nested_lists.slc or_coalesce.slc os_strings.slc own_option.slc shifts_and_consts.slc simd.slc simd_lanes.slc text.slc unused_containers.slc v08_features.slc \
    arm_guards.slc array_fill.slc bits_and_inline.slc const_args.slc convert_generic.slc for_temporary.slc gpu_compute.slc grammar_edge_cases.slc grammar_revisions.slc implicit_widening.slc closure_self.slc slice_endian.slc call_in_mut_borrow.slc is_values.slc list_methods.slc loop_types.slc map_index.slc map_ops.slc; do
    check_portable_and_modes "$ROOT_DIR/tests/run/$src"
done
check_portable_and_modes "$ROOT_DIR/tests/run/packages/app"

# a program that this script does not name would never run
for src in "$ROOT_DIR"/tests/run/*.slc; do
    if grep -qwF "$(basename "$src" .slc)" "${BASH_SOURCE[0]}"; then
        pass
    else
        fail "tests/run/$(basename "$src") is not listed in this script"
    fi
done

# 4. Copy bounds and length mismatch failures
echo "[4/13] copy error cases"
check_copy_fail() {
    local want="$1"
    local body="$2"
    local f="$TMPDIR/copy_fail.slc"
    cat >"$f" <<EOF
package main

pub fn main() {
    var a: [8]u32
    let n = a[0].usize + 3
    n.u64.assertEq(3)
    $body
}
EOF
    local out rc=0
    out="$("$SLC" run "$f" 2>&1)" || rc=$?
    if [[ "$rc" -ne 0 ]] && grep -q "$want" <<<"$out"; then
        pass
    else
        fail "copy fail ($want): rc=$rc out=$out"
    fi
}

check_copy_fail "copyFrom" $'let b = a.clone\n    a[0..<n].copyFrom(b[0..<4])'
check_copy_fail "bounds check" 'a.copyWithin(0, 6, n)'
check_copy_fail "E0201" $'let b: [4]u32 = [0, 0, 0, 0]\n    a.copyFrom(b)'

# 5. Temporary parts/slices rejection
echo "[5/13] temporary parts rejection"
TEMP_DECLS='package main

struct S {
    name: String
    n: u32
    a: [2]String
}

fn arr() -> [2]String = ["x".toString, "yz".toString]
fn mk() -> S = S{name: "abc".toString, n: 5, a: arr()}
fn plain() -> [3]u32 = [1, 2, 3]
fn tup() -> (String, u32) = ("abc".toString, 4)
fn list() -> List[u32] = List[u32].new

pub fn main() {'

check_temp_reject() {
    local body="$1"
    local f="$TMPDIR/temp.slc"
    printf '%s\n    %s\n}\n' "$TEMP_DECLS" "$body" >"$f"
    local out rc=0
    out="$("$SLC" check "$f" 2>&1)" || rc=$?
    if [[ "$rc" -ne 0 ]] && grep -q "temporary" <<<"$out"; then
        pass
    else
        fail "temporary reject ($body): rc=$rc out=$out"
    fi
}

check_temp_reject 'arr()[1].len.u64.assertEq(2)'
check_temp_reject 'mk().name.len.u64.assertEq(3)'
check_temp_reject 'mk().n.u64.assertEq(5)'
check_temp_reject 'mk().a[1].len.u64.assertEq(2)'
check_temp_reject 'tup().1.u64.assertEq(4)'
check_temp_reject $'let s = plain()[0..<2]\n    s[1].u64.assertEq(2)'
check_temp_reject $'let s = list().asSlice\n    s.len.u64.assertEq(0)'

# 6. Parser progress (no stall on malformed separators)
echo "[6/13] parser progress"
check_parser_progress() {
    local body="$1"
    local f="$TMPDIR/bad_progress.slc"
    printf 'package main\n%s\npub fn main() {}\n' "$body" >"$f"
    local out rc=0
    if command -v timeout >/dev/null 2>&1; then
        out="$(timeout 10 "$SLC" check "$f" 2>&1)" || rc=$?
    else
        out="$("$SLC" check "$f" 2>&1)" || rc=$?
    fi
    if [[ "$rc" -eq 124 ]]; then
        fail "parser stalled on: $body"
    elif [[ "$rc" -ne 0 ]] && grep -q 'error\[' <<<"$out"; then
        pass
    else
        fail "parser progress ($body): rc=$rc out=$out"
    fi
}

check_parser_progress $'extern "C" {\n    fn a(), fn b()\n}'
check_parser_progress $'interface I {\n    fn a(), fn b()\n}'
check_parser_progress $'fn f() {\n    let s = S{; a: 1}\n}'
check_parser_progress $'extern fn a(v: i32) i32\nextern fn b(x: u32, y: u32) u32'
check_parser_progress 'extern "C" fn a(x: u32, y: u32) u32'

# 7. main exit codes and invalid main signatures
echo "[7/13] main exit codes"
check_exit_code() {
    local want="$1"
    local body="$2"
    local f="$TMPDIR/main_exit.slc"
    printf 'package main\n%s\n' "$body" >"$f"
    local out rc=0
    out="$("$SLC" run "$f" 2>&1)" || rc=$?
    if [[ "$rc" -eq "$want" ]]; then
        pass
    else
        fail "main exit ($body): got rc=$rc, want $want"$'\n'"$out"
    fi
}

check_exit_code 3 'fn main() -> i32 { 3 }'
check_exit_code 0 'fn main() -> i32 { 0 }'
check_exit_code 0 'fn main() { let _ = 3 }'
check_exit_code 4 $'fn main() -> i32 {\n    let s = String.from("x")\n    if s.len == 1 { return 4 }\n    0\n}'
check_exit_code 5 'fn main() -> i32 { os.exit(5) }'
# a release build checks the ranges of strings and lists too
check_exit_code 1 $'fn main() {\n    let s = "abc"\n    let t = s[2..<s.len + 1]\n    printU64(t.len.u64)\n}'
check_exit_code 1 $'fn main() {\n    let xs = List[u32].new\n    let t = xs[0..<xs.len + 1]\n    printU64(t.len.u64)\n}'

for bad in 'fn main() -> u32 { 3 }' 'fn main(x: i32) { let _ = x }'; do
    f="$TMPDIR/bad_main.slc"
    printf 'package main\n%s\n' "$bad" >"$f"
    out=""
    rc=0
    out="$("$SLC" check "$f" 2>&1)" || rc=$?
    if [[ "$rc" -ne 0 ]] && grep -q "E0201" <<<"$out"; then
        pass
    else
        fail "bad main ($bad): rc=$rc out=$out"
    fi
done

# 8. Stage 1 expanded features (@export, sizeOf/offsetOf, const/inferred arrays, defer/diverge, fn pointers)
echo "[8/13] Stage 1 expanded features"
cat >"$TMPDIR/export_test.slc" <<'EOF'
package main
@export(c)
pub fn addExported(a: u32, b: u32) -> u32 = a + b
pub fn main() {}
EOF
if "$SLC" build --emit-c "$TMPDIR/export_test.slc" -o "$TMPDIR/export_test.c" >/dev/null 2>"$TMPDIR/err.txt" &&
    grep -q 'SLC_EXPORT uint32_t addExported(' "$TMPDIR/export_test.c"; then
    pass
else
    fail "@export(c) linkage: $(cat "$TMPDIR/err.txt" "$TMPDIR/export_test.c" 2>/dev/null || true)"
fi

# structs go by value to C and from C
cat >"$TMPDIR/by_value.slc" <<'EOF'
package main

@repr(c)
struct Pair {
    x: u8
    y: f64
}

bitstruct Flags: u32 {
    lo: u4
    hi: u28
}

extern "C" {
    fn c_ask(before: u32, big: Pack, pair: Pair, flags: Flags, after: u32) -> u32
}

@repr(c)
struct Pack {
    a: [20]u32
    n: u64
}

@export(C)
pub fn silica_sum(before: u32, big: Pack, pair: Pair, flags: Flags, after: u32) -> u32 {
    before + big.a[0] + big.a[19] + big.n.u32 + pair.x + pair.y.u32 + flags.lo + flags.hi.u32 + after
}

fn made() -> Pack = Pack{a: [5; 20], n: 7}

pub fn main() {
    let flags = Flags{lo: 3, hi: 4}
    let pack = made()
    let pair = Pair{x: 1, y: 2.0}
    let sum = silica_sum(10, pack, pair, flags, 20)
    printU64(sum.u64)
    printU64(unsafe { c_ask(10, pack, pair, flags, 20) }.u64)
    printU64(unsafe { c_ask(10, made(), Pair{x: 1, y: 2.0}, flags, 21) }.u64)
}
EOF
cat >"$TMPDIR/by_value_c.c" <<'EOF'
#include <stdint.h>
typedef struct { uint32_t a[20]; uint64_t n; } Pack;
typedef struct { uint8_t x; double y; } Pair;
uint32_t silica_sum(uint32_t before, Pack big, Pair pair, uint32_t flags, uint32_t after);
uint32_t c_ask(uint32_t before, Pack big, Pair pair, uint32_t flags, uint32_t after) {
    if (big.a[19] != 5 || big.n != 7 || pair.y != 2.0) return 0;
    big.a[0] = 6;
    return silica_sum(before, big, pair, flags, after);
}
EOF
if "$SLC" build --emit-c --portable-c "$TMPDIR/by_value.slc" -o "$TMPDIR/by_value.c" >/dev/null 2>"$TMPDIR/err.txt" &&
    "${CC:-cc}" -std=gnu11 -w "$TMPDIR/by_value.c" "$TMPDIR/by_value_c.c" -lm -pthread -o "$TMPDIR/by_value" 2>"$TMPDIR/err.txt" &&
    [[ "$("$TMPDIR/by_value" | tr '\n' ' ')" == "57 58 59 " ]]; then
    pass
else
    fail "structs by value: $("$TMPDIR/by_value" 2>&1 || true) $(cat "$TMPDIR/err.txt")"
fi

cat >"$TMPDIR/stage1_expanded.slc" <<'EOF'
package main

const BASE: usize = 2
const DOUBLED: [BASE * 2]u32 = [10, 20, 30, 40]
const INFERRED: [_]u32 = [1, 2, 3, 4, 5]
const MAT: [_][2]u8 = [[1, 2], [3, 4], [5, 6]]
const OPS: [_]fn(u32, u32) -> u32 = [add.asPtr, sub.asPtr, mul.asPtr]

@repr(c)
struct Pair {
    a: u32
    b: u64
}

struct Device {
    base: u32
    read: fn(u32, u32) -> u32
}

fn add(a: u32, b: u32) -> u32 = a + b
fn sub(a: u32, b: u32) -> u32 = a - b
fn mul(a: u32, b: u32) -> u32 = a * b
fn pair(n: u32) -> [2]u32 = [n, n + 1]
fn replace(mut d: Device) -> u32 { d.read = mul.asPtr; d.base }
fn maybe(x: u32) -> u32 | None = if x == 0 { none } else { x * 10 }

fn earlyRet(x: u32, mut log: List[u32]) -> u32 {
    defer log.push(1)
    let v = maybe(x) or return 99
    defer { log.push(2) }
    v + 1
}

pub fn main() {
    DOUBLED.len.u64.assertEq(4)
    INFERRED.len.u64.assertEq(5)
    MAT[2][1].u64.assertEq(6)
    let localInf: [_]u16 = [7, 8, 9]
    localInf[2].u64.assertEq(9)
    sizeOf(Pair).u64.assertEq(16)
    offsetOf(Pair, b).u64.assertEq(8)

    var log = List[u32].new
    earlyRet(0, mut log).u64.assertEq(99)
    log.len.u64.assertEq(1)
    log.clear()
    earlyRet(3, mut log).u64.assertEq(31)
    log.len.u64.assertEq(2)
    log[0].u64.assertEq(2)
    log[1].u64.assertEq(1)

    var sum: u32 = 0
    for i in 0..<5 {
        if i == 1 { let _ = maybe(0) or continue }
        if i == 4 { let _ = maybe(0) or break }
        defer { sum += 100 }
        sum += maybe(i.u32 + 1) or break
    }
    sum.u64.assertEq(380)

    let f: fn(u32, u32) -> u32 = add.asPtr
    f(1, 2).u64.assertEq(3)
    OPS[1](9, 4).u64.assertEq(5)
    var d = Device{base: 10, read: sub.asPtr}
    d.read(d.base, 1).u64.assertEq(9)
    d.read = f
    d.read(replace(mut d), 1).u64.assertEq(11)
    let two = pair.asPtr
    two(5)[1].u64.assertEq(6)
    assertTrue(f == add.asPtr)

    let fnN: u32 = 42
    let fnNeg: i32 = -7
    let fnPi: f64 = 3.14159
    let fnName = String.from("slc")
    assertTrue(f"n={fnN}" == "n=42")
    assertTrue(f"{fnN:04x}" == "002a")
    assertTrue(f"{fnN:X}" == "2A")
    assertTrue(f"{5:04b}" == "0101")
    assertTrue(f"{fnNeg:04}" == "-007")
    assertTrue(f"{fnPi:.2}" == "3.14")
    assertTrue(f"{fnName:>5}" == "  slc")
    assertTrue(f"{{ok}}" == "{ok}")
}
EOF
check_portable_and_modes "$TMPDIR/stage1_expanded.slc"

cat >"$TMPDIR/stage1_unions.slc" <<'EOF'
package main

error enum IoErr { NotFound, Denied }
error enum ParseErr { BadInt }

fn readNum(x: u32) -> u32 | IoErr {
    if x == 0 { return IoErr.NotFound }
    if x == 1 { return IoErr.Denied }
    x * 10
}

fn parseAndDouble(x: u32) -> u32 | IoErr | ParseErr {
    let v = readNum(x)
    if v is Error { return v }
    if v == 20 { return ParseErr.BadInt }
    v * 2
}

fn optChain(x: u32) -> u32 | None {
    let opt: u32 | None = if x == 0 { none } else { x }
    let v = opt or return none
    v + 5
}

pub fn main() {
    let r0 = readNum(0)
    assertTrue(r0 is IoErr)
    assertTrue(r0 is Error)
    assertTrue(r0 is not u32)
    let r2 = readNum(2)
    assertTrue(r2 is u32)
    assertTrue(r2 is not Error)
    let p0 = parseAndDouble(0)
    assertTrue(p0 is IoErr)
    let p2 = parseAndDouble(2)
    assertTrue(p2 is ParseErr)
    let p3 = parseAndDouble(3)
    var got: u32 = 0
    if p3 {
    v: u32 => got = v
    e: Error => got = 999
    }
    got.u64.assertEq(60)
    var errHit: u32 = 0
    if p2 {
    v: u32 => errHit = v
    e: Error => errHit = 77
    }
    errHit.u64.assertEq(77)
    assertTrue(optChain(0) is None)
    assertTrue(optChain(4) is u32)
    let ov = optChain(4) or 0
    ov.u64.assertEq(9)
}
EOF
check_portable_and_modes "$TMPDIR/stage1_unions.slc"

mkdir -p "$TMPDIR/mp/app" "$TMPDIR/mp/units" "$TMPDIR/mp/shapes"
cat >"$TMPDIR/mp/units/units.slc" <<'EOF'
package units
pub const SIDE: usize = 3
const STEP: u32 = 2
pub bitstruct Mode: u8 {
    fast: u1
    level: u7
}
pub fn twice(n: u32) -> u32 = n.scale(STEP)
fn scale(n: u32, by: u32) -> u32 = n * by
EOF
cat >"$TMPDIR/mp/shapes/shapes.slc" <<'EOF'
package shapes
import units
pub enum Color { Red, Green }
pub struct Grid {
    cells: [units.SIDE]u32
    color: Color
}
pub fn grid(scale: u32) -> Grid {
    var g = Grid{cells: [0, 0, 0], color: Color.Green}
    for i in 0..<units.SIDE { g.cells[i] = scale.scale + i.u32 }
    g
}
fn scale(n: u32) -> u32 = units.twice(n) + 1
EOF
cat >"$TMPDIR/mp/shapes/sum.slc" <<'EOF'
package shapes
pub fn sum(g: Grid) -> u32 {
    var n: u32 = 0
    for c in g.cells { n += c }
    n
}
EOF
cat >"$TMPDIR/mp/app/main.slc" <<'EOF'
package main
import shapes
import units
struct Grid { size: u32 }
const LAST: usize = units.SIDE - 1
fn scale(n: u32) -> u32 = n * 100
fn either(green: bool) -> shapes.Color | units.Mode {
    if green { shapes.Color.Green } else { units.Mode{fast: 1, level: 5} }
}
fn describe(green: bool) -> u32 {
    if either(green) {
    shapes.Color => 1
    m: units.Mode => m.level.u32
    }
}
pub fn main() {
    let g = shapes.grid(4)
    g.cells[0].u64.assertEq(9)
    g.cells[LAST].u64.assertEq(11)
    shapes.sum(g).u64.assertEq(30)
    let localG = Grid{size: 7}
    localG.size.u64.assertEq(7)
    scale(3).u64.assertEq(300)
    describe(true).u64.assertEq(1)
    describe(false).u64.assertEq(5)
}
EOF
check_portable_and_modes "$TMPDIR/mp/app"

cat >"$TMPDIR/stage1_generics_closures.slc" <<'EOF'
package main

const PSMCT32: u32 = 0
const PSMT8: u32 = 19

struct Point { x: i32, y: i32 }

struct Box[T] { val: T }
impl[T] Box[T] {
    static fn of(v: T) -> Box[T] = Box{val: v}
    fn get() -> T = self.val
    mut fn set(v: T) { self.val = v }
}

struct Ring[T, N: usize] { items: [N]T }
impl[T, N: usize] Ring[T, N] {
    fn first() -> T = self.items[0]
    fn cap() -> usize = N
}

fn id[T](x: T) -> T = x
fn texel[PSM: u32](x: u32) -> u32 {
    if PSM {
    PSMCT32 => x * 4
    PSMT8 => x
    _ => 0
    }
}
fn applyU32(v: u32, f: fn(u32) -> u32) -> u32 = f(v)
fn run0(f: fn() -> u32) -> u32 = f()
fn mutate(mut p: Point, f: fn(mut Point)) { f(mut p) }

pub fn main() {
    id[u64](5).assertEq(5)
    id(42.u32).u64.assertEq(42)
    texel[PSMCT32](7).u64.assertEq(28)
    texel[PSMT8](7).u64.assertEq(7)

    var b = Box[u32].of(10)
    b.get.u64.assertEq(10)
    b.set(25)
    b.get.u64.assertEq(25)

    let r: Ring[u32, 4] = Ring{items: [11, 22, 33, 44]}
    r.first.u64.assertEq(11)
    r.cap.u64.assertEq(4)

    let dbl: fn(u32) -> u32 = fn(x: u32) => x * 2
    applyU32(7, dbl).u64.assertEq(14)
    applyU32(10, fn(x) => x + 5).u64.assertEq(15)
    run0(fn() => 42).u64.assertEq(42)
    var p = Point{x: 1, y: 2}
    mutate(mut p, fn(mut q) { q.x += 10 })
    p.x.u64.assertEq(11)
}
EOF
check_portable_and_modes "$TMPDIR/stage1_generics_closures.slc"

for ui in \
    e0201_inferred_array_param.slc \
    e0201_fn_pointer_arity.slc \
    e0201_fn_pointer_call.slc \
    e0201_fn_pointer_extern.slc \
    e0201_fn_pointer_mode.slc \
    e0201_fn_pointer_unsafe.slc \
    e0301_view_in_struct.slc \
    e0301_return_local_borrow.slc \
    e0302_copy_overlap.slc \
    e0305_owned_array.slc \
    e0305_temporary_part.slc \
    e0305_temporary_slice.slc \
    e0305_use_after_move.slc \
    e0306_become_escape.slc \
    e0308_unsafe_required.slc \
    e0401_bitpat_width.slc \
    e0409_bitpat_shadow.slc \
    e0410_bitpat_nonexhaustive.slc \
    e0412_ignored_error.slc \
    e0412_no_effect.slc; do
    want_code="$(head -n 1 "$ROOT_DIR/tests/ui/$ui" | awk '{print $3}')"
    if [[ -z "$want_code" ]]; then want_code="E0201"; fi
    out=""
    rc=0
    out="$("$SLC" check "$ROOT_DIR/tests/ui/$ui" 2>&1)" || rc=$?
    if [[ "$rc" -ne 0 ]] && grep -q "\[$want_code\]" <<<"$out"; then
        pass
    else
        fail "ui/$ui (want $want_code): rc=$rc out=$out"
    fi
done

# 9. CLI tools: --version, fmt, bindgen (--c / --dart / --wgsl)
echo "[9/13] CLI tools (--version, fmt, bindgen)"
# a compiler that is started by its name finds the standard library beside it
SLC_ABS="$(cd "$(dirname "$SLC")" && pwd)/$(basename "$SLC")"
if out="$(cd "$TMPDIR" && PATH="$(dirname "$SLC_ABS"):$PATH" "$(basename "$SLC_ABS")" check "$ROOT_DIR/tests/run/gpu_ring.slc" 2>&1)"; then
    pass
else
    fail "slc from PATH: $out"
fi
if vout="$("$SLC" --version 2>&1)" && grep -q '^slc ' <<<"$vout"; then
    pass
else
    fail "--version: $vout"
fi

cat >"$TMPDIR/messy.slc" <<'EOF'
package main
fn add(a: u32,b: u32) -> u32{
let x=a+b
x
}
pub fn main(){}
EOF
if "$SLC" fmt "$TMPDIR/messy.slc" 2>"$TMPDIR/err.txt" && grep -q '    let x = a + b' "$TMPDIR/messy.slc"; then
    pass
else
    fail "fmt: $(cat "$TMPDIR/err.txt" "$TMPDIR/messy.slc")"
fi

# Spaces around types, struct literals, blocks and unary operators. The file is in canonical form.
cat >"$TMPDIR/canon.slc" <<'EOF'
package main

bitstruct Flags: u8 { z: u1, _: u7 }
enum Color { Red, Green }
struct P { a: [2][3]u8, b: []u32 }

fn pair(xs: []u8, t: (u32, u32), p: Ptr[u8]) -> (u32, []u8) {
    let ys: [2](u32 | None) = [1, none]
    let c = if xs[0] == 1 { .Red } else { .Green }
    if c == .Red && t.0 > 0 ||
        t.1 == 0 { return (0, xs) }
    unsafe { p[0] }
    let bits(op: 6, _: 26) = t.0
    let q = P{a: [[1, 2, 3], [4, 5, 6]], b: List[[4]u32].new[0]}
    if xs[1] is u8 {}
    if xs[2] {
        0 => {
            let a = 1    // neighbouring
            let long = 2 // comments align
        }
        // the second arm
        1 | 2 => q.a[0][0] += 1
        _ => {}
    }
    call(Q{
        a: -1,
        b: Q{},
    })
    (1, xs)
}
EOF
cp "$TMPDIR/canon.slc" "$TMPDIR/canon_out.slc"
if "$SLC" fmt "$TMPDIR/canon_out.slc" 2>"$TMPDIR/err.txt" && diff "$TMPDIR/canon.slc" "$TMPDIR/canon_out.slc" >>"$TMPDIR/err.txt"; then
    pass
else
    fail "fmt changes a canonical file: $(cat "$TMPDIR/err.txt")"
fi

# fmt adds each `:` that is missing between a name and its type, and changes nothing if another error is there
cat >"$TMPDIR/colon_old.slc" <<'EOF'
package main

const N u32 = 4
bitstruct Flags : u8 { z u1, _ u7 = 0 }
struct Ring[T, K usize] { items [K]T; at(x u32, y u32) }

fn f[T](mut xs []T, p Ptr[u8], g fn(u32) -> u32) -> (w u32, h u32) {
    let ys [2](u32 | None) = [1, none]
    let bits(op 6, _ 26) = N
    let s = f"{call(fn(x: u32) => x + 1)}"
    if ys[0] { v u32 => g(v), none => 0 }
    if ys[1] is v u32 && v > 1 {}
    if op { bits(00, a u4) => a, _ => 0 }
    (1, 2)
}
EOF
cat >"$TMPDIR/colon_new.slc" <<'EOF'
package main

const N: u32 = 4
bitstruct Flags: u8 { z: u1, _: u7 = 0 }
struct Ring[T, K: usize] { items: [K]T; at: (x: u32, y: u32) }

fn f[T](mut xs: []T, p: Ptr[u8], g: fn(u32) -> u32) -> (w: u32, h: u32) {
    let ys: [2](u32 | None) = [1, none]
    let bits(op: 6, _: 26) = N
    let s = f"{call(fn(x: u32) => x + 1)}"
    if ys[0] { v: u32 => g(v), none => 0 }
    if ys[1] is v: u32 && v > 1 {}
    if op { bits(00, a: u4) => a, _ => 0 }
    (1, 2)
}
EOF
cp "$TMPDIR/colon_old.slc" "$TMPDIR/colon.slc"
if "$SLC" fmt "$TMPDIR/colon.slc" 2>"$TMPDIR/err.txt" && diff "$TMPDIR/colon_new.slc" "$TMPDIR/colon.slc" >>"$TMPDIR/err.txt"; then
    pass
else
    fail "fmt does not add each colon: $(cat "$TMPDIR/err.txt")"
fi
{ cat "$TMPDIR/colon_old.slc"; echo 'fn bad( {}'; } >"$TMPDIR/colon.slc"
cp "$TMPDIR/colon.slc" "$TMPDIR/colon_bad.slc"
if "$SLC" fmt "$TMPDIR/colon.slc" 2>/dev/null || ! diff "$TMPDIR/colon_bad.slc" "$TMPDIR/colon.slc" >/dev/null; then
    fail "fmt changes a file with a syntax error"
else
    pass
fi

# `@inline` reaches the C code, for generic functions too
cat >"$TMPDIR/inline.slc" <<'EOF'
package main

@inline(always)
fn first[T](x: T) -> T = x
@inline(never)
fn second(x: u32) -> u32 = x
@inline
fn third(x: u32) -> u32 = x
pub fn main() { printU64((first(1.u32) + second(2) + third(3)).u64) }
EOF
"$SLC" build --emit-c "$TMPDIR/inline.slc" -o "$TMPDIR/inline.c" 2>"$TMPDIR/err.txt" || true
if grep -q '^static SLC_UNUSED SLC_ALWAYS_INLINE uint32_t slc_fn_first__u32(.*{' "$TMPDIR/inline.c" &&
    grep -q '^static SLC_UNUSED SLC_NOINLINE uint32_t slc_fn_second(.*{' "$TMPDIR/inline.c" &&
    grep -q '^static SLC_UNUSED inline uint32_t slc_fn_third(.*{' "$TMPDIR/inline.c"; then
    pass
else
    fail "inline: $(cat "$TMPDIR/err.txt"; grep 'slc_fn_\(first\|second\|third\)' "$TMPDIR/inline.c")"
fi

# conversions of literals that the place makes needless
cat >"$TMPDIR/needless.slc" <<'EOF'
package main

pub fn main() {
    let x: u32 = 5
    let n = 1.u32 << 2
    printU64((x & (1.u32 << n) | (sizeOf(u32).u32 - 1)).u64)
}
EOF
"$SLC" check "$TMPDIR/needless.slc" >/dev/null 2>"$TMPDIR/err.txt" || true
if [ "$(grep -c '^warning\[W0202\]' "$TMPDIR/err.txt")" = 2 ] && ! grep -q '^error' "$TMPDIR/err.txt"; then
    pass
else
    fail "needless conversions: $(cat "$TMPDIR/err.txt")"
fi

# large copies: not one that the compiler leaves out, nor one with `.clone`
cat >"$TMPDIR/copies.slc" <<'EOF'
package main

struct Big { v: [40]u32 }

struct Holder { b: Big; n: u32 }

fn keep(h: Holder) -> u32 {
    let b = h.b // nothing changes `h`
    b.v[0]
}

pub fn main() {
    var h = Holder{b: Big{v: [1; 40]}, n: 0}
    let old = h.b // warning: `h.b` changes before the last use
    h.b.v[0] = 2
    var next = old // warning
    next = h.b.clone
    let now = h.b
    h.n = keep(h)
    printU64((old.v[0] + next.v[0] + now.v[0]).u64)
}
EOF
"$SLC" check "$TMPDIR/copies.slc" >/dev/null 2>"$TMPDIR/err.txt" || true
if [ "$(grep -A1 '^warning\[W0204\]' "$TMPDIR/err.txt" | grep -o '[0-9]*:[0-9]*$' | sort | tr '\n' ' ')" = "14:15 16:16 " ] && ! grep -q '^error' "$TMPDIR/err.txt"; then
    pass
else
    fail "large copies: $(cat "$TMPDIR/err.txt")"
fi

# a cascade whose value nothing takes neither copies nor moves its target
cat >"$TMPDIR/cascades.slc" <<'EOF'
package main

struct Big { v: [40]u32; x: u32 }

struct Named { name: String; x: u32 }

fn set(c: bool) {
    var b = Big{v: [0; 40], x: 0}
    var n = Named{name: String.new, x: 0}
    if c { b ..x = 1 } else { b ..x = 2 }
    if n.x {
        0 => n ..x = 1
        _ => {}
    }
    unsafe { n ..x = 2 }
    for _ in 0..<2 { if c { n ..x = 3 } }
    defer { if c { n ..x = 4 } }
    { b ..x = n.x }
    if c { n ..x = 5 }
}

pub fn main() {
    var b = Big{v: [0; 40], x: 0}
    let taken = if true { b ..x = 1 } else { Big{v: [0; 40], x: 2} } // warning
    b.x = 3
    set(taken.x == 1)
}
EOF
"$SLC" check "$TMPDIR/cascades.slc" >/dev/null 2>"$TMPDIR/err.txt" || true
if [ "$(grep -c '^warning\[W0204\]' "$TMPDIR/err.txt")" = 1 ] && ! grep -q '^error' "$TMPDIR/err.txt"; then
    pass
else
    fail "cascades as statements: $(cat "$TMPDIR/err.txt")"
fi

# the sources of the repository are in canonical form
mkdir -p "$TMPDIR/formatted"
cp -R self stdlib examples tests/run "$TMPDIR/formatted/"
find "$TMPDIR/formatted" -name '*.slc' | while read -r f; do "$SLC" fmt "$f" >/dev/null; done
out="$(for d in self stdlib examples; do diff -rq "$d" "$TMPDIR/formatted/$d" || true; done; diff -rq tests/run "$TMPDIR/formatted/run" || true)"
if [ -z "$out" ]; then pass; else fail "run slc fmt on these files: $out"; fi

cat >"$TMPDIR/read_line.slc" <<'EOF'
package main
fn main() {
    for { let line = os.readLine() or break
        os.println(f"[{line}]") }
    assertTrue(os.readLine() is None)
}
EOF
if "$SLC" build "$TMPDIR/read_line.slc" -o "$TMPDIR/read_line" 2>"$TMPDIR/err.txt" &&
    got="$(printf 'one\r\n\n%0300d\nlast' 7 | "$TMPDIR/read_line")" && [[ "$got" == "$(printf '[one]\n[]\n[%0300d]\n[last]' 7)" ]]; then
    pass
else
    fail "os.readLine: $(cat "$TMPDIR/err.txt") got '${got:-}'"
fi

cat >"$TMPDIR/read_bytes.slc" <<'EOF'
package main
fn main() {
    let first = os.readLine() or "".toString
    os.print(f"{first}|")
    os.flush()
    for { let part = os.readBytes(5) or break
        os.print(f"[{part}]") }
}
EOF
if "$SLC" build "$TMPDIR/read_bytes.slc" -o "$TMPDIR/read_bytes" 2>"$TMPDIR/err.txt" &&
    got="$(printf 'head\nab\ncdefg' | "$TMPDIR/read_bytes")" && [[ "$got" == "$(printf 'head|[ab\ncd][efg]')" ]]; then
    pass
else
    fail "os.readBytes: $(cat "$TMPDIR/err.txt") got '${got:-}'"
fi

# an error in an f-string has its place in the file
printf 'package a\nfn f(a: u32) {\n    os.println(f"{a} {zz}")\n}\n' >"$TMPDIR/fstring_error.slc"
out="$("$SLC" check "$TMPDIR/fstring_error.slc" 2>&1)" || true
if [[ "$out" == *"fstring_error.slc:3:23"* ]]; then pass; else fail "place of an error in an f-string: $out"; fi

# the language server: one session with a file that has an error, and then has none
lsp_message() { printf 'Content-Length: %d\r\n\r\n%s' "${#1}" "$1"; }
lsp_at() { lsp_message '{"jsonrpc":"2.0","id":'"$1"',"method":"textDocument/'"$2"'","params":{"textDocument":{"uri":"file:///no/a%20b.slc"},"position":{"line":'"$3"',"character":'"$4"'}}}'; }
lsp_source='package a\n\n/// Adds.\nfn add(a: u32, b: u32) -> u32 = a + b\n\nfn main() {\n    let p = add(1, 2)\n    os.println(f\"{p}\")\n'
out="$({
    lsp_message '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}'
    lsp_message '{"jsonrpc":"2.0","method":"textDocument/didOpen","params":{"textDocument":{"uri":"file:///no/a%20b.slc","text":"'"$lsp_source"'    let s = zz\n}\n"}}}'
    lsp_message '{"jsonrpc":"2.0","method":"textDocument/didChange","params":{"textDocument":{"uri":"file:///no/a%20b.slc"},"contentChanges":[{"text":"'"$lsp_source"'    \"\".toString.\n}\n"}]}}'
    lsp_at 2 hover 6 13
    lsp_at 3 definition 7 18
    lsp_at 4 completion 8 16
    lsp_at 5 documentSymbol 0 0
    lsp_message '{"jsonrpc":"2.0","method":"textDocument/didChange","params":{"textDocument":{"uri":"file:///no/a%20b.slc"},"contentChanges":[{"text":"'"$lsp_source"'}\n"}]}}'
    lsp_message '{"jsonrpc":"2.0","id":6,"method":"shutdown"}'
    lsp_message '{"jsonrpc":"2.0","method":"exit"}'
} | "$SLC" lsp)" && code=0 || code=$?
if [ "$code" = 0 ]; then pass; else fail "slc lsp: exit code $code"; fi
for want in '"hoverProvider":true' \
    '"start":{"line":8,"character":12},"end":{"line":8,"character":14}},"severity":1,"source":"slc","code":"E0201"' \
    '"id":2,"result":{"contents":{"kind":"markdown","value":"```silica\nfn add(a: u32, b: u32) -> u32\n```\n\nAdds."}' \
    '"id":3,"result":{"uri":"file:///no/a%20b.slc","range":{"start":{"line":6,"character":8}' \
    '{"label":"pushStr","kind":2}' \
    '"id":5,"result":[{"name":"add","kind":12' \
    '"uri":"file:///no/a%20b.slc","diagnostics":[]' \
    '"id":6,"result":null'; do
    if grep -qF -- "$want" <<<"$out"; then pass; else fail "slc lsp has no $want"; fi
done

# an error in a generic function of another file also names the call
printf 'package main\nimport std.list\nstruct P { n: u32 }\nfn main() {\n    let l = List[P].new\n    let b = l.contains(P{n: 1})\n}\n' >"$TMPDIR/site.slc"
out="$("$SLC" check "$TMPDIR/site.slc" 2>&1)" || true
if grep -qF "site.slc:6:13" <<<"$out"; then pass; else fail "the error names no call: $out"; fi

cat >"$TMPDIR/bind_src.slc" <<'EOF'
package demo
@repr(c)
@gpuLayout(storage)
pub struct Pixel {
    r: u32
    g: u32
}
bitstruct Rgba: u32 {
    r: u8
    g: u8
    b: u8
    a: u8
}
@export(c)
pub fn blend(a: u32, b: u32) -> u32 = a + b
pub fn main() {}
EOF
if hout="$("$SLC" bindgen --c "$TMPDIR/bind_src.slc" 2>&1)" && grep -q 'uint32_t blend(uint32_t a, uint32_t b);' <<<"$hout" && grep -q 'typedef struct Pixel' <<<"$hout"; then
    pass
else
    fail "bindgen --c: $hout"
fi
if dout="$("$SLC" bindgen --dart "$TMPDIR/bind_src.slc" 2>&1)" && grep -q '@ffi.Native<ffi.Uint32 Function(ffi.Uint32, ffi.Uint32)>' <<<"$dout" && grep -q 'final class Pixel extends ffi.Struct' <<<"$dout"; then
    pass
else
    fail "bindgen --dart: $dout"
fi
if wout="$("$SLC" bindgen --wgsl "$TMPDIR/bind_src.slc" 2>&1)" && grep -q 'fn Rgba_get_r(' <<<"$wout" && grep -q 'struct Pixel {' <<<"$wout"; then
    pass
else
    fail "bindgen --wgsl: $wout"
fi

# 10. UI error fixtures & examples
echo "[10/13] UI fixtures & examples"
for f in "$ROOT_DIR"/tests/ui/*.slc; do
    base="$(basename "$f" .slc)"
    want="$(sed -E 's/^e([0-9]{4}).*/E\1/' <<<"$base")"
    out="$("$SLC" check "$f" 2>&1 || true)"
    if grep -q "\[$want\]" <<<"$out"; then
        pass
    else
        fail "ui/$base: expected [$want], got: $(head -n 2 <<<"$out")"
    fi
done

check_portable_and_modes "$ROOT_DIR/examples/sm83/sm83.slc"
check_portable_and_modes "$ROOT_DIR/examples/jit_vm/main.slc"
check_portable_and_modes "$ROOT_DIR/examples/mini_lang"


# 11. Programs that the checker accepts or rejects (tests/check/ok.txt and tests/check/err.txt)
echo "[11/13] checker (ok.txt / err.txt)"
split_cases "$ROOT_DIR/tests/check/ok.txt" "$TMPDIR/check_ok"
for f in "$TMPDIR/check_ok"/*.slc; do
    if out="$("$SLC" check "$f" 2>&1)"; then
        pass
    else
        fail "check ok/$(basename "$f" .slc): $out"
    fi
done
split_cases "$ROOT_DIR/tests/check/err.txt" "$TMPDIR/check_err"
idx=0
while read -r _ name codes; do
    idx=$((idx + 1))
    f="$(printf '%s/%03d_%s.slc' "$TMPDIR/check_err" "$idx" "$(tr -c 'A-Za-z0-9_.\n-' '_' <<<"$name $codes")")"
    out="$("$SLC" check "$f" 2>&1 || true)"
    got="$(sed -n 's/^error\[\(E[0-9]*\)\].*/\1/p' <<<"$out" | sort -u | tr '\n' ' ')"
    if [[ "${got% }" == "$codes" ]]; then
        pass
    else
        fail "check err/$name: got '${got% }', want '$codes'"$'\n'"$out"
    fi
done < <(grep '^=== ' "$ROOT_DIR/tests/check/err.txt")

# 12. Checks at run time: traps of a debug build, and the memory of values that move
echo "[12/13] run-time checks"
split_cases "$ROOT_DIR/tests/run/traps.txt" "$TMPDIR/traps"
idx=0
while IFS= read -r line; do
    idx=$((idx + 1))
    want="${line#* | }"
    f="$(printf '%s/%03d_' "$TMPDIR/traps" "$idx")"
    f="$(echo "$f"*.slc)"
    rc=0
    out="$("$SLC" run --debug "$f" 2>&1)" || rc=$?
    if [[ "$rc" -eq 1 ]] && grep -qF "$f:" <<<"$out" && grep -qF "$want" <<<"$out"; then
        pass
    else
        fail "trap $(basename "$f" .slc): rc=$rc, want '$want'"$'\n'"$out"
    fi
done < <(grep '^=== ' "$ROOT_DIR/tests/run/traps.txt")

# a release build does not run the condition of `debugAssert`
cat >"$TMPDIR/release_assert.slc" <<'EOF'
package main
fn no() -> bool {
    os.println("CALLED")
    false
}
pub fn main() {
    debugAssert(no())
    debugAssertEq(1, 2)
    os.println("OK")
}
EOF
check_run_output "$TMPDIR/release_assert.slc" "OK"

SAN_CC="${CC_PORTABLE:-cc}"
echo 'int main(void) { return 0; }' >"$TMPDIR/san.c"
if "$SAN_CC" -fsanitize=address,undefined "$TMPDIR/san.c" -o "$TMPDIR/san" 2>/dev/null && "$TMPDIR/san" 2>/dev/null; then
    for name in moves unions gpu_ring error_unions os_strings own_option container_growth math_functions borrowed_strings union_widening named_tuples union_methods if_mut copies temporary_lifetime; do
        if "$SLC" build --emit-c --portable-c "$ROOT_DIR/tests/run/$name.slc" -o "$TMPDIR/san_$name.c" >/dev/null 2>"$TMPDIR/err.txt" &&
            "$SAN_CC" -std=gnu11 -w -g -fsanitize=address,undefined -fno-sanitize-recover=undefined "$TMPDIR/san_$name.c" -lm -pthread -o "$TMPDIR/san_$name" 2>"$TMPDIR/err.txt" &&
            "$TMPDIR/san_$name" >/dev/null 2>"$TMPDIR/err.txt"; then
            pass
        else
            fail "sanitizers $name: $(head -20 "$TMPDIR/err.txt")"
        fi
    done
else
    echo "    (no sanitizers in $SAN_CC, skipped)"
fi

# 13. The target `wasm32-webgpu`, on a stand-in device in Node.js
echo "[13/13] wasm32-webgpu"
WEB="$TMPDIR/web"
mkdir -p "$WEB"
if "$SLC" build --target=wasm32-webgpu --emit-c "$ROOT_DIR/tests/wasm/webgpu.slc" -o "$WEB/app.c" 2>"$TMPDIR/err.txt" && [[ -s "$WEB/app.webgpu.mjs" ]]; then
    pass
else
    fail "wasm32-webgpu --emit-c: $(cat "$TMPDIR/err.txt")"
fi
if "$SLC" build --target=wasm32-webgpu --emit-asm "$ROOT_DIR/tests/wasm/webgpu.slc" -o "$WEB/app.s" 2>"$TMPDIR/err.txt" && [[ ! -s "$TMPDIR/err.txt" ]]; then
    pass
else
    fail "wasm32-webgpu --emit-asm: $(head -20 "$TMPDIR/err.txt")"
fi
if out="$("$SLC" build --target=wasm32-webgpu "$ROOT_DIR/tests/run/threads.slc" -o "$WEB/threads.wasm" 2>&1)" || ! grep -q "needs a target with threads" <<<"$out"; then
    fail "wasm32-webgpu accepts std.thread: $out"
else
    pass
fi
WASM_APP=()
if "$SLC" build --target=wasm32-webgpu "$ROOT_DIR/tests/wasm/webgpu.slc" -o "$WEB/app.wasm" 2>/dev/null; then
    WASM_APP=("$WEB/app.wasm")
else
    echo "    (no wasm-ld, the program itself is not run)"
fi
if ! command -v node >/dev/null; then
    echo "    (no node, skipped)"
elif out="$(node "$ROOT_DIR/tests/wasm/webgpu.test.mjs" "$WEB/app.webgpu.mjs" "${WASM_APP[@]}" 2>&1)"; then
    pass
else
    fail "webgpu.test.mjs: $out"
fi
# A module without a C library imports the mathematical functions from the host.
if ! "$SLC" build --target=wasm32 --emit-asm "$ROOT_DIR/tests/wasm/math.slc" -o "$WEB/math.s" 2>"$TMPDIR/err.txt" || [[ -s "$TMPDIR/err.txt" ]]; then
    fail "math functions on wasm32: $(cat "$TMPDIR/err.txt")"
elif [[ ${#WASM_APP[@]} -eq 0 ]] || ! command -v node >/dev/null; then
    pass
elif out="$("$SLC" build --target=wasm32 "$ROOT_DIR/tests/wasm/math.slc" -o "$WEB/math.wasm" 2>&1 && node "$ROOT_DIR/tests/wasm/math.test.mjs" "$WEB/math.wasm" 2>&1)"; then
    pass
else
    fail "math.test.mjs: $out"
fi
if out="$("$SLC" build --target=wasm32 "$ROOT_DIR/tests/run/math_functions.slc" -o "$WEB/fma.wasm" 2>&1)" || ! grep -q "needs a C library" <<<"$out"; then
    fail "wasm32 accepts fma: $out"
else
    pass
fi

echo "==> Result: $PASS passed, $FAIL failed"
[[ "$FAIL" -eq 0 ]]
