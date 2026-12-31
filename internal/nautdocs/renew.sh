#!/usr/bin/env bash
# Copies the two pages from the Nautilus commit in overlay/diagram/NAUTILUS_PIN. Run it when the pin has moved.
set -euo pipefail
cd "$(dirname "$0")"
pin=../../overlay/diagram/NAUTILUS_PIN
repo=$(sed -n 's/^repo=//p' "$pin")
commit=$(sed -n 's/^commit=//p' "$pin")
src=$(mktemp -d)
trap 'rm -rf "$src"' EXIT
git init -q "$src"
git -C "$src" fetch -q --depth 1 "$repo" "$commit"
git -C "$src" show FETCH_HEAD:docs/functions.md > "$src/functions.md"
git -C "$src" show FETCH_HEAD:website/src/content/docs/guides/alarms.md > "$src/alarms.md"
cp "$src/functions.md" "$src/alarms.md" .
sed "s/^const Commit = .*/const Commit = \"$commit\"/" nautdocs.go > "$src/nautdocs.go"
cp "$src/nautdocs.go" .
