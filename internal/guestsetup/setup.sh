#!/bin/sh
# Cuttle's setup for a guest: a virtual machine with a fresh Ubuntu 24.04 that
# does nothing else than run `cuttle runner`. `cuttle guest-setup` prints this
# script. Read it, then run it in the guest, as the guest's own login:
#
#   ./cuttle guest-setup | cat > ~/guest-setup.sh
#   less ~/guest-setup.sh
#   sudo sh ~/guest-setup.sh lima ADDRESS MODE [own-ca]
#   sudo sh ~/guest-setup.sh hyperv ADDRESS MODE CUTTLE_IP RESOLVER [own-ca]
#
#   lima, hyperv   what the guest runs on: a Mac (not ready: the runner refuses to start there), or Windows with Hyper-V
#   ADDRESS    Cuttle's address for runners: https://<name>:8443
#   MODE       api-key, or subscription for your own Claude plan
#   CUTTLE_IP  the IPv4 address behind that name: the guest's firewall needs it
#   RESOLVER   the IPv4 address of the DNS server that the guest asks
#   own-ca     Cuttle's https certificate comes from a CA of your own (root.crt)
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
# And on Hyper-V, before the account:
#   /etc/modprobe.d/cuttle-no-vsock.conf   no sockets to the Windows host, and none that the firewall can't tell the
#                                     owner of; then the initramfs. The first run may end here and ask for a restart
#   /etc/apt/preferences.d/cuttle-guest   root's programs that could fetch something for the runner stay out
#   /etc/hosts, /etc/systemd/resolved.conf.d/50-cuttle.conf   Cuttle's name, and the DNS server
#   /etc/subuid, /etc/subgid          the account's lines go
#   /etc/cron.deny, /etc/at.deny      a line for the account: their jobs would start without the firewall's rules
#   /etc/cuttle/egress.nft, /etc/cuttle/egress-check.sh   the guest's firewall: what the account may reach, and that
#                                     from outside only the PC comes in, by ssh
#   /etc/systemd/system/cuttle-egress.service, user@<number>.service.d   without it systemd starts nothing of the account
#   nftables.service                  masked: it would empty that firewall
#   /etc/ssh/sshd_config.d/20-cuttle-guest.conf   ssh lets everybody in as before, but not the account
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
rules=/etc/cuttle/egress.nft
bin=/opt/cuttle/bin
lib=/opt/cuttle/libexec
work= # the directory for downloads, while there is one
updated= # 1 once this run has made a program new

say() { echo "cuttle guest setup: $*"; }
stop() { say "$*" >&2; exit 1; }
refuse() { stop "$* Nothing was changed."; }

usage() {
  echo "usage: sudo sh guest-setup.sh lima https://<name>:8443 api-key|subscription [own-ca]" >&2
  echo "         (on a Mac. Not ready: the runner refuses to start there)" >&2
  echo "       sudo sh guest-setup.sh hyperv https://<name>:8443 api-key|subscription <Cuttle's IPv4 address> <DNS server's IPv4 address> [own-ca]" >&2
  exit 2
}

# --- What it refuses. Nothing here changes anything. ---

check_args() {
  [ $# -ge 3 ] || usage
  kind=$1 server=$2 mode=$3
  shift 3
  case $kind in
  lima) virt=apple ;;
  hyperv) virt=microsoft ;;
  *) usage ;;
  esac
  if [ "$kind" = hyperv ]; then
    [ $# -ge 2 ] || usage
    cuttle_ip=$1 resolver=$2
    shift 2
  fi
  [ $# -le 1 ] || usage
  ca=${1:-}
  case $server in https://?*) ;; *) usage ;; esac
  # It goes into the unit's text, where other characters could mean something.
  case ${server#https://} in *[!A-Za-z0-9.:-]*) refuse "The address may hold only a name and a port: https://<name>:8443." ;; esac
  case $mode in api-key | subscription) ;; *) usage ;; esac
  case $ca in '' | own-ca) ;; *) usage ;; esac
  [ "$kind" != hyperv ] || check_network
}

