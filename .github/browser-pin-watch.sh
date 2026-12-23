#!/usr/bin/env bash
# browser-pin-watch.sh <list> [pin]: is the gate's browser pin behind Chrome's
# stable channel? <list> is a copy of Chrome for Testing's
# last-known-good-versions-with-downloads.json. It keeps one issue in
# $GITHUB_REPOSITORY, through gh: opened or updated while stable is newer than
# the pin, closed when the pin is current.
#
# The list comes from outside, so anything in it that looks odd ends the script
# before gh writes anything. So does a list that may be stale: it must not pass
# for "the pin is current". It never changes the pin: a person does.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
list=$1
pin=${2:-$here/../internal/gatebrowser/pin.json}
repo=${GITHUB_REPOSITORY:?}
title="The gate's browser pin is out of date"
bot='github-actions[bot]'
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

fail() { echo "browser-pin-watch: $*" >&2; exit 1; }

# days <name>: the number that internal/gatebrowser/age.go gives it.
days() {
  local n
  n=$(sed -n "s/^[[:space:]]*$1[[:space:]]*=[[:space:]]*\([1-9][0-9]*\)$/\1/p" "$here/../internal/gatebrowser/age.go")
  [[ $n =~ ^[1-9][0-9]*$ ]] || fail "age.go has no $1"
  echo "$n"
}
warn=$(days WarnDays)
stop=$(days StopDays)

# Four numbers with dots and nothing else, the whole string: jq's \A and \z, as
# a shell's $( ) would drop a newline at the end before anything looked at it.
version='def version: if type == "string" and test("\\A(0|[1-9][0-9]{0,8})(\\.(0|[1-9][0-9]{0,8})){3}\\z") then . else error("not a version of four numbers") end;'

old=$(jq -r "$version .version | version" "$pin") || fail "the pin has no version that can be read"
released=$(jq -r '.released | if type == "string" and test("\\A[0-9]{4}-[0-9]{2}-[0-9]{2}\\z") then . else error("no date") end' "$pin") || fail "the pin has no date that can be read"
new=$(jq -rs "$version if length == 1 then .[0].channels.Stable.version | version else error(\"not one document\") end" "$list") || fail "the list has no stable version that can be read"

# For each platform: exactly one download, at the address that the pin's form
# gives for that version.
jq -e --arg v "$new" '
  .channels.Stable.downloads["chrome-headless-shell"] as $all
  | all("linux64", "linux-arm64"; . as $p
      | [$all[] | select(.platform == $p) | .url]
        == ["https://storage.googleapis.com/chrome-for-testing-public/\($v)/\($p)/chrome-headless-shell-\($p).zip"])
' "$list" >/dev/null || fail "the list's downloads of $new are not the two that were expected"

# 1 when stable is newer than the pin, 0 when it is the same, -1 when older.
cmp=$(jq -n --arg a "$new" --arg b "$old" '($a | split(".") | map(tonumber)) as $a | ($b | split(".") | map(tonumber)) as $b
  | if $a > $b then 1 elif $a == $b then 0 else -1 end')

today=${TODAY:-$(date -u +%F)}
now=$(date -u -d "$today" +%s)
from=$(date -u -d "$released" +%s) || fail "the pin's date is no date"
age=$(((now - from) / 86400))

# Chrome's stable moves every week or two. So an older stable, or the same one
# beside an old pin or from an old list, says that the list is wrong.
[ "$cmp" != -1 ] || fail "the list's stable is $new, older than the pin's $old"
if [ "$cmp" = 0 ]; then
  [ "$age" -le 30 ] || fail "stable is still the pin's $old after $age days: is the list still kept up?"
  stamp=$(jq -r '.timestamp | if type == "string" and test("\\A[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\\.[0-9]+)?Z\\z") then .[0:10] else error("no time") end' "$list") || fail "the list has no timestamp that can be read"
  made=$(date -u -d "$stamp" +%s) || fail "the list's timestamp is no date"
  old_list=$(((now - made) / 86400))
  [ "$old_list" -le 14 ] || fail "the list is $old_list days old"
fi

# The job's own issues with that title. Anybody can open an issue with the same
# title, so who opened it counts.
gh api --paginate "repos/$repo/issues?state=all&per_page=100&creator=github-actions%5Bbot%5D" >"$tmp/issues"
mine=$(jq -s --arg t "$title" --arg bot "$bot" '
  [.[][] | select(.title == $t and .user.login == $bot and (has("pull_request") | not))] | sort_by(.number)' "$tmp/issues")
open=$(jq -r '.[] | select(.state == "open") | .number' <<<"$mine")

if [ "$cmp" = 0 ]; then
  echo "the pin is at $old and Chrome's stable is $new: nothing to do"
  for n in $open; do
    gh issue close "$n" --repo "$repo" --comment "The pin is at $old and Chrome's stable is $new: nothing to do."
  done
  exit 0
fi

# Both zips of the new version, through the script that checks the pin's own.
# With empty checksums it prints them and fails, so its lines are what count.
jq --arg v "$new" '.version = $v
  | .platforms |= with_entries(.value = {url: "https://storage.googleapis.com/chrome-for-testing-public/\($v)/\(.key)/chrome-headless-shell-\(.key).zip", sha256: ""})' "$pin" >"$tmp/pin.json"
mkdir "$tmp/zips"
bash "$here/browser-pin.sh" "$tmp/zips" "$tmp/pin.json" >"$tmp/sums" || true
sums=""
for p in linux64 linux-arm64; do
  line=$(grep -E "^$p [0-9a-f]{64} [1-9][0-9]* bytes " "$tmp/sums") || fail "no checksum of $p $new"
  read -r _ sum size _ _ <<<"$line"
  sums+="$p $sum ($size bytes)"$'\n'
done

stops=$(date -u -d "@$((from + stop * 86400))" +%F)
if [ "$age" -ge "$stop" ]; then
  state="**The gate has stopped opening screens**, on $stops."
else
  state="The gate stops opening screens on **$stops**; \`cuttle serve\` warns from day $warn."
fi

cat >"$tmp/body" <<BODY
Chrome's stable channel is at **$new**. The gate's browser pin is at **$old**, released $released, $age days ago.

$state

This issue is written by a weekly job. It changes nothing: the pin is changed by a pull request. Don't rename this issue: the job finds it by its title.

## The pull request

1. In \`internal/gatebrowser/pin.json\` set \`version\` to \`$new\`, put \`$new\` in place of \`$old\` in both \`url\`s, and set both \`sha256\` to \`""\`.
2. Set \`released\` to the day Google released $new, not today: the earliest \`startTime\` in <https://versionhistory.googleapis.com/v1/chrome/platforms/linux/channels/stable/versions/all/releases?filter=version%3D$new>, or the day of its post on <https://chromereleases.googleblog.com/>.
3. On a machine of your own run \`bash .github/browser-pin.sh "\$(mktemp -d)"\`. With the checksums empty it prints both and fails.
4. These were computed by CI; put them in only if a machine of your own computes the same:

\`\`\`
$sums\`\`\`

5. Run the script again: it now passes. Open the pull request. CI compares the checksums again and runs the browser's tests with the new version.
6. Merge it and release Cuttle soon: an installed Cuttle keeps the old pin until it is updated.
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
