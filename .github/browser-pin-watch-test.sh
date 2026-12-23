#!/usr/bin/env bash
# Tests of browser-pin-watch.sh, without the network: gh and curl are stand-ins.
# The real browser-pin.sh runs, on "zips" that the stand-in for curl writes.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
top=$(mktemp -d)
trap 'rm -rf "$top"' EXIT
mkdir "$top/bin"

cat >"$top/bin/gh" <<'STUB'
#!/usr/bin/env bash
# Says which issues there are, and keeps what it was asked to write.
if [ "$1" = api ]; then
  echo "$*" >>"$CASE/reads"
  [ -z "${GH_DOWN:-}" ] || exit 1
  cat "$ISSUES"
  exit 0
fi
echo "$*" >>"$CASE/writes"
while [ $# -gt 0 ]; do
  [ "$1" != --body-file ] || cp "$2" "$CASE/body"
  shift
done
STUB
cat >"$top/bin/curl" <<'STUB'
#!/usr/bin/env bash
# Writes the address into the file, in place of a zip.
while [ $# -gt 0 ]; do
  case $1 in
    -o) out=$2; shift ;;
    --) url=$2; shift ;;
  esac
  shift
done
echo "$url" >>"$CASE/fetched"
case $url in *"${CURL_FAILS:-never}"/*) exit 22 ;; esac
printf '%s' "$url" >"$out"
STUB
chmod +x "$top/bin/gh" "$top/bin/curl"

address() { echo "https://storage.googleapis.com/chrome-for-testing-public/$1/$2/chrome-headless-shell-$2.zip"; }
sum() { printf '%s' "$(address "$1" "$2")" | sha256sum | cut -d' ' -f1; }

pinned=100.0.2000.50
cat >"$top/pin.json" <<PIN
{"version": "$pinned", "released": "2026-01-10", "platforms": {
  "linux64": {"url": "$(address $pinned linux64)", "sha256": "$(sum $pinned linux64)"},
  "linux-arm64": {"url": "$(address $pinned linux-arm64)", "sha256": "$(sum $pinned linux-arm64)"}}}
PIN

# list <version> [jq filter]: Google's list with that stable version.
list() {
  jq -n --arg v "$1" --arg a "$(address "$1" linux64)" --arg b "$(address "$1" linux-arm64)" '
    {timestamp: "2026-02-08T21:09:33.065Z", channels: {Stable: {version: $v, downloads: {"chrome-headless-shell": [
      {platform: "linux64", url: $a}, {platform: "linux-arm64", url: $b}, {platform: "win64", url: "x"}]}}}}' |
    jq "${2:-.}"
}

# issue <number> <state> [login] [title]
issue() {
  local title="The gate's browser pin is out of date"
  jq -n --argjson n "$1" --arg s "$2" --arg l "${3:-github-actions[bot]}" --arg t "${4:-$title}" \
    '{number: $n, state: $s, title: $t, user: {login: $l}}'
}

failed=0
name=""
bad() { echo "FAIL $name: $*"; failed=1; }
# run <name> <list's content> [issue...]: one case. Sets $status.
run() {
  name=$1
  export CASE="$top/$1" ISSUES="$top/$1/issues"
  mkdir "$CASE"
  printf '%s' "$2" >"$CASE/list.json"
  shift 2
  if [ $# -gt 0 ]; then printf '%s\n' "$@" | jq -s . >"$ISSUES"; else echo '[]' >"$ISSUES"; fi
  : >"$CASE/writes"
  status=0
  PATH="$top/bin:$PATH" GITHUB_REPOSITORY=o/r GITHUB_RUN_ID= TODAY="${TODAY:-2026-02-09}" \
    bash "$here/browser-pin-watch.sh" "$CASE/list.json" "${PIN:-$top/pin.json}" >"$CASE/out" 2>&1 || status=$?
}
# writes <line>...: exactly these were asked of gh, in this order.
writes() {
  local got want
  got=$(sed "s| --body-file .*| --body-file|" "$CASE/writes")
  want=$(printf '%s\n' "$@")
  [ "$got" = "$want" ] || { bad "gh was asked: [$got], want [$want]"; cat "$CASE/out"; }
}
passed() { [ "$status" = 0 ] || { bad "exit $status"; cat "$CASE/out"; }; }
says() { grep -qF -- "$1" "$CASE/body" || bad "the issue doesn't say: $1"; }

new=100.0.2000.51
create="issue create --repo o/r --title The gate's browser pin is out of date --body-file"
edit() { echo "issue edit $1 --repo o/r --body-file"; }
close() { echo "issue close $1 --repo o/r --comment The pin is at $pinned and Chrome's stable is $2: nothing to do."; }

run newer "$(list $new)"
passed; writes "$create"
# The stand-in answers any question, so what is asked is held here: GitHub
# must give the job's own issues, open and closed, all pages of them.
asked='api --paginate repos/o/r/issues?state=all&per_page=100&creator=github-actions%5Bbot%5D'
[ "$(cat "$CASE/reads")" = "$asked" ] || bad "gh was asked: $(cat "$CASE/reads")"
says "stable channel is at **$new**"
says "pin is at **$pinned**, released 2026-01-10, 30 days ago"
says "stops opening screens on **2026-04-10**"
says "warns from day 60"
says "linux64 $(sum $new linux64) ($(address $new linux64 | tr -d '\n' | wc -c) bytes)"
says "linux-arm64 $(sum $new linux-arm64) ("
says "computed by CI; put them in only if a machine of your own computes the same"
says "filter=version%3D$new"
says "\`bash .github/browser-pin.sh \"\$(mktemp -d)\"\`"
says "Don't rename this issue"

# Numbers, not letters: .100 is newer than .50, and 99 is older than 100.
run newer-by-number "$(list 100.0.2000.100)"
passed; writes "$create"

TODAY=2026-04-09 run day-89 "$(list $new)"
passed; says "89 days ago"; says "stops opening screens on **2026-04-10**"
TODAY=2026-04-10 run day-90 "$(list $new)"
passed; says "90 days ago"; says "has stopped opening screens**, on 2026-04-10"

run same "$(list $pinned)"
passed; writes ""
[ ! -e "$CASE/fetched" ] || bad "it fetched"
run same-with-issue "$(list $pinned)" "$(issue 7 open)"
passed; writes "$(close 7 $pinned)"
# The pin is 30 days old on the day of these cases, and the list 14 at most.
run same-list-14-days "$(list $pinned '.timestamp = "2026-01-26T00:00:00Z"')" "$(issue 7 open)"
passed; writes "$(close 7 $pinned)"
run same-closed-issue "$(list $pinned)" "$(issue 7 closed)"
passed; writes ""

run issue-there "$(list $new)" "$(issue 7 open)"
passed; writes "$(edit 7)"
run issue-closed "$(list $new)" "$(issue 3 closed)" "$(issue 5 closed)"
passed; writes "issue reopen 5 --repo o/r" "$(edit 5)"
run two-open "$(list $new)" "$(issue 9 open)" "$(issue 8 open)"
passed; writes "$(edit 8)"
run two-open-current "$(list $pinned)" "$(issue 9 open)" "$(issue 8 open)"
passed; writes "$(close 8 $pinned)" "$(close 9 $pinned)"

others=("$(issue 1 open somebody)" "$(issue 2 open 'github-actions[bot]' 'Another title')"
  "$(issue 4 open | jq '.pull_request = {}')")
run others-issues "$(list $new)" "${others[@]}"
passed; writes "$create"
run others-issues-current "$(list $pinned)" "${others[@]}"
passed; writes ""

# Odd input: red, and no issue is opened, changed or closed.
red() {
  [ "$status" != 0 ] || bad "it passed"
  writes ""
}
odd() {
  run "$1" "$2" "$(issue 7 open)"
  red
  [ ! -e "$CASE/fetched" ] || bad "it fetched"
}
odd version-three "$(list 100.0.2001)"
odd version-five "$(list 100.0.2001.1.1)"
odd version-letters "$(list 100.0.2001.x)"
odd version-newline "$(list $new ".channels.Stable.version += \"\\n\"")"
odd version-shell "$(list $new '.channels.Stable.version = "101.0.0.$(id)"')"
odd version-zero-first "$(list 100.0.2001.08)"
odd version-number "$(list $new '.channels.Stable.version = 101')"
odd version-none "$(list $new 'del(.channels.Stable.version)')"
odd address-host "$(list $new '.channels.Stable.downloads["chrome-headless-shell"][0].url |= sub("storage.googleapis.com"; "example.com")')"
odd address-version "$(list $new ".channels.Stable.downloads[\"chrome-headless-shell\"][1].url = \"$(address 101.0.0.1 linux-arm64)\"")"
odd address-more "$(list $new '.channels.Stable.downloads["chrome-headless-shell"][0].url += "?x"')"
odd platform-missing "$(list $new 'del(.channels.Stable.downloads["chrome-headless-shell"][1])')"
odd platform-twice "$(list $new '.channels.Stable.downloads["chrome-headless-shell"] += [.channels.Stable.downloads["chrome-headless-shell"][0]]')"
odd no-downloads "$(list $new 'del(.channels.Stable.downloads)')"
odd broken "$(list $new | head -c 100)"
odd empty ""
odd two-documents "$(list $new)$(list $new)"
odd not-the-list '{"message": "Not Found"}'

# A list that may be stale: red, and the open issue stays.
odd older "$(list 99.0.9999.99)"
TODAY=2026-02-10 odd same-pin-31-days "$(list $pinned '.timestamp = "2026-02-10T00:00:00Z"')"
TODAY=2026-05-01 odd older-gate-stopped "$(list 99.0.1.1)"
odd same-list-15-days "$(list $pinned '.timestamp = "2026-01-25T23:59:59Z"')"
odd same-no-timestamp "$(list $pinned 'del(.timestamp)')"
odd same-timestamp-number "$(list $pinned '.timestamp = 1770000000')"
odd same-timestamp-words "$(list $pinned '.timestamp = "yesterday"')"
odd same-timestamp-no-date "$(list $pinned '.timestamp = "2026-13-40T00:00:00Z"')"

# An odd pin.
for c in 'version|.version = "100.0.2000"' 'version-newline|.version += "\n"' 'date-words|.released = "yesterday"' \
  'date-none|del(.released)' 'date-no-day|.released = "2026-02-30"'; do
  jq "${c#*|}" "$top/pin.json" >"$top/odd-pin.json"
  PIN="$top/odd-pin.json" odd "pin-${c%%|*}" "$(list $new)"
done

CURL_FAILS=linux-arm64 run fetch-fails "$(list $new)" "$(issue 7 open)"
red
GH_DOWN=1 run issues-unreadable "$(list $new)"
red

[ "$failed" = 0 ] && echo "browser-pin-watch: all cases pass"
exit $failed
