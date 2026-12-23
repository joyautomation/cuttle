#!/usr/bin/env bash
# Tests of test-skips.sh, on made-up output of go test -v.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
top=$(mktemp -d)
trap 'rm -rf "$top"' EXIT
failed=0
# check <name> <pass|fail> <line of output>...
check() {
  local name=$1 want=$2 got=pass
  shift 2
  if [ $# -gt 0 ]; then printf '%s\n' "$@" >"$top/log"; else : >"$top/log"; fi
  GITHUB_STEP_SUMMARY="" bash "$here/test-skips.sh" "$top/log" >"$top/out" 2>&1 || got=fail
  [ "$got" = "$want" ] || { echo "FAIL $name: $got, want $want"; cat "$top/out"; failed=1; }
}
ran='--- PASS: TestSomething (0.00s)'
check nothing-skipped pass "$ran"
check listed pass "$ran" '--- SKIP: TestLiveCLI (0.00s)'
grep -q '^TestLiveCLI: run by the walls job$' "$top/out" || { echo "FAIL listed: it isn't printed"; failed=1; }
check listed-subtest pass "$ran" '    --- SKIP: TestLiveCLIModels/one (0.00s)'
check unlisted fail "$ran" '--- SKIP: TestSomethingElse (0.00s)'
check unlisted-subtest fail "$ran" '    --- SKIP: TestSomething/one (0.00s)'
check behind-other-words fail "$ran" 'no newline here--- SKIP: TestSomethingElse (0.00s)'
# A listed name doesn't cover one that only starts like it.
check longer-name fail "$ran" '--- SKIP: TestLiveCLIAndMore (0.00s)'
check shorter-name fail "$ran" '--- SKIP: TestLive (0.00s)'
check beside-a-listed-one fail "$ran" '--- SKIP: TestLiveCLI (0.00s)' '--- SKIP: TestSomethingElse (0.00s)'
check not-verbose fail 'ok  	example.com/a	0.1s'
check empty fail
[ "$failed" = 0 ] && echo "test-skips: all cases pass"
exit $failed
