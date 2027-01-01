#!/usr/bin/env bash
# release-check.sh <release dir> <amd64|arm64> <dist.sums> <version|"">: the
# Linux archive for this machine, unpacked and run. reef must serve every
# file of the overlay and the diagram viewer, byte for byte as it was built
# (dist.sums: sha256sum of the files below overlay/dist). It needs what `reef
# serve` needs: git and a bubblewrap sandbox that works.
set -euo pipefail
rel=$(cd "$1" && pwd) arch=$2 sums=$(realpath "$3") version=$4
die() { echo "release-check: $*" >&2; exit 1; }
work=$(mktemp -d)
serve_pid=
cleanup() {
  [ -z "$serve_pid" ] || { kill "$serve_pid" 2>/dev/null || true; wait "$serve_pid" 2>/dev/null || true; }
  rm -rf "$work"
}
trap cleanup EXIT

(cd "$rel" && sha256sum --strict -c SHA256SUMS) || die "a sum is wrong"
archives=("$rel"/reef_*_linux_"$arch".tar.gz)
[ "${#archives[@]}" = 1 ] && [ -f "${archives[0]}" ] || die "no single archive for linux/$arch"
tar -C "$work" -xzf "${archives[0]}"
got=$(cd "$work" && find . -mindepth 1 -printf '%P\n' | LC_ALL=C sort | paste -sd' ')
[ "$got" = "LICENSE NOTICE THIRD_PARTY_LICENSES reef reef-mcp" ] || die "the archive holds: $got"
# One of each kind of thing that it has to hold.
for entry in "Go 1" "Go module " "Nautilus " "npm package monaco-editor " "npm package @xyflow/svelte " "heroicons "; do
  grep -q "^- $entry" "$work/THIRD_PARTY_LICENSES" || die "THIRD_PARTY_LICENSES lists no ${entry% }"
done

reported=$("$work/reef" version)
[ -z "$version" ] || [ "$reported" = "$version" ] || die "reef version says $reported, want $version"
echo "reef version: $reported"
code=0
"$work/reef-mcp" >"$work/mcp.out" 2>&1 || code=$?
[ "$code" = 2 ] && grep -q '^usage: reef-mcp ' "$work/mcp.out" || die "reef-mcp doesn't run: exit $code, $(cat "$work/mcp.out")"

# A stand-in for naut: nothing is checked or run here.
printf '#!/bin/sh\necho "nautilus 0.0.0-release-check"\n' >"$work/naut"
chmod 755 "$work/naut"
"$work/reef" init --repo "$work/system.git" >/dev/null
port=${RELEASE_CHECK_PORT:-18655}
REEF_INSTANCE=dev-1 REEF_TOKEN=not-a-secret-only-for-ci \
  "$work/reef" serve --repo "$work/system.git" --state "$work/state" --naut "$work/naut" --addr "127.0.0.1:$port" \
  >"$work/serve.log" 2>&1 &
serve_pid=$!
url=http://127.0.0.1:$port/_reef
# alive: our serve is still running, so what answers on the port is it.
alive() { kill -0 "$serve_pid" 2>/dev/null || { cat "$work/serve.log" >&2; die "reef serve ended"; }; }
up=
for _ in $(seq 1 100); do
  alive
  if curl -fsS -o /dev/null "$url/" 2>/dev/null; then up=1; break; fi
  sleep 0.2
done
[ -n "$up" ] || { cat "$work/serve.log" >&2; die "reef serve didn't come up"; }
for f in overlay.js diagram/host.html diagram/host.js diagram/fbd-flow.js diagram/fbd-flow.css diagram/BUILT_FROM; do
  grep -q "  \./$f\$" "$sums" || die "the build has no $f"
done
n=0
while read -r want name; do
  name=${name#./}
  curl -fsS -o "$work/file" "$url/$name" || die "reef doesn't serve $name: the overlay or the viewer isn't in the binary"
  [ "$(sha256sum <"$work/file" | cut -d' ' -f1)" = "$want" ] || die "reef serves another $name than was built"
  n=$((n + 1))
done <"$sums"
pin=$(sed -n 's/^commit=//p' "$(dirname "$0")/../overlay/diagram/NAUTILUS_PIN")
curl -fsS "$url/diagram/BUILT_FROM" | grep -qx "nautilus $pin" || die "the viewer isn't from the pinned commit"
alive
echo "release-check: linux/$arch serves all $n files"
