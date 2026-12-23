#!/usr/bin/env bash
# Tests of release-publish.sh, without the network: gh is a stand-in. The files
# are made here; release.yml builds and runs the real ones.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
top=$(mktemp -d)
trap 'rm -rf "$top"' EXIT
mkdir "$top/bin"
cat >"$top/bin/gh" <<'STUB'
#!/usr/bin/env bash
# Answers from the variables, and keeps what it was asked to write.
case "$1 $*" in
  "api "*/releases\ *) [ -z "${LIST_DOWN:-}" ] || exit 1; printf '%s\n' ${RELEASES:-v0.9.0} ;;
  "api "*/commits/refs/tags/*) [ -n "${TAGGED:-}" ] || exit 1; echo "$TAGGED" ;;
  "api "*/compare/main...*) [ -z "${COMPARE_DOWN:-}" ] || exit 1; echo "${STATUS:-behind}" ;;
  "release release create "*) echo "$*" >>"$CASE/writes" ;;
  *) echo "gh: unknown: $*" >&2; exit 9 ;;
esac
STUB
chmod +x "$top/bin/gh"

# files <tag>: a release's files, with right sums.
files() {
  rm -rf "$top/case"
  mkdir -p "$top/case/rel"
  CASE=$top/case
  local f
  for f in "cuttle_$1_linux_amd64.tar.gz" "cuttle_$1_linux_arm64.tar.gz" "cuttle-mcp_$1_darwin_amd64.tar.gz" \
    "cuttle-mcp_$1_darwin_arm64.tar.gz" "cuttle-mcp_$1_windows_amd64.zip"; do
    echo "$f" >"$CASE/rel/$f"
  done
  sums
}
sums() { (cd "$CASE/rel" && sha256sum -- *.tar.gz *.zip >SHA256SUMS); }
sha=0123456789012345678901234567890123456789
fail=0
# publish [VAR=value]... -- <release-publish.sh's arguments after the folder>
publish() {
  local env=()
  while [ "$1" != -- ]; do env+=("$1"); shift; done
  shift
  code=0
  env PATH="$top/bin:$PATH" CASE="$CASE" GITHUB_REPOSITORY=o/r GITHUB_SHA=$sha TAGGED=$sha "${env[@]}" \
    bash "$here/release-publish.sh" "$CASE/rel" "$@" >"$CASE/out" 2>&1 || code=$?
}
# refused <name> <what it says>: it failed for that reason, and wrote nothing.
refused() {
  if [ "$code" != 0 ] && grep -qF -- "$2" "$CASE/out" && [ ! -e "$CASE/writes" ]; then
    echo "ok: $1"
  else
    echo "FAIL: $1 (exit $code)"; sed 's/^/  /' "$CASE/out"; fail=1
  fi
}

files v1.2.3; publish -- v1.2.3
if [ "$code" = 0 ] && grep -q "release create v1.2.3 --repo o/r --verify-tag" "$CASE/writes" &&
  [ "$(grep -o "$CASE/rel/[^ ]*" "$CASE/writes" | wc -l)" = 6 ] && ! grep -qE -- "--clobber|--prerelease|--draft" "$CASE/writes"; then
  echo "ok: a release is made with the six files"
else
  echo "FAIL: publish (exit $code)"; sed 's/^/  /' "$CASE/out"; fail=1
fi
files v1.2.3-rc.1; publish STATUS=identical -- v1.2.3-rc.1
if [ "$code" = 0 ] && grep -q -- "--prerelease" "$CASE/writes"; then echo "ok: a pre-release is marked"; else echo "FAIL: pre-release"; cat "$CASE/out"; fail=1; fi
files v1.2.3; publish -- v1.2.3 --dry-run
if [ "$code" = 0 ] && [ ! -e "$CASE/writes" ]; then echo "ok: a dry run writes nothing"; else echo "FAIL: dry run (exit $code)"; cat "$CASE/out"; fail=1; fi
files dev-0123456789ab; publish TAGGED= -- dev-0123456789ab --dry-run
if [ "$code" = 0 ] && [ ! -e "$CASE/writes" ]; then echo "ok: a dry run needs no tag"; else echo "FAIL: dry run without tag"; cat "$CASE/out"; fail=1; fi

files v1.2.3; publish -- v1.2.3 --check
if [ "$code" = 0 ] && [ ! -e "$CASE/writes" ]; then echo "ok: a check writes nothing"; else echo "FAIL: check (exit $code)"; cat "$CASE/out"; fail=1; fi
files v1.2.3; publish STATUS=diverged -- v1.2.3 --check; refused "a check of a tag not on main" "isn't on main's history"
files v1.2.3; publish "RELEASES=v1.2.3" -- v1.2.3 --check; refused "a check over a release that exists" "exists already"
files v1.2.3; publish -- v1.2.3 --force; refused "an option it doesn't know" "what is --force?"

files v1.2.3; echo more >>"$CASE/rel/cuttle_v1.2.3_linux_arm64.tar.gz"; publish -- v1.2.3; refused "a wrong sum" "a sum is wrong"
files v1.2.3; rm "$CASE/rel/cuttle_v1.2.3_linux_arm64.tar.gz"; sums; publish -- v1.2.3; refused "a missing architecture" "aren't those of a release"
files v1.2.3; sed -i '/linux_arm64/d' "$CASE/rel/SHA256SUMS"; publish -- v1.2.3; refused "an archive without a sum" "doesn't list each archive"
files v1.2.3; echo x >"$CASE/rel/extra"; publish -- v1.2.3; refused "a file that isn't a release's" "aren't those of a release"
files v1.2.3; publish STATUS=diverged -- v1.2.3; refused "a tag not on main" "isn't on main's history"
files v1.2.3; publish STATUS=ahead -- v1.2.3; refused "a tag ahead of main" "isn't on main's history"
files v1.2.3; publish COMPARE_DOWN=1 -- v1.2.3; refused "main can't be compared" "can't be compared"
files v1.2.3; publish "RELEASES=v1.0.0 v1.2.3" -- v1.2.3; refused "a release that exists" "exists already"
files v1.2.3; publish "RELEASES=v1.2.3" -- v1.2.3 --dry-run; refused "a dry run over a release that exists" "exists already"
files v1.2.3; publish LIST_DOWN=1 -- v1.2.3; refused "the releases can't be listed" "can't be listed"
files v1.2.3; publish TAGGED= -- v1.2.3; refused "no such tag" "there is no tag"
files v1.2.3; publish TAGGED=ffffffffffffffffffffffffffffffffffffffff -- v1.2.3; refused "a tag that moved" "the files were built from"
files vfoo; publish -- vfoo; refused "a tag that is no version" "isn't a version"
files dev-0123456789ab; publish -- dev-0123456789ab; refused "a dry run's name can't be published" "isn't a version"
exit $fail
