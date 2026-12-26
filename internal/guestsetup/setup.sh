#!/bin/sh
# Cuttle's setup for a guest: a virtual machine with a fresh Ubuntu 24.04 that
# does nothing else than run `cuttle runner`. `cuttle guest-setup` prints this
# script. Read it, then run it in the guest, as the guest's own login:
#
#   ./cuttle guest-setup | cat > ~/guest-setup.sh
#   less ~/guest-setup.sh
#   sudo sh ~/guest-setup.sh KIND ADDRESS MODE [own-ca]
#
#   KIND     lima
#   ADDRESS  Cuttle's address for runners: https://<name>:8443
#   MODE     api-key, or subscription for your own Claude plan
#   own-ca   Cuttle's https certificate comes from a CA of your own (root.crt)
#
# It refuses a machine that isn't such a guest, before it changes anything. Run
# it again at any time: after a run that stopped, or with a newer cuttle.
#
# What it changes, in this order:
#   /etc/cuttle/guest                 a mark: this guest was made by this script
#   apt                               bubblewrap, git, curl, ca-certificates, unattended-upgrades
#   /etc/apt/apt.conf.d/52cuttle-guest   security updates each day, and a restart at 04:00 when one needs it
#   the account cuttle                no password, no sudo, a group of its own
#   /opt/cuttle/bin                   cuttle, claude and naut, root's
#   /opt/cuttle/libexec               the sandbox's copy of bubblewrap, and the script that makes it
#   /etc/apparmor.d/cuttle-bwrap      the profile of that copy
#   /etc/systemd/system/cuttle-bwrap-copy.*      makes the copy again when Ubuntu updates bubblewrap
#   /etc/systemd/user/cuttle-runner.service      the runner
# To take it away, delete the guest.
set -eu
PATH=/usr/sbin:/usr/bin:/sbin:/bin
LC_ALL=C
export PATH LC_ALL
umask 022

# The cuttle that printed this script. It is copied only if it is still the same.
cuttle_from=@CUTTLE_FROM@
cuttle_sum=@CUTTLE_SUM@

claude_version=@CLAUDE_VERSION@
claude_sum_amd64=@CLAUDE_SUM_AMD64@
claude_sum_arm64=@CLAUDE_SUM_ARM64@

# Go builds naut, and is deleted afterwards.
go_version=@GO_VERSION@
go_sum_amd64=@GO_SUM_AMD64@
go_sum_arm64=@GO_SUM_ARM64@

# The Nautilus that this cuttle was tested with.
naut_repo=@NAUT_REPO@
naut_commit=@NAUT_COMMIT@

mark=/etc/cuttle/guest
bin=/opt/cuttle/bin
lib=/opt/cuttle/libexec
work= # the directory for downloads, while there is one
updated= # 1 once this run has made a program new

say() { echo "cuttle guest setup: $*"; }
stop() { say "$*" >&2; exit 1; }
refuse() { stop "$* Nothing was changed."; }

usage() {
  echo "usage: sudo sh guest-setup.sh lima https://<name>:8443 api-key|subscription [own-ca]" >&2
  exit 2
}

# --- What it refuses. Nothing here changes anything. ---

check_args() {
  [ $# -ge 3 ] && [ $# -le 4 ] || usage
  kind=$1 server=$2 mode=$3 ca=${4:-}
  case $kind in
  lima) virt=apple ;;
  wsl) refuse "The setup for WSL is not finished in this version." ;;
  *) usage ;;
  esac
  case $server in https://?*) ;; *) usage ;; esac
  # It goes into the unit's text, where other characters could mean something.
  case ${server#https://} in *[!A-Za-z0-9.:-]*) refuse "The address may hold only a name and a port: https://<name>:8443." ;; esac
  case $mode in api-key | subscription) ;; *) usage ;; esac
  case $ca in '' | own-ca) ;; *) usage ;; esac
}

