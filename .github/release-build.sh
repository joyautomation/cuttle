#!/usr/bin/env bash
# release-build.sh <out dir> [tag]: the files of a release. The overlay and the
# diagram viewer must have been built (overlay/dist), so that they are inside
# the cuttle binary. With a tag, the binaries must name it as their version.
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
for arch in amd64 arm64; do
  d="$work/linux_$arch"
  mkdir "$d"
  build linux $arch cuttle "$d/cuttle"
  build linux $arch cuttle-mcp "$d/cuttle-mcp"
  cp LICENSE NOTICE "$d/"
  tar -C "$d" --owner=0 --group=0 -czf "$out/cuttle_${name}_linux_$arch.tar.gz" cuttle cuttle-mcp LICENSE NOTICE
done
# cuttle-mcp alone runs on the machine of the person with Claude Desktop.
for target in darwin_arm64 darwin_amd64 windows_amd64; do
  os=${target%_*} arch=${target#*_} d="$work/$target" exe=cuttle-mcp
  [ "$os" != windows ] || exe=cuttle-mcp.exe
  mkdir "$d"
  build "$os" "$arch" cuttle-mcp "$d/$exe"
  cp LICENSE NOTICE "$d/"
  if [ "$os" = windows ]; then
    (cd "$d" && zip -q "$out/cuttle-mcp_${name}_$target.zip" "$exe" LICENSE NOTICE)
  else
    tar -C "$d" --owner=0 --group=0 -czf "$out/cuttle-mcp_${name}_$target.tar.gz" "$exe" LICENSE NOTICE
  fi
done
(cd "$out" && sha256sum -- *.tar.gz *.zip >SHA256SUMS)
cat "$out/SHA256SUMS"
