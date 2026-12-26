#!/bin/bash
# escape-tests.sh LOG COMMAND...: runs the escape tests with that command, and
# fails unless those that matter most passed and only the known ones skipped.
set -euo pipefail
log=$1; shift
"$@" >"$log" || { cat "$log"; echo "FAIL: the escape tests" >&2; exit 1; }
grep -E '^(---|ok)' "$log"
bash "$(dirname "$0")/test-skips.sh" "$log"
for t in TestBwrapHardening TestRender{Refusals,FilterWithChrome,ShowsWithChrome,RealNaut{ProcessKinds,Reach,OnlyThere,LiftStation}WithChrome}; do
  grep -qF -- "--- PASS: $t " "$log" || { echo "FAIL: $t didn't pass" >&2; exit 1; }
done