# is_ipv4 TEXT: one address of one machine, in the usual form. It goes into the
# firewall's rules, where other characters could mean something.
is_ipv4() (
  case $1 in '' | *[!0-9.]* | .* | *. | *..*) exit 1 ;; esac
  IFS=.
  set -- $1
  [ $# = 4 ] || exit 1
  for n in "$@"; do
    case $n in 0?* | ????*) exit 1 ;; esac
    [ "$n" -le 255 ] || exit 1
  done
  [ "$1" != 0 ] && [ "$1" != 127 ] && [ "$1" -lt 224 ]
)

check_network() {
  is_ipv4 "$cuttle_ip" || refuse "Cuttle's address must be the IPv4 address of one machine, such as 192.0.2.7, and not this guest."
  is_ipv4 "$resolver" || refuse "The DNS server must be the IPv4 address of one machine, such as 192.0.2.1, and not this guest."
  name=${server#https://}
  port=443
  case $name in *:*) port=${name#*:} name=${name%%:*} ;; esac
  case $port in '' | *[!0-9]* | 0* | ??????*) refuse "\"$port\" is no port: https://<name>:8443." ;; esac
  [ "$port" -le 65535 ] || refuse "\"$port\" is no port: https://<name>:8443."
  case $name in '' | [!A-Za-z0-9]* | *[!A-Za-z0-9] | *..* | [Ll][Oo][Cc][Aa][Ll][Hh][Oo][Ss][Tt]) refuse "\"$name\" is no name for Cuttle." ;; esac
  case $name in *[!0-9.]*) ;; *) [ "$name" = "$cuttle_ip" ] || refuse "Cuttle's address is $cuttle_ip in one place and $name in the other." ;; esac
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

# Root's programs that fetch or mount something when any account asks, those that
# give an account further numbers, and those by which Windows reads and writes here.
unwanted="snapd packagekit fwupd modemmanager udisks2 open-vm-tools lxd-installer multipath-tools open-iscsi fuse3 uidmap linux-cloud-tools-common"

check_hyperv() {
  [ -n "${SUDO_USER:-}" ] && [ "$SUDO_USER" != root ] || refuse "Run this with sudo as the guest's own login, not as root: the firewall lets that login out."
  admin_uid=$(id -u "$SUDO_USER") || refuse "There is no account $SUDO_USER."
  here=
  for p in $unwanted; do
    got=$(dpkg-query -W -f '${db:Status-Status}' "$p" 2>/dev/null || true)
    case $got in '' | not-installed | config-files) ;; *) here="$here $p" ;; esac
  done
  [ -z "$here" ] || refuse "A guest for the runner on Hyper-V has none of these packages, by which the runner's account could get out or become another:$here. Take them out: sudo apt-get purge$here"
  for d in /usr/local/sbin /usr/local/bin /usr/sbin /usr/bin; do
    for p in newuidmap newgidmap; do
      [ ! -e "$d/$p" ] || refuse "$d/$p is here, which gives an account further numbers. Take it out."
    done
  done
  check_way_in
  [ ! -e /usr/bin/cloud-init ] || [ -e /etc/cloud/cloud-init.disabled ] ||
    refuse "cloud-init is on: a disk that somebody attaches later could change this guest. Turn it off: sudo touch /etc/cloud/cloud-init.disabled"
  # Where there is such a list of who may, the list of who may not isn't read.
  for f in /etc/cron.allow /etc/at.allow; do
    [ ! -e $f ] || ! grep -q '^[[:space:]]*cuttle[[:space:]]*$' $f || refuse "$f lets the account cuttle have jobs, which would start without the guest's firewall. Take its line out."
  done
  # Another address for Cuttle's name, in a line that isn't ours.
  got=$(awk -v name="$name" -v ip="$cuttle_ip" '/# cuttle guest-setup$/ { next } { sub(/#.*/, "") }
    { for (i = 2; i <= NF; i++) if (tolower($i) == tolower(name) && $1 != ip) print $1 }' /etc/hosts | head -n 1)
  [ -z "$got" ] || refuse "/etc/hosts has $got for $name, not $cuttle_ip."
}

