#!/usr/bin/env bash
# browser-pin.sh <empty folder> [pin]: downloads the zips that the browser's pin
# names into that folder, and prints the sha256 of each. It fails unless it compared
# both platforms' and the pin has the same. It unpacks nothing.
#
# Google publishes no checksum. So whoever changes the pin leaves the checksums
# empty first: this prints them and fails. They go in only if a machine of their
# own computes the same.
set -euo pipefail
pin=${2:-$(dirname "$0")/../internal/gatebrowser/pin.json}
to=$1
[ -d "$to" ] && [ -z "$(ls -A "$to")" ] || { echo "$to is not an empty folder" >&2; exit 2; }
# On a line of its own, so that a failing jq ends the script.
list=$(jq -r '.platforms | to_entries[] | "\(.key) \(.value.url) \(if .value.sha256 == "" then "-" else .value.sha256 end)"' "$pin")
same=0 wrong=0
while read -r name url want; do
  [[ $name =~ ^[a-z0-9][a-z0-9-]*$ ]] || { echo "the pin has a platform with an odd name: $name" >&2; exit 1; }
  curl -fsS --proto '=https' --max-time 900 --max-filesize 300M -o "$to/$name.zip" -- "$url"
  got=$(sha256sum "$to/$name.zip" | cut -d' ' -f1)
  echo "$name $got $(stat -c %s "$to/$name.zip") bytes $url"
  if [ "$want" = "$got" ]; then
    same=$((same + 1))
  else
    echo "$name: the pin says ${want/#-/nothing yet}" >&2
    wrong=1
  fi
done <<<"$list"
[ "$same" = 2 ] || { echo "$same checksums are as the pin says, and it must be 2" >&2; exit 1; }
exit $wrong
