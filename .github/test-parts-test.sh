#!/usr/bin/env bash
# Tests of test-parts.sh, with a stand-in for go.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
top=$(mktemp -d)
trap 'rm -rf "$top"' EXIT
failed=0
m=github.com/joyautomation/cuttle
export TEST_PARTS=$top/parts CHROME_TESTS='WithChrome$' PATH=$top/bin:$PATH
cat >"$TEST_PARTS" <<'EOF'
# a comment
1 a TestSlow
1 a TestSlower
1 b *
2 a *
2 b TestBig
3 * *
EOF
# go list names four packages; go test notes its arguments and answers for one test,
# after a line of $FAIL_IN's fault.
mkdir "$top/bin"
cat >"$top/bin/go" <<'EOF'
#!/usr/bin/env bash
m=github.com/joyautomation/cuttle
if [ "$1" = list ]; then shift; [ "$1" = ./... ] && set -- a b c d; printf "$m/%s\n" "${@#./}"; exit; fi
if [[ " $* " == *" -list "* ]]; then printf '%b' "$LISTED"; exit "${LIST_EXIT:-0}"; fi
echo "$*" >>"$CALLS"
p=${*: -1}
[[ " $* " == *" -run "* ]] && p=$(grep -o "$m/[a-z]*" <<<"$*")
if [ "$p" = "$m/${FAIL_IN:-}" ]; then printf -- '--- FAIL: TestX (0.00s)\nFAIL\nFAIL\t%s\t0.1s\n' "$p"; exit 1; fi
printf -- '--- PASS: TestX (0.00s)\nPASS\nok  \t%s\t0.1s\n' "$p"
EOF
chmod +x "$top/bin/go"
export CALLS=$top/calls
bad() { echo "FAIL $1"; cat "$top/out"; failed=1; }

# runs <name> <part> <go test's arguments after the common ones>...
runs() {
  local name=$1 part=$2
  shift 2
  : >"$CALLS"
  bash "$here/test-parts.sh" run "$part" "$top/log" >"$top/out" 2>&1 || bad "$name: it failed"
  printf 'test -race -v -timeout 25m %s\n' "$@" | sort >"$top/want"
  sort "$CALLS" | diff "$top/want" - >"$top/out" || bad "$name"
}
runs names-and-the-rest-of-another 1 "-skip WithChrome\$ $m/a -run ^(TestSlow|TestSlower)\$" "-skip WithChrome\$|^(TestBig)\$ $m/b"
runs the-rest-and-a-name 2 "-skip WithChrome\$|^(TestSlow|TestSlower)\$ $m/a" "-skip WithChrome\$ $m/b -run ^(TestBig)\$"
runs the-other-packages 3 "-skip WithChrome\$ $m/c $m/d"
PACKAGES='./b ./d' runs only-its-packages 1 "-skip WithChrome\$|^(TestBig)\$ $m/b"
PACKAGES='./b ./d' runs only-its-other-packages 3 "-skip WithChrome\$ $m/d"
# Only the browser's tests: the same parts, and no test that $CHROME_TESTS doesn't match.
ONLY_CHROME=1 runs chrome-names 1 "$m/a -run ^(TestSlow|TestSlower)\$" "-skip ^(TestBig)\$ $m/b -run WithChrome\$"
ONLY_CHROME=1 runs chrome-rest 2 "-skip ^(TestSlow|TestSlower)\$ $m/a -run WithChrome\$" "$m/b -run ^(TestBig)\$"
ONLY_CHROME=1 runs chrome-other-packages 3 "$m/c $m/d -run WithChrome\$"
# A failure in any of a part's go tests, the first or the last, fails it.
for p in a b; do
  if FAIL_IN=$p bash "$here/test-parts.sh" run 1 "$top/log" >"$top/out" 2>&1; then bad "a failure in $p passes"; fi
done
[ "$(grep -c '^--- ' "$top/log")" = 2 ] || bad "the log hasn't both outputs"
if bash "$here/test-parts.sh" run 9 "$top/log" >"$top/out" 2>&1; then bad "a part that isn't there passes"; fi
if PACKAGES=./a bash "$here/test-parts.sh" run 3 "$top/log" >"$top/out" 2>&1; then bad "a part without a package passes"; fi