# The way out of this guest is the PC that it runs on, and the only one that the firewall lets in.
check_way_in() {
  host=$(ip -4 route show default | ways_out)
  is_ipv4 "$host" || refuse "This guest must have one way out, by IPv4, which is the PC that it runs on. Its default routes go to: ${host:-nothing}."
  got=$(ss -Htn state established 'sport = :22' | other_logins)
  [ -z "$got" ] || refuse "Somebody is signed in here by ssh from$got, and the guest's firewall would cut that off: it lets in ssh only from the guest's default gateway, $host. That must be the PC that the guest runs on, as cuttle-hyperv.ps1 makes it. Run this by ssh from $host, or in the machine's own window."
}

# ways_out reads the default routes and prints each gateway once.
ways_out() { sed -n 's/^default via \([^ ]*\).*/\1/p' | sort -u | xargs; }

# other_logins reads what ss prints of ssh's connections, and prints who isn't the PC or this guest itself.
other_logins() {
  awk -v host="$host" '
    { p = $NF; sub(/:[0-9]*$/, "", p); gsub(/^\[|\]$/, "", p); sub(/^::ffff:/, "", p) }
    p != "" && p != host && p != "::1" && p !~ /^127\./ && !seen[p]++ { printf " %s", p }'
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

# After a reload of systemd's units its login service can be silent for many
# seconds (14 s each in one guest on Hyper-V), and what asks it meanwhile fails.
wait_for_logins() {
  n=0
  until said=$(loginctl list-users 2>&1 >/dev/null); do
    n=$((n + 1))
    [ $n -lt 5 ] || stop "systemd-logind doesn't answer ($said). Restart the guest, then run this script again"
    sleep 1
  done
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
  apt-get -q -y -o DPkg::Lock::Timeout=900 install --no-install-recommends bubblewrap git curl ca-certificates unattended-upgrades $more_packages
}

# The kernel loads these when any account asks for such a socket. vsock is the way
# to the Windows host, and the others stand on it. What pppox and those on it send
# is no IP, so the firewall never sees it, and only this stops it. Nor is what those
# from appletalk on send: they need a device that a guest doesn't have, and are out
# so that the account can't call their code in the kernel. The packets of
# smc, rxrpc and rds are the kernel's own, so the firewall can't tell whose they
# are. It refuses those that open a connection, and lets in none from outside: there
# this is a second line. A module that is loaded already stays, so then the guest
# must start anew, before there is an account that could use it.
block_modules() {
  conf=/etc/modprobe.d/cuttle-no-vsock.conf
  modules="vsock hv_sock vsock_loopback vsock_diag vhost_vsock vmw_vsock_vmci_transport vmw_vmci vmw_vsock_virtio_transport vmw_vsock_virtio_transport_common smc smc_diag rxrpc pppox pppoe pptp l2tp_ppp rds rds_tcp rds_rdma appletalk atm can can_raw can_bcm can_isotp can_j1939 can_gw bluetooth nfc qrtr"
  for m in $modules; do echo "install $m /bin/false"; done | put $conf
  # The first modules come from the initramfs, which has a copy of that file.
  sum=$(sha256sum <$conf)
  if [ "$(cat /etc/cuttle/initramfs 2>/dev/null)" != "$sum" ]; then
    update-initramfs -u -k all
    echo "$sum" | put /etc/cuttle/initramfs
  fi
  for m in $modules; do
    if grep -q "^$m " /proc/modules; then
      say "RESTART THIS GUEST, then run the same line again. The kernel has loaded $m, which must not be there, and only a restart takes it away. This run did nothing else yet."
      exit 3
    fi
  done
}

# Cuttle's name needs no DNS server, and the guest asks one for the rest.
name_cuttle() {
  { grep -v '# cuttle guest-setup$' /etc/hosts || true
    [ "$name" = "$cuttle_ip" ] || echo "$cuttle_ip $name # cuttle guest-setup"
  } >/etc/cuttle/hosts
  cmp -s /etc/cuttle/hosts /etc/hosts || put /etc/hosts </etc/cuttle/hosts
  rm /etc/cuttle/hosts
  mkdir -p /etc/systemd/resolved.conf.d
  put /etc/systemd/resolved.conf.d/50-cuttle.conf <<CONF
[Resolve]
DNS=$resolver
Domains=~.
LLMNR=no
MulticastDNS=no
CONF
  # systemd refuses the sixth start of a service within 10 seconds, and this guest would be left without names. This
  # clears its count.
  systemctl reset-failed systemd-resolved.service
  systemctl restart systemd-resolved.service
  # Read back: the network's own settings can name another server too.
  n=0
  until resolvectl dns | grep -q '^Global: *[^ ]'; do
    n=$((n + 1))
    [ $n -lt 10 ] || break
    sleep 1
  done
  got=$(resolvectl dns | other_resolvers)
  [ -z "$got" ] || stop "this guest doesn't ask the DNS server $resolver alone. systemd-resolved has:$got. Take the other out of the network's settings (/etc/netplan), restart the guest and run this script again"
  got=$(sed -n 's/^nameserver[[:space:]]*//p' /etc/resolv.conf | sort -u | xargs)
  [ "$got" = 127.0.0.53 ] || stop "programs here ask \"$got\" for names, not systemd-resolved (127.0.0.53): /etc/resolv.conf must be Ubuntu's link to /run/systemd/resolve/stub-resolv.conf"
}

# other_resolvers reads what resolvectl prints, and prints what isn't as it must be.
other_resolvers() {
  awk -v want="$resolver" '
    /^Global:/ { global = 1; if (NF < 2) printf " no server for all names" }
    { sub(/^[^:]*:/, ""); for (i = 1; i <= NF; i++) if ($i != want) printf " %s", $i }
    END { if (!global) printf " no answer" }'
}

keep_out() {
  put /etc/apt/preferences.d/cuttle-guest <<CONF
Explanation: Cuttle's guest: programs of root that could fetch something for the runner's account
Package: $unwanted
Pin: release a=*
Pin-Priority: -1
CONF
}

# What the account may reach: names, Anthropic, Cuttle. The rules go by the
# number of a packet's account. The last one has no number: it refuses every
# other account, and every packet that has none. And what may come in: nothing from
# outside but ssh from the PC, or the kernel would answer for the account, by packets
# that have no number and belong to a connection.
install_firewall() {
  [ "$uid" -lt 60000 ] && [ "$uid" != "$admin_uid" ] || stop "the account cuttle has the number $uid, which the firewall can't tell from others"
  # The kernel's name for the account is in the rules and in a file's name.
  if [ -e "$rules" ]; then
    got=$(sed -n 's/^    meta skuid \([0-9]*\) jump runner$/\1/p' "$rules")
    [ -z "$got" ] || [ "$got" = "$uid" ] || stop "the firewall's rules ($rules) are for account number $got, and cuttle is $uid. Make a new guest"
  fi
  for f in /etc/systemd/system/user@*.service.d/cuttle-egress.conf; do
    [ ! -e "$f" ] || [ "$f" = "/etc/systemd/system/user@$uid.service.d/cuttle-egress.conf" ] || stop "$f is for another account number than cuttle's, $uid. Make a new guest"
  done
  # useradd gives an account a range of further numbers.
  for f in /etc/subuid /etc/subgid; do
    { [ ! -e $f ] || grep -v -e '^cuttle:' -e "^$uid:" $f || true; } | put $f
  done

  # cron and at start an account's jobs by themselves, also when the rules didn't load.
  for f in /etc/cron.deny /etc/at.deny; do
    { [ ! -e $f ] || grep -vx cuttle $f || true; echo cuttle; } | put $f
  done

  put "$rules" <<RULES
# What the runner's account may reach. Accounts by number: $uid cuttle, $admin_uid this guest's login.
# Its own chain comes first, and knows only addresses. "Established" there would let the account answer one that came in,
# or send on a flow by UDP that a system account opened, from the port that this one just left.
# The last rule of output has no number, so it refuses what no other rule knows.
# Some answers have no number either: the kernel's own, for a listener whose queue is full. So nothing comes in from outside
# but ssh from the PC that this guest runs on, $host. The first rule of input is for the runner, which can't read
# these rules: only that rule gives its try this answer.
table inet cuttle_egress
delete table inet cuttle_egress
table inet cuttle_egress {
  chain output {
    type filter hook output priority filter; policy accept;
    meta skuid $uid jump runner
    ct state established,related accept
    meta skuid 0-999 accept
    meta skuid $admin_uid accept
    meta skuid 61184-65519 accept
    counter reject with icmpx admin-prohibited
  }
  chain runner {
    ip daddr 127.0.0.53 udp dport 53 accept
    ip daddr 127.0.0.53 tcp dport 53 accept
    ip daddr { 160.79.104.0/23, 153.61.224.0/22 } tcp dport 443 accept
    ip daddr $cuttle_ip tcp dport $port accept
    counter reject with icmpx admin-prohibited
  }
  chain input {
    type filter hook input priority filter; policy drop;
    # The runner sees this rule and no other. So whoever changes these rules later, in any chain, must take another address
    # here and in the runner, or it takes the rules of an older guest for the new ones. 127.0.0.2 was the one before.
    ip saddr 127.0.0.3 ip daddr 127.0.0.53 tcp dport 53 reject with icmp type prot-unreachable
    iifname "lo" accept
    ct state established,related accept
    ip saddr $host tcp dport 22 accept
    counter drop
  }
}
RULES
  put /etc/cuttle/egress-check.sh <<'CHECK'
#!/bin/sh
# The first rule of output must send the account's packets to its chain, and the first one there must be the DNS server's: an older script had
# one for connections, which let the account use those of others. So no rule of that chain may know them. The first one of input is what the runner tries. The last rule of each chain must refuse, with no account
# and no other condition in it. And the kernel must ask output and input at all.
last='reject( with icmpx admin-prohibited)?'
for c in output runner input; do
  hook="type filter hook $c priority (filter|0); policy (accept|drop);"
  case $c in
  output) first='meta skuid [0-9]+ jump runner' ;;
  runner) first='ip daddr 127\.0\.0\.53 udp dport 53 accept' hook= ;;
  input) first='ip saddr 127\.0\.0\.3 ip daddr 127\.0\.0\.53 tcp dport 53 reject with icmp (type )?prot-unreachable' last=drop ;;
  esac
  all=$(/usr/sbin/nft list chain inet cuttle_egress $c)
  [ -z "$hook" ] || printf '%s\n' "$all" | grep -qE "^[[:space:]]*$hook\$" || { echo "chain $c is not where the kernel asks it"; exit 1; }
  lines=$(printf '%s\n' "$all" | grep -E '^[[:space:]]+[a-z].*' | grep -vE '^[[:space:]]*(chain|type) ')
  printf '%s\n' "$lines" | head -n 1 | grep -qE "^[[:space:]]*$first\$" || { echo "chain $c does not begin with \"$first\""; exit 1; }
  [ $c != runner ] || ! printf '%s\n' "$all" | grep -qw ct || { echo "chain $c has a rule for connections"; exit 1; }
  printf '%s\n' "$lines" | tail -n 1 |
    grep -qE "^[[:space:]]*(counter packets [0-9]+ bytes [0-9]+ )?$last\$" || { echo "chain $c does not end in a plain ${last%%(*}"; exit 1; }
