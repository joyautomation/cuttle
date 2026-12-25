#!/bin/bash
# CI's job "ubuntu-limit": Cuttle on an Ubuntu 24.04 whose limit on user
# namespaces is on, before and after the setup. It uses sudo and changes the
# machine's /opt and AppArmor profiles: for a throwaway CI machine only.
set -euo pipefail
[ "${CI:-}" = true ] || { echo "for CI only" >&2; exit 1; }
cuttle=$1 naut=$2
limit=/proc/sys/kernel/apparmor_restrict_unprivileged_userns
copy=/opt/cuttle/libexec/cuttle-bwrap
T=$(mktemp -d)
group=$(id -gn)
export CUTTLE_INSTANCE=ci CUTTLE_TOKEN=not-a-secret-only-for-ci

die() { echo "FAIL: $*" >&2; exit 1; }
step() { echo; echo "== $*"; }
limit_on() { [ "$(cat $limit)" = 1 ] || die "the limit isn't on"; }
# has FILE TEXT, hasnt FILE TEXT
has() { grep -qF -- "$2" "$1" || { cat "$1"; die "no \"$2\""; }; }
hasnt() { ! grep -qF -- "$2" "$1" || { cat "$1"; die "\"$2\" is there"; }; }
# ends CODE COMMAND...: runs it into $T/out and wants that exit code.
ends() {
  local want=$1 got=0; shift
  timeout 60 "$@" >"$T/out" 2>&1 || got=$?
  [ "$got" = "$want" ] || { cat "$T/out"; die "exit $got, want $want: $*"; }
  cut -c1-400 "$T/out"
}
# There is no repo: a serve whose sandbox works gets as far as saying so.
serve() { ends 1 "$cuttle" serve --repo "$T/none.git" --state "$T/state" --naut "$naut"; }
# A runner whose sandbox works goes on to ask for rounds, until timeout stops it.
runner() {
  local code=$1
  ends "$code" timeout 8 "$cuttle" runner --server http://127.0.0.1:9 --token-file "$T/token" \
    --state "$T/runner" --naut "$naut" --fake-agent "$T/agent"
}
refused() { # both refuse, with TEXT
  serve; has "$T/out" "$1"; hasnt "$T/out" "system repo"
  runner 1; has "$T/out" "$1"; hasnt "$T/out" "taking from"
}
works() { # both work; with TEXT both warn of it, else neither warns
  serve; has "$T/out" "system repo"; hasnt "$T/out" "sandbox can't run"; warns "$@"
  runner 124; has "$T/out" "taking from"; hasnt "$T/out" "unsandboxed"; warns "$@"
}
warns() { if [ $# = 0 ]; then hasnt "$T/out" "WARNING"; else has "$T/out" "WARNING"; has "$T/out" "$1"; has "$T/out" "$fix"; fi; }
# As docs/Ubuntu-setup.md has it: the script goes into a file, and root runs that file.
setup() {
  sudo -u "$USER" "$cuttle" sandbox-setup | cat > ~/cuttle-sandbox-setup.sh
  sudo sh ~/cuttle-sandbox-setup.sh "$@"
}
setup_refuses() { # with TEXT, and leaves nothing
  ! setup "$group" >"$T/out" 2>&1 || die "the setup ran"
  has "$T/out" "$1"
  [ ! -e $copy ] && [ ! -e /etc/apparmor.d/cuttle-bwrap ] || die "it left something"
}

mkdir -m 700 "$T/state"
"$cuttle" runner-token add --state "$T/state" --name ci --out "$T/token"
printf '#!/bin/sh\nexit 0\n' >"$T/agent"; chmod 755 "$T/agent"
sudo sysctl -q -w kernel.apparmor_restrict_unprivileged_userns=1
limit_on
ubuntus=$(sha256sum /usr/bin/bwrap)

step "stock: a plain message, and no sandbox"
steps="sudo -u $USER $cuttle sandbox-setup | cat > ~/cuttle-sandbox-setup.sh"
stock="Ubuntu's limit on user namespaces stops bubblewrap. A one-time setup fixes this"
refused "$stock"
has "$T/out" "$steps"
has "$T/out" "sudo sh ~/cuttle-sandbox-setup.sh GROUP" # it can't know the group
fix="sudo sh ~/cuttle-sandbox-setup.sh $group"         # from here on the copy names it

step "the setup refuses directories and a bubblewrap that others could change"
sudo chmod 0777 /opt # as GitHub's image has it; Ubuntu's own is 0755
setup_refuses "/opt must be a directory that only root can write to"
sudo chmod 0755 /opt
sudo install -d -o "$USER" /opt/cuttle
setup_refuses "/opt/cuttle must be a directory that only root can write to"
sudo rmdir /opt/cuttle
sudo chmod 0757 /usr/bin/bwrap
setup_refuses "/usr/bin/bwrap must be a file that only root can write to"
sudo chmod 0755 /usr/bin/bwrap
[ ! -e /opt/cuttle ] || die "it left /opt/cuttle"
echo x | sudo tee /opt/cuttle >/dev/null
setup_refuses "/opt/cuttle must be a directory that only root can write to"
refused "one of them is a file"
sudo rm /opt/cuttle

step "the setup, twice"
setup "$group"
setup "$group" | tee "$T/out"
has "$T/out" "the group $group (gid $(id -g)) can now make user namespaces"
grep -q '^cuttle-bwrap (unconfined)$' <(sudo cat /sys/kernel/security/apparmor/profiles) || die "the profile isn't loaded"
[ "$(stat -c '%U %G %a' $copy)" = "root $group 750" ] || die "$(stat $copy)"
works

# A runner in a guest has to run so. The copy's exemption must survive it.
step "with no_new_privs, as NoNewPrivileges=yes in a unit sets it"
ends 124 timeout 8 setpriv --no-new-privs "$cuttle" runner --server http://127.0.0.1:9 --token-file "$T/token" \
  --state "$T/runner" --naut "$naut" --fake-agent "$T/agent"
has "$T/out" "taking from"; hasnt "$T/out" "WARNING"; hasnt "$T/out" "unsandboxed"

# A cloud machine is no guest that a runner has to declare, whatever it runs on.
step "what this machine is: $(uname -r), $(systemd-detect-virt --vm || true), $(cat /sys/class/dmi/id/sys_vendor || true)"
ends 5 "$cuttle" runner --server http://127.0.0.1:9 --token-file "$T/token" --state "$T/runner" --naut "$naut" --fake-agent "$T/agent" --guest=lima
has "$T/out" "--guest=lima: "; hasnt "$T/out" "taking from"

step "the limit still holds for everything else"
limit_on
[ "$(sha256sum /usr/bin/bwrap)" = "$ubuntus" ] || die "Ubuntu's bwrap changed"
! /usr/bin/bwrap --ro-bind / / --unshare-all --unshare-user true || die "Ubuntu's bwrap runs"
! unshare -Urn ip link set lo up || die "unshare runs"
! sudo -u nobody $copy --ro-bind / / true || die "another user can run the copy"

# With the browser: the page renders through the copy with Chrome's own sandbox
# on, and every kind of its processes has its walls.
step "the gate runs a unit, and the escape tests pass"
CUTTLE_TEST_UBUNTU_LIMIT=1 go test -count=1 -v ./internal/ubuntutest | tee "$T/gate"
has "$T/gate" "--- PASS: TestGateRunsAUnitWithTheLimitOn"
bash "$(dirname "$0")/test-skips.sh" "$T/gate"
go test -count=1 -race -v ./internal/sandbox >"$T/escape" || { cat "$T/escape"; die "the escape tests"; }
grep -E '^(---|ok)' "$T/escape"
bash "$(dirname "$0")/test-skips.sh" "$T/escape"
has "$T/escape" "--- PASS: TestBwrapHardening"
for t in Refusals FilterWithChrome ShowsWithChrome RealNaut{ProcessKinds,Reach,OnlyThere,LiftStation}WithChrome; do
  has "$T/escape" "--- PASS: TestRender$t "
done

# The label goes along into the sandbox, so there only --disable-userns stops a
# namespace: the same command works without it. If the first two ever fail,
# the escape tests above passed for another reason. (-r, because Ubuntu's limit
# lets a program make the namespace and then refuses it the uid map.)
step "inside the copy's sandbox only --disable-userns stops user namespaces"
! unshare -Ur true || die "the limit doesn't stop this command outside"
label=$($copy --unshare-user --ro-bind / / cat /proc/self/attr/current)
echo "the label inside: $label"
[ "$label" = "cuttle-bwrap (unconfined)" ] || die "that isn't the copy's"
inside=(--unshare-user --unshare-pid --ro-bind / / --proc /proc unshare -Ur true)
ends 0 $copy "${inside[@]}"
ends 1 $copy --disable-userns "${inside[@]}"
has "$T/out" "unshare failed: No space left on device"

step "another cause isn't blamed on the limit or the profile"
namespaces=$(cat /proc/sys/user/max_user_namespaces)
sudo sysctl -q -w user.max_user_namespaces=0
refused "its error isn't the usual one for that"
hasnt "$T/out" "isn't loaded"
hasnt "$T/out" "sudo"
sudo sysctl -q -w user.max_user_namespaces="$namespaces"

step "a copy that differs: a warning, and it still runs"
sudo sh -c "printf x >>$copy"
works "differs from the installed /usr/bin/bwrap"
setup "$group"
works

step "a copy that others could have changed is refused"
sudo chown "$USER" $copy; refused "doesn't belong to root"
setup "$group"
sudo chmod 0777 $copy; refused "must be a file with the mode 0750"
setup "$group"
sudo chmod 0777 /opt/cuttle/libexec; refused "must be a directory that only root can write to"
sudo chmod 0755 /opt/cuttle/libexec

step "a copy that this user can't run"
sudo chgrp root $copy; refused "this user can't run $copy: only the group root can"
setup "$group"

step "a copy whose profile isn't loaded"
sudo apparmor_parser -R /etc/apparmor.d/cuttle-bwrap
refused "its AppArmor profile isn't loaded"
setup "$group"
works

step "undo"
setup --undo
! sudo grep '^cuttle-bwrap ' /sys/kernel/security/apparmor/profiles || die "the profile is still loaded"
[ ! -e /opt/cuttle ] && [ ! -e /etc/apparmor.d/cuttle-bwrap ] || die "something is left"
refused "$stock"
limit_on
echo; echo "all passed"