# names
printf '%s\n' '=== RUN   TestOne' '    --- PASS: TestOne/sub (0.00s)' '--- PASS: TestOne (0.00s)' \
  'no newline--- SKIP: TestTwo (0.00s)' $'ok  \tx/a\t0.1s' '--- FAIL: TestOne (0.00s)' FAIL $'FAIL\tx/b\t0.1s' $'?   \tx/c\t[no test files]' >"$top/log"
bash "$here/test-parts.sh" names "$top/log" >"$top/out"
[ "$(cat "$top/out")" = $'x/a TestOne\nx/a TestTwo\nx/b TestOne' ] || bad names
echo '--- PASS: TestOne (0.00s)' >"$top/log"
if bash "$here/test-parts.sh" names "$top/log" >"$top/out" 2>&1; then bad "names without a package pass"; fi

# list
export LISTED='TestOne\nTestTwoWithChrome\nBenchmarkOne\nok  \tx/a\t0.1s\n?   \tx/c\t[no test files]\nTestOne\nok  \tx/b\t0.1s\n'
bash "$here/test-parts.sh" list >"$top/out"
[ "$(cat "$top/out")" = $'x/a TestOne\nx/a TestTwoWithChrome\nx/b TestOne' ] || bad list
WITHOUT_CHROME=1 bash "$here/test-parts.sh" list >"$top/out"
[ "$(cat "$top/out")" = $'x/a TestOne\nx/b TestOne' ] || bad list-without-chrome
ONLY_CHROME=1 bash "$here/test-parts.sh" list >"$top/out"
[ "$(cat "$top/out")" = 'x/a TestTwoWithChrome' ] || bad list-only-chrome
if ONLY_CHROME=1 WITHOUT_CHROME=1 bash "$here/test-parts.sh" list >"$top/out" 2>&1; then bad "with and without the browser's tests passes"; fi
if LIST_EXIT=1 bash "$here/test-parts.sh" list >"$top/out" 2>&1; then bad "a list that failed passes"; fi

# check <name> <pass|fail> <the list> <a part's names>...
check() {
  local name=$1 want=$2 got=pass n=0 files=()
  printf '%b' "$3" >"$top/list"
  shift 3
  for f in "$@"; do n=$((n + 1)); printf '%b' "$f" >"$top/ran$n"; files+=("$top/ran$n"); done
  bash "$here/test-parts.sh" check "$top/list" "${files[@]}" >"$top/out" 2>&1 || got=fail
  [ "$got" = "$want" ] || bad "$name: $got, want $want"
}
all="$m/a TestSlow\n$m/a TestSlower\n$m/b TestBig\n$m/b TestOne\n"
check all-once pass "$all" "$m/b TestOne\n$m/a TestSlow\n" "$m/a TestSlower\n$m/b TestBig\n"
check one-missing fail "$all" "$m/b TestOne\n$m/a TestSlow\n" "$m/a TestSlower\n"
check same-name-in-another-package fail "$all" "$m/b TestOne\n$m/a TestSlow\n" "$m/a TestSlower\n$m/a TestBig\n"
check one-twice fail "$all" "$all" "$m/b TestOne\n"
check one-more fail "$all" "$all" "$m/c TestNew\n"
check nothing-ran fail "$all" ""
check empty-list fail "" ""
check named-and-gone fail "$m/a TestSlow\n" "$m/a TestSlow\n"
# A test without the browser's name, named in the browser's file: it ran, and isn't in that list.
check named-and-not-the-browsers fail "$m/a TestSlowWithChrome\n" "$m/a TestSlowWithChrome\n$m/a TestSlow\n"
check package-not-asked-for pass "$m/a TestSlow\n$m/a TestSlower\n" "$m/a TestSlow\n$m/a TestSlower\n"
[ "$failed" = 0 ] && echo "test-parts: all cases pass"
exit $failed
