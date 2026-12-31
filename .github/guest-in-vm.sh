#!/bin/bash
# What .github/guest-vm.sh does inside its virtual machine, as the machine's
# login, which has sudo. guest-in-vm.sh STEP. Never run it anywhere else.
set -euo pipefail
[ "$(cat /etc/cuttle-ci-vm 2>/dev/null)" = "a machine to throw away" ] || { echo "only for CI's virtual machine" >&2; exit 1; }
S=~/guest-setup.sh
url=https://cuttle.test:8443
unit=/etc/systemd/user/cuttle-runner.service

die() { echo "FAIL: $*" >&2; exit 1; }
step() { echo; echo "== $*"; }
user() { sudo systemctl --user -M cuttle@ "$@"; }
prop() { user show -p "$1" --value cuttle-runner; }
log() { sudo journalctl -q -o cat _SYSTEMD_USER_UNIT=cuttle-runner.service "$@"; }
until_true() { # SECONDS WHAT COMMAND...
  local n=$1 what=$2; shift 2
  for _ in $(seq "$n"); do "$@" && return 0; sleep 1; done
  user status cuttle-runner --no-pager || true
  log | tail -n 20
  die "not within $n s: $what"
}
untouched() {
  local p
  for p in /etc/cuttle /opt/cuttle /etc/apt/apt.conf.d/52cuttle-guest $unit /var/lib/systemd/linger/cuttle /run/cuttle-guest-setup.lock /usr/bin/bwrap \
    /etc/modprobe.d/cuttle-no-vsock.conf /etc/apt/preferences.d/cuttle-guest /etc/systemd/resolved.conf.d /etc/systemd/system/cuttle-egress.service /etc/cron.deny \
    /etc/ssh/sshd_config.d/20-cuttle-guest.conf; do
    [ ! -e "$p" ] || die "it refused, and $p is there"
  done
}
# no TEXT ARGUMENT...: the script refuses with TEXT, and changes nothing.
no() {
  local want=$1 out code=0; shift
  out=$(${SUDO:-sudo} sh "$S" "$@" 2>&1) || code=$?
  [ "$code" != 0 ] || die "it ran with: $*"
  grep -qF -- "$want" <<<"$out" || die "no \"$want\" in: $out"
  [ $code = 2 ] || grep -qF "Nothing was changed." <<<"$out" || die "it doesn't say that nothing was changed: $out"
  untouched
  echo "refused: $(tail -n 1 <<<"$out")"
}
ok=(lima "$url" api-key own-ca)

refusals() {
  step "what this is: $(uname -r), $(systemd-detect-virt --vm), $(id)"
  step "arguments"
  no usage
  no usage lima
  no usage lima "$url"
  no usage lima "$url" oauth
  no usage lima "$url" api-key other
  no usage lima "$url" api-key own-ca more
  no usage vm "$url" api-key
  no usage lima http://cuttle.test api-key
  no usage lima https:// api-key
  no usage wsl "$url" api-key
  no "only a name and a port" lima 'https://cuttle.test:8443/%h' api-key
  no "only a name and a port" lima 'https://cuttle.test --fake-agent=x' api-key
  no "only a name and a port" lima $'https://cuttle.test\nExecStartPre=/bin/x' api-key
  ! sh "$S" "${ok[@]}" >/tmp/out 2>&1 || die "it ran without sudo"
  grep -qF "Run this with sudo" /tmp/out; untouched

  step "another kind of machine"
  echo docker | sudo tee /run/systemd/container >/dev/null
  no "This is a container (docker)" "${ok[@]}"
  sudo rm /run/systemd/container
  sed 's/^VERSION_ID=.*/VERSION_ID="26.04"/' /etc/os-release >/tmp/os-release
  sudo mount --bind /tmp/os-release /usr/lib/os-release
  no "This is ubuntu 26.04" "${ok[@]}"
  sudo umount /usr/lib/os-release

  step "programs for containers"
  for p in /usr/local/bin/containerd /usr/bin/docker /usr/bin/podman; do
    sudo touch $p; no "$p is here" "${ok[@]}"; sudo rm $p
  done
  sudo mkdir -p /snap/lxd; no "/snap/lxd is here" "${ok[@]}"; sudo rmdir /snap/lxd

  step "a machine that somebody uses"
  sudo useradd -M -N -s /usr/sbin/nologin anna
  no "it has the account anna." "${ok[@]}"; sudo userdel anna
  sudo useradd -m -u 502 -s /usr/sbin/nologin ben
  no "it has the account ben." "${ok[@]}"; sudo userdel -r ben 2>/dev/null
  sudo useradd -r -M -N -s /bin/bash carl
  no "it has the account carl." "${ok[@]}"; sudo userdel carl
  sudo useradd -M -N -u 200500 -s /usr/sbin/nologin dora
  no "it has the account dora." "${ok[@]}"; sudo userdel dora
  sudo mkdir /home/eve; no "it has /home/eve." "${ok[@]}"; sudo rmdir /home/eve
  touch ~/thesis.txt; no "it has $HOME/thesis.txt." "${ok[@]}"; rm ~/thesis.txt
  ln -s /nowhere ~/link; no "it has $HOME/link." "${ok[@]}"; rm ~/link

  step "somebody else's cuttle"
  sudo useradd -m cuttle; no "There is an account cuttle" "${ok[@]}"; sudo userdel -r cuttle 2>/dev/null
  sudo groupadd cuttle; no "There is a group cuttle" "${ok[@]}"; sudo groupdel cuttle

  step "another cuttle than the one that printed it"
  cp ~/cuttle /tmp/cuttle; echo x >>~/cuttle
  no "has changed since it printed this script" "${ok[@]}"
  rm ~/cuttle; no "is gone" "${ok[@]}"
  cp /tmp/cuttle ~/cuttle
}

