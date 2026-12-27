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
echo "[1/7] --self-test"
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
echo "[2/7] syntax (ok.txt / err.txt)"
run_syntax_file() {
    local file="$1"
    local want_err="$2"
    local case_dir="$TMPDIR/syntax_${want_err}"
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
echo "[3/7] run tests"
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

for src in arrays.slc array_values.slc cascade.slc evaluation_order.slc loop_exits.slc copy.slc; do
    check_portable_and_modes "$ROOT_DIR/tests/run/$src"
done

# 4. Copy bounds and length mismatch failures
echo "[4/7] copy error cases"
check_copy_fail() {
    local want="$1"
    local body="$2"
    local f="$TMPDIR/copy_fail.slc"
    cat >"$f" <<EOF
package main

pub fn main() {
    var a [8]u32
    let n = a[0].usize + 3
    n.u64.assert_eq(3)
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

check_copy_fail "copy_from" $'let b = a.clone\n    a[0..<n].copy_from(b[0..<4])'
check_copy_fail "bounds check" 'a.copy_within(0, 6, n)'
check_copy_fail "E0201" $'let b [4]u32 = [0, 0, 0, 0]\n    a.copy_from(b)'

# 5. Temporary parts/slices rejection
echo "[5/7] temporary parts rejection"
TEMP_DECLS='package main

struct S {
    name String
    n u32
    a [2]String
}

fn arr() [2]String = ["x".to_string, "yz".to_string]
fn mk() S = S{name: "abc".to_string, n: 5, a: arr()}
fn plain() [3]u32 = [1, 2, 3]
fn tup() (String, u32) = ("abc".to_string, 4)
fn list() List[u32] = List[u32].new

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

check_temp_reject 'arr()[1].len.u64.assert_eq(2)'
check_temp_reject 'mk().name.len.u64.assert_eq(3)'
check_temp_reject 'mk().n.u64.assert_eq(5)'
check_temp_reject 'mk().a[1].len.u64.assert_eq(2)'
check_temp_reject 'tup().1.u64.assert_eq(4)'
check_temp_reject $'let s = plain()[0..<2]\n    s[1].u64.assert_eq(2)'
check_temp_reject $'let s = list().as_slice\n    s.len.u64.assert_eq(0)'

# 6. Parser progress (no stall on malformed separators)
echo "[6/7] parser progress"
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
check_parser_progress $'extern fn a(v i32) i32\nextern fn b(x u32, y u32) u32'
check_parser_progress 'extern "C" fn a(x u32, y u32) u32'

# 7. main exit codes and invalid main signatures
echo "[7/7] main exit codes"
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

check_exit_code 3 'fn main() i32 { 3 }'
check_exit_code 0 'fn main() i32 { 0 }'
check_exit_code 0 'fn main() { let _ = 3 }'
check_exit_code 4 $'fn main() i32 {\n    let s = String.from("x")\n    if s.len == 1 { return 4 }\n    0\n}'
check_exit_code 5 'fn main() i32 { os.exit(5) }'

for bad in 'fn main() u32 { 3 }' 'fn main(x i32) { let _ = x }'; do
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

echo "==> Result: $PASS passed, $FAIL failed"
[[ "$FAIL" -eq 0 ]]