done
CHECK
  # No Condition...= here: one that isn't met is no failure, and the account would start without rules.
  # Before=user@...: with it systemd keeps that unit in memory. Without it, and with rules that don't load, logind asks for the
  # unit's state, systemd loads it to answer and drops it, which makes logind ask again, for ever: nobody can sign in.
  put /etc/systemd/system/cuttle-egress.service <<UNIT
[Unit]
Description=Cuttle: what the runner's account may reach
DefaultDependencies=no
After=local-fs.target
Before=network-pre.target
Before=user@$uid.service
Wants=network-pre.target
[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/usr/sbin/nft -f /etc/cuttle/egress.nft
ExecStart=/bin/sh /etc/cuttle/egress-check.sh
[Install]
WantedBy=multi-user.target
UNIT
  mkdir -p "/etc/systemd/system/user@$uid.service.d"
  put "/etc/systemd/system/user@$uid.service.d/cuttle-egress.conf" <<'UNIT'
[Unit]
Requires=cuttle-egress.service
After=cuttle-egress.service
UNIT
  # Ubuntu's own service starts and ends with an empty set of rules.
  systemctl --quiet mask --now nftables.service
  systemctl daemon-reload
  systemctl --quiet enable cuttle-egress.service
  if systemctl --quiet is-active cuttle-egress.service; then
    # Never by a restart of the unit: that would end the account's programs, and a request with them.
    nft -f "$rules" && sh /etc/cuttle/egress-check.sh || firewall_failed
  else
    systemctl start cuttle-egress.service || firewall_failed
  fi
  refuse_ssh
}

