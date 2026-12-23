#!/usr/bin/env bash
# test-skips.sh <output of go test -v>: go says nothing about a skipped test
# unless it is asked, so a job would pass without having run it. This prints
# what was skipped, and fails for a test that .github/tests-not-run.txt doesn't
# name.
set -euo pipefail
log=$1
list=$(dirname "$0")/tests-not-run.txt
# Without this, an output that isn't -v's would show no skip and pass.
grep -qE '^ *--- PASS: ' "$log" || { echo "test-skips: $log has no test's result: is it the output of go test -v?" >&2; exit 1; }
# Anywhere on a line: a test that prints without a newline puts go's line behind
# its own words.
skipped=$({ grep -oE -- '--- SKIP: [^ ]+' "$log" || true; } | awk '{print $3}' | sort -u)
report="" unlisted=""
for t in $skipped; do
  # A subtest goes by its test's line.
  why=$(awk -v t="${t%%/*}" 'index($0, t ": ") == 1 { print substr($0, length(t) + 3); exit }' "$list")
  if [ -n "$why" ]; then
    report+="$t: $why"$'\n'
  else
    unlisted+="$t"$'\n'
  fi
done
if [ -n "$report" ]; then
  printf 'NOT run by this step:\n%s' "$report"
  if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
    printf '### Tests not run by this step\n\n```\n%s```\n' "$report" >>"$GITHUB_STEP_SUMMARY"
  fi
fi
if [ -n "$unlisted" ]; then
  # On the same stream as the list above, or a job's log mixes the two.
  printf 'test-skips: skipped, and .github/tests-not-run.txt has no line for:\n%s' "$unlisted"
  echo "Make them run here (or fail where CI is set), or add a line that says why not."
  exit 1
fi