# Cut off while it downloads, with no chance to tidy up.
killed() {
  step "a run that is killed"
  sudo sh "$S" "${ok[@]}" >/tmp/killed 2>&1 &
  local n
  for n in $(seq 600); do
    sudo sh -c 'ls /opt/cuttle/setup.*/claude' >/dev/null 2>&1 && break
    sleep 0.2
  done
  sudo pkill -9 -f 'guest-setup[.]sh' || die "it had ended: $(cat /tmp/killed)"
  sudo pkill -9 -x curl || true
  wait || true
  tail -n 2 /tmp/killed
  [ -e /etc/cuttle/guest ] && sudo sh -c 'ls -d /opt/cuttle/setup.*' || die "it was killed too early to show anything"
  [ ! -e $unit ] || die "it left the runner's unit"
  no_kind=$(sudo sh "$S" wsl "$url" api-key 2>&1) && die "another kind ran" || echo "$no_kind"
}

sums() { sudo sh -c 'cd /opt/cuttle && find . -type f | sort | xargs sha256sum; stat -c "%i %n" bin/*'; }
owned() { [ "$(sudo stat -c '%U:%G %a' "$2")" = "$1" ] || die "$2 is $(sudo stat -c '%U:%G %a' "$2"), not $1"; }

setup() {
  step "the setup"
  sudo sh "$S" "${ok[@]}" | tee /tmp/out
  grep -qF "sudo systemctl --user -M cuttle@ start cuttle-runner" /tmp/out || die "it doesn't say how to start"
  [ -z "$(sudo sh -c 'ls -d /opt/cuttle/setup.* 2>/dev/null')" ] || die "it left its downloads"
  for f in /etc/cuttle /opt/cuttle /opt/cuttle/bin /opt/cuttle/libexec /opt/cuttle/bin/{cuttle,claude,naut}; do owned "root:root 755" $f; done
  for f in /etc/cuttle/guest $unit /etc/apt/apt.conf.d/52cuttle-guest /opt/cuttle/libexec/sandbox-setup.sh; do owned "root:root 644" $f; done
  owned "root:cuttle 750" /opt/cuttle/libexec/cuttle-bwrap
  cmp ~/cuttle /opt/cuttle/bin/cuttle
  /opt/cuttle/bin/claude --version
  /opt/cuttle/bin/naut version
  [ ! -e /usr/local/go ] || die "Go is still here"
  id cuttle
  [ "$(id -Gn cuttle)" = cuttle ] || die "groups"
  [ "$(sudo passwd -S cuttle | cut -d' ' -f2)" = L ] || die "the account has a password"
  sudo -l -U cuttle | grep -F "is not allowed to run sudo" || die "sudo"
  [ "$(getent passwd cuttle | cut -d: -f7)" = /usr/sbin/nologin ] || die "the account has a shell"
  [ -e /var/lib/systemd/linger/cuttle ] || die "no linger"
  # One at a time: with two names it is enough for is-enabled that one of them is.
  for f in service path; do systemctl is-enabled cuttle-bwrap-copy.$f || die "cuttle-bwrap-copy.$f isn't enabled"; done
  systemd-analyze verify --user $unit
  apt-config dump | grep -E '^Unattended-Upgrade::Automatic-Reboot|^APT::Periodic::(Unattended-Upgrade|Update-Package-Lists) '
  [ "$(apt-config dump | grep -c -E '^Unattended-Upgrade::Automatic-Reboot(-WithUsers)? "true";$')" = 2 ] || die "no restart after an update"

  step "without the keys nothing starts"
  user start cuttle-runner
  [ "$(prop ActiveState) $(prop ConditionResult) $(prop NRestarts)" = "inactive no 0" ] || die "$(user status cuttle-runner --no-pager)"

  step "again: nothing is new"
  sums >/tmp/before
  sudo sh "$S" "${ok[@]}" >/tmp/out
  ! grep -E 'is new|getting|building' /tmp/out || die "it did work again"
  sums >/tmp/after; diff /tmp/before /tmp/after
}

