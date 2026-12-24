#!/usr/bin/env bash
# go-line-watch.sh [repo root]: are the Go release lines that the workflows and
# the README name still supported? Go supports the lines that go.dev's download
# list holds; an older one gets no more security fixes. It keeps one issue in
# $GITHUB_REPOSITORY, through gh: opened or updated while a line is out of
# support, closed when none is. go.mod's go line isn't looked at: it is the
# oldest Go that builds Cuttle, not one that anybody is given.
#
# The list comes from outside. If it can't be fetched or looks odd, or a version
# here can't be read, the script fails before gh writes anything: none of that
# may pass for "supported".
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "${1:-$here/..}" && pwd)
repo=${GITHUB_REPOSITORY:?}
title="Go's release line is out of support"
bot='github-actions[bot]'
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

fail() { echo "go-line-watch: $*" >&2; exit 1; }

# What is named, one "1.N<tab>file" per line, from the files that use it.
: >"$tmp/named"
for f in "$root"/.github/workflows/*.yml; do
  file=${f#"$root"/}
  ! grep -qE '^[[:space:]-]*go-version-file:' "$f" || fail "$file takes its Go from a file, which this doesn't read"
  while IFS= read -r v; do
    [[ $v =~ ^[[:space:]-]*go-version:[[:space:]]*[\'\"]?(1\.[0-9]+)(\.(x|[0-9]+))?[\'\"]?[[:space:]]*$ ]] || fail "$file: no version in: $v"
    printf '%s\t%s\n' "${BASH_REMATCH[1]}" "$file" >>"$tmp/named"
  done < <(grep -E '^[[:space:]-]*go-version:' "$f" || true)
done
(grep -oE '\bgo1\.[0-9]+(\.[0-9]+)?\.linux-' "$root/README.md" || true) |
  sed -E 's/^go(1\.[0-9]+).*/\1\tREADME.md/' >>"$tmp/named"
for file in .github/workflows/ci.yml .github/workflows/release.yml README.md; do
  cut -f2 "$tmp/named" | grep -qxF "$file" || fail "no Go version found in $file"
done

curl -fsS --proto '=https' --max-time 120 --max-filesize 5M -o "$tmp/list" -- 'https://go.dev/dl/?mode=json' ||
  fail "go.dev's download list can't be fetched"
# The supported lines, oldest first. Go keeps two.
supported=$(jq -rs 'if length == 1 and (.[0] | type) == "array" then .[0] else error("not one list") end
  | [.[] | select(.stable == true) | .version
     | if type == "string" and test("\\Ago1\\.[0-9]{1,4}(\\.[0-9]{1,4})?\\z") then ltrimstr("go") else error("no version") end
     | split(".")[1] | tonumber] | unique
  | if length < 2 then error("fewer than two lines") else .[] end' "$tmp/list") || fail "go.dev's download list looks odd"
oldest=$(head -n 1 <<<"$supported")
newest=$(tail -n 1 <<<"$supported")

: >"$tmp/out"
while IFS=$'\t' read -r line file; do
  n=${line#1.}
  [ "$n" -le "$newest" ] || fail "$file names Go $line, newer than all that go.dev's list holds"
  grep -qx "$n" <<<"$supported" || echo "- \`$file\` names Go $line" >>"$tmp/out"
done < <(sort -u "$tmp/named")
lines=$(sed 's/^/1./' <<<"$supported" | paste -sd' ')

# The job's own issues with that title. Anybody can open an issue with the same
# title, so who opened it counts.
gh api --paginate "repos/$repo/issues?state=all&per_page=100&creator=github-actions%5Bbot%5D" >"$tmp/issues"
mine=$(jq -s --arg t "$title" --arg bot "$bot" '
  [.[][] | select(.title == $t and .user.login == $bot and (has("pull_request") | not))] | sort_by(.number)' "$tmp/issues")
open=$(jq -r '.[] | select(.state == "open") | .number' <<<"$mine")

if [ ! -s "$tmp/out" ]; then
  echo "every Go line that is named is supported ($lines): nothing to do"
  for n in $open; do
    gh issue close "$n" --repo "$repo" --comment "Every Go line that is named is supported ($lines): nothing to do."
  done
  exit 0
fi

cat >"$tmp/body" <<BODY
Go supports $lines. These are out of support, so they get no more security fixes:

$(cat "$tmp/out")

This issue is written by a weekly job. It changes nothing: the versions are changed by a pull request. Don't rename this issue: the job finds it by its title.

## The pull request

1. Set every \`go-version\` in \`.github/workflows\` to \`'1.$newest.x'\`.
2. In \`README.md\` move the download to the newest 1.$newest patch: the address, the sha256 from <https://go.dev/dl/>, the \`tar\` line and the expected output.
3. Merge it and release Cuttle soon: released programs keep the Go they were built with.
BODY
if [ -n "${GITHUB_RUN_ID:-}" ]; then
  printf '\nWritten by %s/%s/actions/runs/%s\n' "${GITHUB_SERVER_URL:-https://github.com}" "$repo" "$GITHUB_RUN_ID" >>"$tmp/body"
fi

n=$(head -n 1 <<<"$open")
if [ -z "$n" ]; then
  # A closed one is opened again, so that there is never a second.
  n=$(jq -r 'last | .number // empty' <<<"$mine")
  if [ -z "$n" ]; then
    gh issue create --repo "$repo" --title "$title" --body-file "$tmp/body"
    exit 0
  fi
  gh issue reopen "$n" --repo "$repo"
fi
gh issue edit "$n" --repo "$repo" --body-file "$tmp/body"