# The account owns its home, so it could put a key there and be let in by ssh. What a program of the account then sends
# through sshd leaves by sshd's connection, which is root's, and the rules let it out. This names the account alone, and
# not who may come in: nobody else is shut out. The file is there also without sshd, for one that is installed later.
refuse_ssh() {
  mkdir -p /etc/ssh/sshd_config.d
  echo "DenyUsers cuttle" | put /etc/ssh/sshd_config.d/20-cuttle-guest.conf
  [ -x /usr/sbin/sshd ] || return 0
  mkdir -p /run/sshd # sshd wants it for the check too, and it is there only once sshd has run
  /usr/sbin/sshd -t || stop "sshd doesn't take its settings (/etc/ssh), for the reason above. Put them right BEFORE a restart of this guest, or nobody comes in by ssh, and run this script again"
  /usr/sbin/sshd -T -C "user=cuttle,host=$host,addr=$host,laddr=$host,lport=22" | grep -qx "denyusers cuttle" ||
    stop "sshd doesn't read /etc/ssh/sshd_config.d/20-cuttle-guest.conf, which keeps the account cuttle out. /etc/ssh/sshd_config must have Ubuntu's line: Include /etc/ssh/sshd_config.d/*.conf"
  # One that doesn't run reads the file when it starts.
  if systemctl --quiet is-active ssh.service; then systemctl reload ssh.service; fi
}