check_machine() {
  [ "$(id -u)" = 0 ] || refuse "Run this with sudo."
  [ -d /run/systemd/system ] || refuse "systemd doesn't run here."
  got=$(systemd-detect-virt --container || true)
  [ "$got" = none ] || refuse "This is a container ($got), and the runner needs a virtual machine."
  got=$(systemd-detect-virt --vm || true)
  [ "$got" = "$virt" ] || refuse "This is no $kind guest: systemd-detect-virt says \"$got\" here, not \"$virt\". This script is only for a virtual machine made for the runner."
  got=$(. /etc/os-release && echo "${ID:-} ${VERSION_ID:-}")
  [ "$got" = "ubuntu 24.04" ] || refuse "This is $got, and the setup is for ubuntu 24.04."
  arch=$(dpkg --print-architecture)
  case $arch in
  amd64) claude_arch=x64 claude_sum=$claude_sum_amd64 go_sum=$go_sum_amd64 ;;
  arm64) claude_arch=arm64 claude_sum=$claude_sum_arm64 go_sum=$go_sum_arm64 ;;
  *) refuse "There is no runner for $arch." ;;
  esac
}

# Whoever may talk to one of these can become root. (Ubuntu's own image has the
# commands lxd and lxc, which only offer to install LXD: they don't count.)
check_programs() {
  for p in docker dockerd containerd buildkitd podman crio incus incusd; do
    for d in /usr/local/sbin /usr/local/bin /usr/sbin /usr/bin /snap/bin; do
      [ ! -e "$d/$p" ] || refuse "$d/$p is here. A guest for the runner has no program for containers: make one without it (Lima: --containerd=none)."
    done
  done
  for d in /snap/lxd /snap/docker /var/lib/lxd; do
    [ ! -e "$d" ] || refuse "$d is here. A guest for the runner has no program for containers: make one without it."
  done
}

is_ours() { [ -f "$mark" ] && [ ! -L "$mark" ] && [ "$(stat -c %u "$mark")" = 0 ]; }

# A machine that somebody uses must not become a guest by mistake. So without
# our mark there may be only the login that runs this, with an empty home.
check_fresh() {
  if is_ours; then
    got=$(sed -n 's/^kind=//p' "$mark")
    [ "$got" = "$kind" ] || refuse "This guest was set up as \"$got\", not as $kind."
    return 0
  fi
  [ ! -e "$mark" ] && [ ! -L "$mark" ] || refuse "$mark is here, and isn't this script's."
  ! getent passwd cuttle >/dev/null || refuse "There is an account cuttle that this script didn't make."
  ! getent group cuttle >/dev/null || refuse "There is a group cuttle that this script didn't make."

  login=${SUDO_USER:-root}
  other=$(getent passwd | strangers "$login")
  [ -z "$other" ] || refuse "This machine isn't fresh: beside $login it has the account ${other% }. Make a new guest for the runner."
  login_home=$(getent passwd "$login" | cut -d: -f6)
  for h in /home/* /home/.[!.]*; do
    [ -d "$h" ] && [ ! -L "$h" ] && [ "$h" != "$login_home" ] && [ "$h" != /home/lost+found ] || continue
    refuse "This machine isn't fresh: it has $h. Make a new guest for the runner."
  done
  for f in "$login_home"/*; do
    [ -e "$f" ] || [ -L "$f" ] || continue
    case ${f##*/} in
    cuttle | cuttle-mcp | cuttle_*_linux_*.tar.gz | SHA256SUMS | LICENSE | NOTICE | THIRD_PARTY_LICENSES | guest-setup.sh) ;;
    *) refuse "This machine isn't fresh: it has $f. Make a new guest for the runner, or take away what isn't needed here." ;;
    esac
  done
}

