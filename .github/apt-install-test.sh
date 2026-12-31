#!/bin/bash
# Tests of apt-install.sh, with stand-ins for sudo, apt-get and dpkg.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd) dir=$(mktemp -d); trap 'rm -rf "$dir"' EXIT
die() { echo "FAIL: $*" >&2; cat "$dir/log" "$dir/out" >&2; exit 1; }
mkdir "$dir/bin"
cat >"$dir/bin/sudo" <<'S'
#!/bin/bash
exec env "$@"
S
cat >"$dir/bin/dpkg" <<'S'
#!/bin/bash
[ "${DEBIAN_FRONTEND:-}" = noninteractive ] || { echo "asks" >>"$LOG"; exit 1; }
echo "dpkg $*" >>"$LOG"
S
# MODE: one letter for each call in turn: o works, f fails, h hangs. After the last one: o.
cat >"$dir/bin/apt-get" <<'S'
#!/bin/bash
n=$(grep -c '^apt-get' "$LOG" || true); echo "apt-get $*" >>"$LOG"
case ${MODE:n:1} in f) exit 100;; h) sleep 60;; esac
S
chmod +x "$dir"/bin/*
run() { # MODE WANT-EXIT WANT-CALLS
  : >"$dir/log"; local code=0 calls start=$SECONDS
  LOG=$dir/log MODE=$1 PATH=$dir/bin:$PATH APT_UPDATE_SECONDS=1 APT_INSTALL_SECONDS=1 \
    bash "$here/apt-install.sh" --no-install-recommends one two >"$dir/out" 2>&1 || code=$?
  [ $code = "$2" ] || die "'$1': exit $code, want $2"
  calls=$(sed -E 's/^apt-get .* (update|install -y --no-install-recommends one two)$/\1/; s/ .*//' "$dir/log" | tr '\n' ' ')
  [ "$calls" = "$3 " ] || die "'$1': ran $calls, want $3"
  [ $((SECONDS - start)) -lt 20 ] || die "'$1': a call that hangs isn't ended"
}
run "" 0 "update install"
run f 0 "update dpkg update install"
run h 0 "update dpkg update install"
run of 0 "update install dpkg update install"
run oh 0 "update install dpkg update install"
run ff 100 "update dpkg update"
run hh 124 "update dpkg update"
run ohoh 124 "update install dpkg update install"
code=0; bash "$here/apt-install.sh" >"$dir/out" 2>&1 || code=$?; [ $code = 2 ] || die "no package: exit $code"
# No workflow goes past it.
! grep -nE 'apt(-get)? .*(update|install)' "$here"/workflows/*.yml || die "a workflow runs apt-get itself"
echo ok
