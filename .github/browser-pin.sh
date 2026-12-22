#!/usr/bin/env bash
# browser-pin.sh <empty folder>: downloads the zips that the browser's pin names
# into that folder, and prints the sha256 of each. Fails when the pin has another.
# It unpacks nothing.
#
# Google publishes no checksum. So whoever changes the pin runs this on a machine
# of their own too, and writes a checksum in only if CI's is the same.
set -euo pipefail
pin=$(dirname "$0")/../internal/gatebrowser/pin.json
to=$1
[ -d "$to" ] && [ -z "$(ls -A "$to")" ] || { echo "$to is not an empty folder" >&2; exit 2; }
wrong=0
while read -r name url want; do
  curl -fsS --proto '=https' --max-time 900 --max-filesize 300M -o "$to/$name.zip" "$url"
  got=$(sha256sum "$to/$name.zip" | cut -d' ' -f1)
  echo "$name $got $(stat -c %s "$to/$name.zip") bytes $url"
  if [ "$want" = - ]; then
    echo "$name: the pin has no checksum yet"
  elif [ "$want" != "$got" ]; then
    echo "$name: the pin says $want" >&2
    wrong=1
  fi
done < <(jq -r '.platforms | to_entries[] | "\(.key) \(.value.url) \(if .value.sha256 == "" then "-" else .value.sha256 end)"' "$pin")
exit $wrong