firewall_failed() {
  # The firewall's unit too, or a start of the account by hand would find it active, and nobody would
  # load and check the file again. Stopping it leaves the rules that the kernel has.
  systemctl stop "user@$uid.service" cuttle-egress.service || true
  stop "the guest's firewall ($rules) doesn't load, for the reason above, so the runner is STOPPED. It starts again only with rules that load: run this script again"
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
  wait_for_logins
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
  if [ "$kind" = lima ]; then
    echo "NOT READY: in this version the runner refuses to start in a virtual machine on a Mac, since none has worked"
    echo "on a real one yet. Put no token and no key into this guest. The rest of this text is for later."
    echo
  fi
  take="sudo -H -u cuttle sh -c 'umask 077; mkdir -p ~/.config/cuttle; cat > ~/.config/cuttle/<name>'"
  if [ "$kind" = hyperv ]; then
    where="On the PC that this guest runs on, in cmd.exe (PowerShell has no \"<\"), for each of these files:"
    line="ssh $SUDO_USER@<guest> \"$take\" < <file>"
  else
    where="On the computer that this guest runs on, for each of these files:"
    line="limactl shell <guest> $take < <file>"
  fi
  cat <<TEXT
Now the keys. $where

  $line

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
  [ "$kind" != hyperv ] || check_hyperv
  check_fresh
  check_cuttle

  exec 9>/run/cuttle-guest-setup.lock
  flock -n 9 || stop "another run of this script is at work"
  trap tidy EXIT
  trap 'exit 1' HUP INT TERM

  root_dir /etc/cuttle
  printf '# Made by `cuttle guest-setup`.\nkind=%s\n' "$kind" | put "$mark"
  more_packages=
  if [ "$kind" = hyperv ]; then
    block_modules
    name_cuttle
    keep_out
    more_packages=nftables
  fi
  install_packages
  make_account
  [ "$kind" != hyperv ] || install_firewall
  # From here on programs of the account can run.
  wait_for_logins
  loginctl enable-linger cuttle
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