# strangers LOGIN reads the user database and prints the accounts of other people.
# Lima gives its login the Mac's number, 501 for most, so a number alone says little.
strangers() {
  while IFS=: read -r name _ uid _ _ home shell; do
    case $name in root | nobody | "$1") continue ;; esac
    person=
    if [ "$uid" -ge 1000 ] && [ "$uid" -lt 60000 ] || [ "$uid" -gt 65535 ]; then person=1; fi
    case $home in /home/?*) [ ! -d "$home" ] || person=1 ;; esac
    case $shell in */nologin | */false | */sync) ;; *) person=1 ;; esac
    [ -z "$person" ] || printf '%s ' "$name"
  done
}

# The copy comes first and is what is checked, since others may write to the original.
check_cuttle() {
  [ -f "$cuttle_from" ] || refuse "$cuttle_from is gone. Print this script again with the cuttle that is to be installed."
  got=$(sha256sum <"$cuttle_from" | cut -d' ' -f1)
  [ "$got" = "$cuttle_sum" ] || refuse "$cuttle_from has changed since it printed this script. Print it again."
}

# --- The steps ---

tidy() { [ -z "$work" ] || rm -rf "$work"; }

# put FILE: its input becomes FILE, root's and 0644, in one step.
put() {
  cat >"$1.cuttle-new"
  chmod 0644 "$1.cuttle-new"
  mv -fT "$1.cuttle-new" "$1"
}

# program FILE NAME: a checked file in the work directory becomes a program, in one step.
program() {
  chown root:root "$1"
  chmod 0755 "$1"
  mv -fT "$1" "$bin/$2"
  updated=1
  say "$bin/$2 is new"
}

sum_is() { [ -f "$1" ] && [ "$(sha256sum <"$1" | cut -d' ' -f1)" = "$2" ]; }

# fetch URL SUM FILE
fetch() {
  say "getting $1"
  curl --proto '=https' --proto-redir '=https' --tlsv1.2 -fsSL --retry 3 --connect-timeout 30 -o "$3" "$1"
  sum_is "$3" "$2" || stop "what came from $1 isn't what it should be (another sha256), so it was thrown away"
}

root_dir() {
  [ -e "$1" ] || [ -L "$1" ] || mkdir -m 0755 "$1"
  if [ -L "$1" ] || ! [ -d "$1" ] || [ "$(stat -c %u "$1")" != 0 ] || [ -n "$(find "$1" -maxdepth 0 -perm /022)" ]; then
    stop "$1 must be a directory that only root can write to"
  fi
}

add_packages() {
  apt-get -q -y -o DPkg::Lock::Timeout=900 install --no-install-recommends bubblewrap git curl ca-certificates unattended-upgrades
}

install_packages() {
  export DEBIAN_FRONTEND=noninteractive
  # A guest that has just started gets its first updates now: wait for them.
  n=0
  until apt-get -q update; do
    n=$((n + 1))
    [ $n -lt 10 ] || stop "apt-get update doesn't work"
    sleep 15
  done
  # The second try is for a run that was cut off in the middle of dpkg's work.
  add_packages || { dpkg --configure -a; add_packages; }
  put /etc/apt/apt.conf.d/52cuttle-guest <<'CONF'
// Cuttle's guest: nobody signs in here to do updates.
APT::Periodic::Update-Package-Lists "1";
APT::Periodic::Unattended-Upgrade "1";
Unattended-Upgrade::Automatic-Reboot "true";
Unattended-Upgrade::Automatic-Reboot-WithUsers "true";
Unattended-Upgrade::Automatic-Reboot-Time "04:00";
CONF
}

make_account() {
  # Not adduser: Ubuntu's also puts the account into the group users.
  getent passwd cuttle >/dev/null || useradd -m -U -s /usr/sbin/nologin -c "Cuttle's runner" cuttle
  uid=$(id -u cuttle)
  [ "$uid" -ge 1000 ] && [ "$(id -G cuttle)" = "$(id -g cuttle)" ] && [ "$(id -Gn cuttle)" = cuttle ] ||
    stop "the account cuttle isn't as this script makes it: $(id cuttle). It must be in its own group only"
  loginctl enable-linger cuttle
}