# The checks of the runner's own account, by the program that has them.
rootless() {
  sudo systemd-run --user -M cuttle@ --quiet --pipe --wait --collect -p NoNewPrivileges=yes --setenv=CUTTLE_TEST_GUEST=1 \
    /opt/guest.test -test.count=1 -test.v -test.run '^TestGuestFromTheSetup$' >/tmp/out 2>&1
}
account() {
  step "the runner's checks of its account and disk"
  sudo install -m 0755 /tmp/ci/guest.test /opt/guest.test
  rootless || { cat /tmp/out; die "a check"; }
  grep -F -- "--- PASS: TestGuestFromTheSetup" /tmp/out || die "it didn't run"
  step "they see a rule of sudo, and a second group"
  echo 'cuttle ALL=(ALL) NOPASSWD: /bin/true' | sudo tee /etc/sudoers.d/ci >/dev/null
  ! rootless || die "a rule of sudo passes"
  grep -F "can use sudo without a password" /tmp/out || { cat /tmp/out; die "another reason"; }
  sudo rm /etc/sudoers.d/ci
  sudo usermod -aG users cuttle
  ! rootless || die "a second group passes"
  grep -F "beside its own" /tmp/out || { cat /tmp/out; die "another reason"; }
  ! sudo sh "$S" "${ok[@]}" >/tmp/out 2>&1 || die "the setup takes the account"
  grep -F "It must be in its own group only" /tmp/out || { cat /tmp/out; die "another reason"; }
  sudo gpasswd -d cuttle users
}

# stops TEXT [SCRIPT]: a run on a guest that is set up stops with TEXT.
stops() {
  ! sudo sh "${2:-$S}" "${ok[@]}" >/tmp/out 2>&1 || die "it ran, without: $1"
  grep -F -- "$1" /tmp/out || { cat /tmp/out; die "another reason than: $1"; }
}
guards() {
  step "a download that isn't what it should be"
  sudo rm /opt/cuttle/bin/claude
  sed -E 's/^(claude_sum_amd64=).*/\1'"$(printf %064d 0)/" $S >/tmp/other-sum.sh
  ! cmp -s $S /tmp/other-sum.sh || die "no sum to change"
  stops "isn't what it should be" /tmp/other-sum.sh
  [ ! -e /opt/cuttle/bin/claude ] || die "it was installed"
  [ -z "$(sudo sh -c 'ls -d /opt/cuttle/setup.* 2>/dev/null')" ] || die "it was kept"

  step "two runs at once"
  ! sudo flock /run/cuttle-guest-setup.lock sh "$S" "${ok[@]}" >/tmp/out 2>&1 || die "both ran"
  grep -F "another run of this script is at work" /tmp/out || { cat /tmp/out; die "another reason"; }

  step "a folder that others can write to, and a mark that isn't root's"
  sudo chmod o+w /opt/cuttle/bin; stops "cuttle guest setup: /opt/cuttle/bin must be a directory that only root can write to"; sudo chmod o-w /opt/cuttle/bin
  sudo chown cuttle /opt/cuttle/libexec; stops "cuttle guest setup: /opt/cuttle/libexec must be"; sudo chown root /opt/cuttle/libexec
  sudo chown cuttle /etc/cuttle/guest; stops "isn't this script's. Nothing was changed."; sudo chown root /etc/cuttle/guest
  sudo sh "$S" "${ok[@]}" | grep -F "bin/claude is new"
}

copy() {
  step "bubblewrap is updated, and so is its copy"
  echo x | sudo tee -a /opt/cuttle/libexec/cuttle-bwrap >/dev/null
  ! sudo cmp -s /usr/bin/bwrap /opt/cuttle/libexec/cuttle-bwrap || die "they are the same"
  sudo apt-get -qq -o DPkg::Lock::Timeout=600 install --reinstall bubblewrap
  until_true 30 "the copy is Ubuntu's again" sudo cmp -s /usr/bin/bwrap /opt/cuttle/libexec/cuttle-bwrap
  owned "root:cuttle 750" /opt/cuttle/libexec/cuttle-bwrap
}

