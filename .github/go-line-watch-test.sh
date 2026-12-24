#!/usr/bin/env bash
# Tests of go-line-watch.sh, without the network: gh and curl are stand-ins, and
# the files that name Go are made here. The last case reads this repository's.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
top=$(mktemp -d)
trap 'rm -rf "$top"' EXIT
mkdir "$top/bin"

cat >"$top/bin/gh" <<'STUB'
#!/usr/bin/env bash
# Says which issues there are, and keeps what it was asked to write.
if [ "$1" = api ]; then
  [ -z "${GH_DOWN:-}" ] || exit 1
  cat "$CASE/issues"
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
[ -z "${CURL_DOWN:-}" ] || exit 22
while [ $# -gt 0 ]; do
  case $1 in
    -o) out=$2; shift ;;
    --) url=$2; shift ;;
  esac
  shift
done
[ "$url" = 'https://go.dev/dl/?mode=json' ] || exit 9
cp "$CASE/list.json" "$out"
STUB
chmod +x "$top/bin/gh" "$top/bin/curl"

# list <version>...: go.dev's list with these stable versions.
list() { printf '%s\n' "$@" | jq -R '{version: ., stable: true, files: []}' | jq -s .; }
good=$(list go1.27.5 go1.26.12)

failed=0
name=""
bad() { echo "FAIL $name: $*"; failed=1; }
# tree <name> [ci's] [release's] [README's]: a repository that names these.
tree() {
  name=$1
  export CASE="$top/$1"
  mkdir -p "$CASE/root/.github/workflows"
  printf '      - with:\n          go-version: %s\n      - with:\n          go-version: %s\n' "'1.27.x'" "${2:-'1.27.x'}" >"$CASE/root/.github/workflows/ci.yml"
  printf '          go-version: %s\n' "${3:-'1.27.x'}" >"$CASE/root/.github/workflows/release.yml"
  printf 'curl -O https://go.dev/dl/%s.linux-amd64.tar.gz\nNeeds Go 1.25 or later.\n' "${4:-go1.27.5}" >"$CASE/root/README.md"
  echo '[]' >"$CASE/issues"
  : >"$CASE/writes"
}
# run <list> [root]
run() {
  printf '%s' "$1" >"$CASE/list.json"
  status=0
  PATH="$top/bin:$PATH" GITHUB_REPOSITORY=o/r GITHUB_RUN_ID= \
    bash "$here/go-line-watch.sh" "${2:-$CASE/root}" >"$CASE/out" 2>&1 || status=$?
}
writes() {
  local got want
  got=$(sed "s| --body-file .*| --body-file|" "$CASE/writes")
  want=$(printf '%s\n' "$@")
  [ "$got" = "$want" ] || { bad "gh was asked: [$got], want [$want]"; cat "$CASE/out"; }
}
passed() { [ "$status" = 0 ] || { bad "exit $status"; cat "$CASE/out"; }; }
says() { grep -qF -- "$1" "$CASE/body" || bad "the issue doesn't say: $1"; }
issue() {
  jq -n --argjson n "$1" --arg s "$2" --arg l "${3:-github-actions[bot]}" \
    '{number: $n, state: $s, title: "Go'\''s release line is out of support", user: {login: $l}}'
}
create="issue create --repo o/r --title Go's release line is out of support --body-file"

tree supported
run "$good"; passed; writes ""
tree supported-older-line "'1.26.x'" "" go1.26.1
run "$good"; passed; writes ""
tree supported-with-issue
issue 7 open | jq -s . >"$CASE/issues"
run "$good"; passed
writes "issue close 7 --repo o/r --comment Every Go line that is named is supported (1.26 1.27): nothing to do."

# Each place that names a version is looked at.
for c in "ci|'1.25.x'|||.github/workflows/ci.yml" "release||'1.25.x'||.github/workflows/release.yml" "readme|||go1.25.5|README.md"; do
  IFS='|' read -r what ci rel readme file <<<"$c"
  tree "out-$what" "$ci" "$rel" "$readme"
  run "$good"; passed; writes "$create"
  says "\`$file\` names Go 1.25"
  says "Go supports 1.26 1.27."
  says "'1.27.x'"
  [ "$(grep -c '^- ' "$CASE/body")" = 1 ] || bad "it names more than $file"
done
tree out-closed-issue "" "" go1.25.5
{ issue 3 closed; issue 4 open somebody; } | jq -s . >"$CASE/issues"
run "$good"; passed
writes "issue reopen 3 --repo o/r" "issue edit 3 --repo o/r --body-file"

# Never "supported" when it isn't known: red, and nothing is written.
red() {
  [ "$status" != 0 ] || bad "it passed"
  grep -qF -- "$1" "$CASE/out" || { bad "it doesn't say: $1"; cat "$CASE/out"; }
  ! grep -q "nothing to do" "$CASE/out" || bad "it says there is nothing to do"
  writes ""
}
odd() {
  tree "$1"
  issue 7 open | jq -s . >"$CASE/issues"
  run "$2"
  red "${3:-looks odd}"
}
CURL_DOWN=1 odd unreachable "$good" "can't be fetched"
odd empty ""
odd garbage '<html>moved</html>'
odd cut "${good:0:40}"
odd not-a-list '{"version": "go1.27.5"}'
odd two-documents "$good$good"
odd no-entries '[]'
odd one-line "$(list go1.27.5 go1.27.4)"
odd not-stable "$(jq 'map(.stable = false)' <<<"$good")"
odd odd-version "$(list go1.27.5 go2 go1.26.1)"
odd version-newline "$(jq '.[0].version += "\n"' <<<"$good")"
odd older-list "$(list go1.26.3 go1.25.1)" "newer than all"

tree from-a-file
printf '          go-version-file: go.mod\n' >>"$CASE/root/.github/workflows/ci.yml"
run "$good"; red "takes its Go from a file"
tree a-word stable
run "$good"; red "no version in"
tree readme-silent
echo "Install Go." >"$CASE/root/README.md"
run "$good"; red "no Go version found in README.md"
tree release-silent
: >"$CASE/root/.github/workflows/release.yml"
run "$good"; red "no Go version found in .github/workflows/release.yml"
tree issues-unreadable "" "" go1.25.5
GH_DOWN=1 run "$good"
[ "$status" != 0 ] || bad "it passed"
writes ""

# This repository's own files can be read.
tree this-repository
run "$(list go1.27.5 go1.26.12)" "$here/.."
passed; writes ""

[ "$failed" = 0 ] && echo "go-line-watch: all cases pass"
exit $failed
