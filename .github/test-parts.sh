#!/usr/bin/env bash
# Runs the Go tests in parts, one per job, and checks that the parts together ran
# every test once. .github/test-parts.txt says what is in which part.
#
#   test-parts.sh run <part> <log>        run a part's tests; their output goes to <log>
#   test-parts.sh names <log>...          the tests that ran, from the output of go test -v
#   test-parts.sh list                    the tests that there are, as go test -list has them
#   test-parts.sh check <list> <names>... fail unless the names are the list, each once
#
# $PACKAGES: the packages, all by default. $CHROME_TESTS: `run` leaves out the tests
# that it matches, and so does `list` with $WITHOUT_CHROME set. With $ONLY_CHROME set
# both take those tests and no others. $TEST_PARTS: another file than test-parts.txt.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
parts=${TEST_PARTS:-$here/test-parts.txt}
module=github.com/joyautomation/cuttle
read -ra packages <<<"${PACKAGES:-./...}"
if [ -n "${ONLY_CHROME:-}" ] && [ -n "${WITHOUT_CHROME:-}" ]; then
  echo "test-parts: ONLY_CHROME and WITHOUT_CHROME are both set" >&2
  exit 2
fi

# rows <part>: that part's rows of the file, without comments.
rows() { awk -v p="$1" '!/^#/ && NF && $1 == p' "$parts"; }
# named <package>: the tests that the file has by name for a package, as a|b.
named() { awk -v k="$1" '!/^#/ && $2 == k && $3 != "*" { printf "%s%s", s, $3; s = "|" }' "$parts"; }

run() {
  local part=$1 log=$2 all pkg names i=0 failed=0
  : "${CHROME_TESTS:?}"
  [ -n "$(rows "$part")" ] || { echo "test-parts: no part $part in $parts" >&2; exit 1; }
  all=$(go list "${packages[@]}")
  local dir; dir=$(mktemp -d)
  local pids=()
  # One go test for each package of the part, all at the same time: -run and -skip
  # go by name alone, in every package that a go test is given.
  while read -r pkg; do
    local args=() only="" skip=$CHROME_TESTS
    [ -z "${ONLY_CHROME:-}" ] || { only=$CHROME_TESTS; skip=""; }
    if [ "$pkg" = "*" ]; then
      # Every package that the file doesn't name.
      mapfile -t args < <(grep -vxF -f <(awk -v m="$module/" '!/^#/ && NF && $2 != "*" { print m $2 }' "$parts") <<<"$all")
    elif grep -qxF "$module/$pkg" <<<"$all"; then
      args=("$module/$pkg")
      names=$(rows "$part" | awk -v k="$pkg" '$2 == k { printf "%s%s", s, $3; s = "|" }')
      if [[ "|$names|" == *"|*|"* ]]; then
        # Every test of the package that the file doesn't name.
        names=$(named "$pkg")
        [ -z "$names" ] || skip="${skip:+$skip|}^($names)\$"
      else
        only="^($names)\$"
      fi
    fi
    [ ${#args[@]} -gt 0 ] || continue # none of $PACKAGES
    i=$((i + 1))
    go test -race -v -timeout 25m ${skip:+-skip "$skip"} "${args[@]}" ${only:+-run "$only"} >"$dir/$i" 2>&1 &
    pids+=($!)
  done < <(rows "$part" | awk '!seen[$2]++ { print $2 }')
  [ "$i" -gt 0 ] || { echo "test-parts: part $part has none of ${packages[*]}" >&2; exit 1; }
  : >"$log"
  for n in $(seq 1 "$i"); do
    wait "${pids[n - 1]}" || failed=1
    tee -a "$log" <"$dir/$n"
  done
  rm -rf "$dir"
  return $failed
}

# Go ends a package's output with a line that names it.
names() {
  awk '
    # Anywhere on a line: a test can print without a newline. A subtest has a slash.
    match($0, /--- (PASS|FAIL|SKIP): [^ \/]+ \(/) { split(substr($0, RSTART, RLENGTH), w, " "); t[++n] = w[3] }
    /^(ok  |FAIL)\t/ { split($0, f, "\t"); for (i = 1; i <= n; i++) print f[2], t[i]; n = 0 }
    END { if (n) { print "test-parts: tests without a package at the end of the output" > "/dev/stderr"; exit 1 } }
  ' "$@"
}

list() {
  local out
  out=$(go test -race -list . "${packages[@]}") || { printf '%s\n' "$out" >&2; exit 1; }
  awk -v without="${WITHOUT_CHROME:+${CHROME_TESTS:?}}" -v only="${ONLY_CHROME:+${CHROME_TESTS:?}}" '
    /^(Test|Fuzz|Example)[^ \t]*$/ && (without == "" || $0 !~ without) && (only == "" || $0 ~ only) { t[++n] = $0 }
    /^ok  \t/ { split($0, f, "\t"); for (i = 1; i <= n; i++) print f[2], t[i]; n = 0 }
  ' <<<"$out"
}

check() {
  local list=$1 bad=0 dir
  shift
  dir=$(mktemp -d)
  [ -s "$list" ] || { echo "test-parts: the list of all tests is empty"; exit 1; }
  sort "$list" >"$dir/all"
  cat "$@" | sort >"$dir/ran"
  say() { # <what> <file>
    [ -s "$2" ] || return 0
    echo "test-parts: $1:"
    sed 's/^/  /' "$2"
    bad=1
  }
  uniq -d "$dir/ran" >"$dir/twice"
  sort -u "$dir/ran" >"$dir/once"
  comm -23 "$dir/all" "$dir/once" >"$dir/missing"
  comm -13 "$dir/all" "$dir/once" >"$dir/extra"
  # A renamed test runs with its package's others: its old name goes from the file.
  awk -v m="$module/" '
    FNR == NR { is[$1 " " $2]; pkg[$1]; next }
    !/^#/ && NF && $3 != "*" && (m $2) in pkg && !((m $2 " " $3) in is) { print $2, $3 }
  ' "$dir/all" "$parts" >"$dir/gone"
  say "no part ran" "$dir/missing"
  say "ran, and not in the list of all tests" "$dir/extra"
  say "ran more than once" "$dir/twice"
  say "in $(basename "$parts"), and no such test" "$dir/gone"
  [ "$bad" = 1 ] || echo "test-parts: the parts ran all $(wc -l <"$dir/all") tests, each once"
  rm -rf "$dir"
  return $bad
}

case "${1:-}" in
  run | names | list | check) "$@" ;;
  *) echo "usage: test-parts.sh run|names|list|check ..." >&2; exit 2 ;;
esac