# A line of the unit's own that isn't there otherwise. Never the program's: what
# it does with an exit code is what this shows.
dropin() { sudo mkdir -p $unit.d; sudo tee $unit.d/ci.conf >/dev/null; user daemon-reload; }
ended() { [ "$(prop ActiveState)" != activating ] && [ "$(prop ExecMainStatus)" = "$1" ] && [ "$(prop NRestarts)" = 0 ]; }
restarted() { [ "$(prop NRestarts)" -ge 2 ]; }

starts() {
  step "with one of its files missing the runner doesn't start"
  local f
  for f in runner-token anthropic-key root.crt; do
    sudo sh -c "cd ~cuttle/.config/cuttle && mv $f away"
    user start cuttle-runner
    [ "$(prop ActiveState) $(prop ConditionResult)" = "inactive no" ] || die "it starts without $f"
    sudo sh -c "cd ~cuttle/.config/cuttle && mv away $f"
  done

  step "another account with the same files doesn't run it"
  mkdir -p ~/.config/cuttle; touch ~/.config/cuttle/{runner-token,anthropic-key,root.crt}
  systemctl --user daemon-reload
  systemctl --user start cuttle-runner
  f=$(systemctl --user show -p ActiveState -p ConditionResult --value cuttle-runner | sort | xargs)
  [ "$f" = "inactive no" ] || die "$(id -un) runs it: $f"
  rm -r ~/.config/cuttle

  step "with its keys the runner starts, and refuses to work: a Mac's guest isn't ready"
  user start cuttle-runner
  until_true 30 "exit code 5" sh -c "sudo systemctl --user -M cuttle@ show -p ExecMainStatus --value cuttle-runner | grep -qx 5"
  log | tail -n 2
  log | grep -qF -- "--guest=lima isn't ready: " || die "it ended for another reason"
  user stop cuttle-runner
  user reset-failed cuttle-runner 2>/dev/null || true

  step "with the switch for this test its checks pass: it stays, and asks Cuttle for a request"
  sed -n 's/ --guest=lima/& --guest-untried/; /^ExecStart=/{s/^/[Service]\nExecStart=\n/;p}' $unit | dropin
  grep -qF -- " --guest-untried " $unit.d/ci.conf || die "the switch isn't there"
  cat /proc/self/mountinfo
  user start cuttle-runner
  until_true 60 "the runner is taking" taking
  sleep 15 # the checks come after that line, and take a second or two
  log | tail -n 3
  log | grep -qF "WARNING: --guest-untried: " || die "it doesn't say that it is untried"
  ! log | grep -F -- "--guest=lima: " || die "a check fails"
  [ "$(prop ActiveState) $(prop NRestarts)" = "active 0" ] || die "it doesn't stay: $(prop ActiveState) $(prop NRestarts)"

  # It looks again before each take, and Cuttle lets one wait less than a minute.
  step "something is mounted while it runs: it takes nothing more, and is started again after a minute"
  sudo mkdir /mnt/ci
  sudo mount -t tmpfs ci /mnt/ci
  until_true 90 "exit code 5" sh -c "sudo systemctl --user -M cuttle@ show -p ExecMainStatus --value cuttle-runner | grep -qx 5"
  log | tail -n 2
  log | grep -F -- "--guest=lima: " | grep -qF '"/mnt/ci" (tmpfs) is mounted here' || die "it ended for another reason"
  [ "$(prop RestartUSec) $(prop SubState)" = "1min auto-restart" ] || die "$(prop RestartUSec) $(prop SubState)"
  user stop cuttle-runner
  sudo umount /mnt/ci
  sudo rmdir /mnt/ci

  # Not Lima's, but the kernel gives it the same name.
  step "a program with the name of Lima's agent runs: the runner refuses"
  cp /bin/sleep /tmp/lima-guestagent
  /tmp/lima-guestagent 300 &
  local agent=$!
  user reset-failed cuttle-runner 2>/dev/null || true
  user start cuttle-runner
  until_true 60 "exit code 5" sh -c "sudo systemctl --user -M cuttle@ show -p ExecMainStatus --value cuttle-runner | grep -qx 5"
  log | tail -n 2
  log | grep -F -- "--guest=lima: " | grep -qF "(lima-guestagent) runs here" || die "it ended for another reason"
  user stop cuttle-runner
  kill $agent
  rm /tmp/lima-guestagent

  step "which exit codes start it again"
  for code in 1 2 5 3 4; do
    printf '[Service]\nExecStart=\nExecStart=/bin/sh -c "exit %s"\nRestartSec=1\n' $code | dropin
    user reset-failed cuttle-runner 2>/dev/null || true
    user start cuttle-runner
    case $code in
    3 | 4)
      sleep 5
      ended $code || die "after $code: $(prop ActiveState) $(prop ExecMainStatus) $(prop NRestarts)"
      echo "$code: it stays down"
      ;;
    *) until_true 20 "a restart after $code" restarted; echo "$code: it starts again" ;;
    esac
    user stop cuttle-runner
  done

  step "the setup again, while the runner works: it isn't cut off"
  printf '[Service]\nExecStart=\nExecStart=/bin/sleep 600\n' | dropin
  user start cuttle-runner
  local pid; pid=$(prop MainPID)
  sudo sh "$S" "${ok[@]}" >/tmp/out
  grep -F "still runs as it was" /tmp/out || { cat /tmp/out; die "it doesn't say so"; }
  ! grep -F "NEEDS A RESTART" /tmp/out || die "nothing is new, and it wants a restart"
  [ "$pid" != 0 ] && [ "$(prop MainPID)" = "$pid" ] || die "it was $pid and is $(prop MainPID)"

  step "again, with two programs changed (guards has one that is gone): the runner needs a restart, and a person does it"
  sums >/tmp/before
  echo x | sudo tee -a /opt/cuttle/bin/claude /opt/cuttle/bin/cuttle >/dev/null
  sudo sh "$S" "${ok[@]}" >/tmp/out
  for f in claude cuttle; do grep -F "bin/$f is new" /tmp/out || { cat /tmp/out; die "$f isn't new"; }; done
  sums | grep -v '^[0-9]* bin/' >/tmp/after; diff <(grep -v '^[0-9]* bin/' /tmp/before) /tmp/after
  grep -F "NEEDS A RESTART" /tmp/out || { cat /tmp/out; die "it doesn't say that the restart is needed"; }
  ! grep -F "still runs as it was" /tmp/out || die "it says both"
  grep -F "sudo systemctl --user -M cuttle@ restart cuttle-runner" /tmp/out || die "it doesn't say how"
  [ "$(prop MainPID)" = "$pid" ] || die "it was $pid and is $(prop MainPID)"
  user stop cuttle-runner
  sudo rm $unit.d/ci.conf
  user daemon-reload
}