install_programs() {
  rm -rf /opt/cuttle/setup.*
  work=$(mktemp -d /opt/cuttle/setup.XXXXXXXX)
  chmod 0711 "$work" # naut's build reads Go in it

  if ! sum_is "$bin/cuttle" "$cuttle_sum"; then
    cp -- "$cuttle_from" "$work/cuttle"
    sum_is "$work/cuttle" "$cuttle_sum" || stop "$cuttle_from has changed since it printed this script. Print it again"
    program "$work/cuttle" cuttle
  fi
  if ! sum_is "$bin/claude" "$claude_sum"; then
    fetch "https://downloads.claude.ai/claude-code-releases/$claude_version/linux-$claude_arch/claude" "$claude_sum" "$work/claude"
    program "$work/claude" claude
  fi
  have=
  [ ! -f "$lib/naut.built" ] || have=$(cat "$lib/naut.built")
  if ! { [ -f "$bin/naut" ] && [ "$have" = "$naut_commit $(sha256sum <"$bin/naut" | cut -d' ' -f1)" ]; }; then
    build_naut
  fi
  rm -rf "$work"
  work=
}

# Another program's source is built by an account that exists only meanwhile. It
# sees a /tmp of its own, writes nowhere else, and hands over naut by its output.
build_naut() {
  fetch "https://go.dev/dl/go$go_version.linux-$arch.tar.gz" "$go_sum" "$work/go.tgz"
  tar -C "$work" --no-same-owner -xzf "$work/go.tgz"
  say "building naut, which takes some minutes"
  systemd-run --quiet --pipe --wait --collect --expand-environment=no \
    -p DynamicUser=yes -p ProtectHome=yes -p PrivateDevices=yes -p CapabilityBoundingSet= -p RuntimeMaxSec=1800 -- \
    /bin/sh -c '
      set -eu
      cd "$(mktemp -d)"
      HOME=$PWD PATH=$1/go/bin:/usr/bin:/bin GOTOOLCHAIN=local CGO_ENABLED=0
      export HOME PATH GOTOOLCHAIN CGO_ENABLED
      git init -q src
      git -C src fetch -q --depth 1 "$2" "$3"
      [ "$(git -C src rev-parse FETCH_HEAD)" = "$3" ]
      git -C src checkout -q FETCH_HEAD
      cd src
      go build -o ../naut ./cmd/naut >&2
      cat ../naut' sh "$work" "$naut_repo" "$naut_commit" </dev/null >"$work/naut" || stop "naut can't be built"
  built=$(sha256sum <"$work/naut" | cut -d' ' -f1)
  program "$work/naut" naut
  echo "$naut_commit $built" | put "$lib/naut.built"
}

install_sandbox() {
  put "$lib/sandbox-setup.sh" <<'CUTTLE_SANDBOX_SETUP'
@SANDBOX_SETUP@
CUTTLE_SANDBOX_SETUP
  sh "$lib/sandbox-setup.sh" cuttle
  [ -x "$lib/cuttle-bwrap" ] || stop "the sandbox's setup made no copy of bubblewrap: is Ubuntu's limit on user namespaces missing here?"
  # Without this the copy would keep the old bugs when Ubuntu updates bubblewrap.
  put /etc/systemd/system/cuttle-bwrap-copy.service <<'UNIT'
[Unit]
Description=Cuttle's copy of bubblewrap, made again from Ubuntu's
[Service]
Type=oneshot
ExecStart=/bin/sh /opt/cuttle/libexec/sandbox-setup.sh cuttle
[Install]
WantedBy=multi-user.target
UNIT
  put /etc/systemd/system/cuttle-bwrap-copy.path <<'UNIT'
[Unit]
Description=Ubuntu's bubblewrap changes
[Path]
PathChanged=/usr/bin/bwrap
[Install]
WantedBy=paths.target
UNIT
  systemctl daemon-reload
  systemctl --quiet enable cuttle-bwrap-copy.service
  systemctl --quiet enable --now cuttle-bwrap-copy.path
}

