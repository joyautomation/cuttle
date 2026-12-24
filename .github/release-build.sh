#!/usr/bin/env bash
# release-build.sh <out dir> [tag]: the files of a release. The overlay and the
# diagram viewer must have been built (overlay/dist), so that they are inside
# the cuttle binary. With a tag, the binaries must name it as their version.
# Every archive gets the same THIRD_PARTY_LICENSES, made from what the builds
# put into the bundles and the binaries (release-licenses.mjs).
set -euo pipefail
out=$(mkdir -p "$1" && cd "$1" && pwd)
tag=${2:-}
die() { echo "release-build: $*" >&2; exit 1; }
cd "$(dirname "$0")/.."

# The vite build empties overlay/dist, the tracked placeholder with it. A tree
# that differs from its commit is stamped as "+dirty".
git checkout -q -- overlay/dist/.gitkeep
changed=$(git status --porcelain)
[ -z "$changed" ] || die "the tree differs from its commit:"$'\n'"$changed"
for f in overlay.js diagram/host.html diagram/fbd-flow.js; do
  [ -s "overlay/dist/$f" ] || die "overlay/dist/$f isn't built"
done

name=${tag:-dev-$(git rev-parse --short=12 HEAD)}
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# build <os> <arch> <command> <file>: without cgo, which nothing here needs.
build() {
  CGO_ENABLED=0 GOOS=$1 GOARCH=$2 go build -trimpath -o "$4" "./cmd/$3"
  [ -z "$tag" ] || [ "$(go version -m "$4" | awk '$1 == "mod" { print $3 }')" = "$tag" ] ||
    die "$4 doesn't name $tag as its version: $(go version -m "$4" | awk '$1 == "mod" { print $3 }')"
}
# cuttle-mcp alone runs on the machine of the person with Claude Desktop.
mcp_only="darwin_arm64 darwin_amd64 windows_amd64"
exe() { [ "${1%_*}" = windows ] && echo cuttle-mcp.exe || echo cuttle-mcp; }
for arch in amd64 arm64; do
  mkdir "$work/linux_$arch"
  build linux $arch cuttle "$work/linux_$arch/cuttle"
  build linux $arch cuttle-mcp "$work/linux_$arch/cuttle-mcp"
done
for target in $mcp_only; do
  mkdir "$work/$target"
  build "${target%_*}" "${target#*_}" cuttle-mcp "$work/$target/$(exe $target)"
done
node .github/release-licenses.mjs "$work/THIRD_PARTY_LICENSES" "$work"/*/cuttle*
docs="LICENSE NOTICE THIRD_PARTY_LICENSES"
for arch in amd64 arm64; do
  d="$work/linux_$arch"
  cp LICENSE NOTICE "$work/THIRD_PARTY_LICENSES" "$d/"
  tar -C "$d" --owner=0 --group=0 -czf "$out/cuttle_${name}_linux_$arch.tar.gz" cuttle cuttle-mcp $docs
done
for target in $mcp_only; do
  d="$work/$target"
  cp LICENSE NOTICE "$work/THIRD_PARTY_LICENSES" "$d/"
  if [ "${target%_*}" = windows ]; then
    (cd "$d" && zip -q "$out/cuttle-mcp_${name}_$target.zip" "$(exe $target)" $docs)
  else
    tar -C "$d" --owner=0 --group=0 -czf "$out/cuttle-mcp_${name}_$target.tar.gz" "$(exe $target)" $docs
  fi
done
# Only the Linux archives are unpacked and run later: what the others hold is
# looked at here.
for f in "$out"/cuttle-mcp_*; do
  case $f in
    *.zip) held=$(unzip -Z1 "$f") exe=cuttle-mcp.exe ;;
    *) held=$(tar -tzf "$f") exe=cuttle-mcp ;;
  esac
  [ "$(LC_ALL=C sort <<<"$held" | paste -sd' ')" = "LICENSE NOTICE THIRD_PARTY_LICENSES $exe" ] ||
    die "$f holds: $held"
done
(cd "$out" && sha256sum -- *.tar.gz *.zip >SHA256SUMS)
cat "$out/SHA256SUMS"