# Before the second start of this machine, in which it isn't an Apple one.
unguarded() {
  sed -n 's/ --guest=lima//; /^ExecStart=/{s/^/[Service]\nExecStart=\n/;p}' $unit | dropin
  cat $unit.d/ci.conf
  grep -q -- '--guest' $unit.d/ci.conf && die "--guest is still there"
  user is-enabled cuttle-runner
}

taking() { [ "$(prop ActiveState)" = active ] && log -b | grep -qF "taking from $url"; }
booted() {
  step "after a restart of the machine the runner runs, with nobody signed in"
  until_true 90 "the runner is taking" taking
  sleep 5
  log -b | tail -n 5
  ! log -b | grep -E "retrying|WARNING|unsandboxed" || die "it doesn't reach Cuttle, or warns"
  [ "$(prop NRestarts)" = 0 ] || die "it started more than once"
  pid=$(prop MainPID)
  sudo grep -E '^(NoNewPrivs|Uid|Groups|CapEff)' "/proc/$pid/status"
  sudo grep -qx "NoNewPrivs:	1" "/proc/$pid/status" || die "no_new_privs isn't on"
  sudo grep -qx "Umask:	0077" "/proc/$pid/status" || die "others can read what it writes: $(sudo grep Umask "/proc/$pid/status")"

  step "a script plays the agent from here on"
  sudo install -m 0755 /tmp/ci/fake-agent.sh /opt/fake-agent.sh
  sed -nE 's# --guest=lima##; s# --anthropic-key-file [^ ]+ --claude [^ ]+ --claude-version [^ ]+# --fake-agent /opt/fake-agent.sh#; /^ExecStart=/{s/^/[Service]\nExecStart=\n/;p}' $unit | dropin
  grep -F -- "--fake-agent" $unit.d/ci.conf
  user restart cuttle-runner
  until_true 60 "the runner with a script" sh -c "sudo journalctl -q -b -o cat _SYSTEMD_USER_UNIT=cuttle-runner.service | grep -qF 'cuttle runner: fake '"
}

revoked() {
  step "a revoked token: the runner ends, and stays down"
  until_true 90 "exit code 4" ended 4
  log -b | tail -n 2
  sleep 62
  ended 4 || die "it was started again"
}

. "$(dirname "$0")/guest-hyperv-in-vm.sh"
"$@"
echo "ok: $*"