# The last step: a run that stopped before it leaves no runner that takes requests.
install_runner() {
  conf=%h/.config/cuttle
  args="--guest=$kind --server $server --token-file $conf/runner-token"
  need="ConditionPathExists=$conf/runner-token"
  if [ "$ca" = own-ca ]; then
    args="$args --server-ca $conf/root.crt"
    need="$need
ConditionPathExists=$conf/root.crt"
  fi
  if [ "$mode" = subscription ]; then key=claude-token opt=--claude-token-file; else key=anthropic-key opt=--anthropic-key-file; fi
  put /etc/systemd/user/cuttle-runner.service <<UNIT
[Unit]
Description=Cuttle's runner
ConditionUser=cuttle
$need
ConditionPathExists=$conf/$key
StartLimitIntervalSec=0
[Service]
ExecStart=$bin/cuttle runner $args $opt $conf/$key --claude $bin/claude --claude-version $claude_version --naut $bin/naut --state %h/.local/state/cuttle-runner
NoNewPrivileges=yes
UMask=0077
Restart=always
RestartSec=60
# 3: Cuttle has another naut. 4: the agent can't start, or the token is refused. A person has to look.
RestartPreventExitStatus=3 4
[Install]
WantedBy=default.target
UNIT
  systemctl start "user@$uid.service"
  systemctl --user -M cuttle@ daemon-reload
  systemctl --quiet --global enable cuttle-runner.service
}

finish() {
  say "done."
  if systemctl --user -M cuttle@ --quiet is-active cuttle-runner.service; then
    if [ -n "$updated" ]; then
      # It checked claude and naut when it started, and starts them by their paths.
      echo "The runner still runs, and it NEEDS A RESTART: the update takes effect only then, and until then the old"
      echo "runner works with new programs that it hasn't checked. This ends a request that it works on:"
    else
      echo "The runner still runs as it was. To start it anew, which ends a request that it works on (needed if an"
      echo "earlier run of this script said so, or was cut off):"
    fi
    echo "  sudo systemctl --user -M cuttle@ restart cuttle-runner"
    return 0
  fi
  cat <<TEXT
Now the keys. On the computer that this guest runs on, for each of these files:

  limactl shell <guest> sudo -H -u cuttle sh -c 'umask 077; mkdir -p ~/.config/cuttle; cat > ~/.config/cuttle/<name>' < <file>

  <name>         <file>
  runner-token   what \`cuttle runner-token add --auth $mode\` made
TEXT
  if [ "$mode" = subscription ]; then
    echo "  claude-token   what \`claude setup-token\` printed"
  else
    echo "  anthropic-key  your Anthropic API key"
  fi
  [ "$ca" != own-ca ] || echo "  root.crt       the certificate of your CA"
  cat <<'TEXT'

Then start the runner, and look at what it says. From then on it starts with the guest.

  sudo systemctl --user -M cuttle@ start cuttle-runner
  sudo journalctl -f _SYSTEMD_USER_UNIT=cuttle-runner.service
TEXT
}

main() {
  check_args "$@"
  check_machine
  check_programs
  check_fresh
  check_cuttle

  exec 9>/run/cuttle-guest-setup.lock
  flock -n 9 || stop "another run of this script is at work"
  trap tidy EXIT
  trap 'exit 1' HUP INT TERM

  root_dir /etc/cuttle
  printf '# Made by `cuttle guest-setup`.\nkind=%s\n' "$kind" | put "$mark"
  install_packages
  make_account
  root_dir /opt
  root_dir /opt/cuttle
  root_dir "$bin"
  root_dir "$lib"
  install_programs
  install_sandbox
  install_runner
  finish
}

# Last, so a file that was cut short does nothing.
main "$@"
