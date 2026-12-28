# The steps of guest-hyperv-vm.sh inside its virtual machine. guest-in-vm.sh sources this.
hv=(hyperv "$url" api-key 10.0.2.2 10.0.2.3) # QEMU's own addresses for the host and for a DNS server
rules=/etc/cuttle/egress.nft
block=/etc/modprobe.d/cuttle-no-vsock.conf
extra=(snapd packagekit fwupd modemmanager udisks2 open-vm-tools lxd-installer multipath-tools open-iscsi fuse3)

manager() { systemctl show -p MainPID --value "user@$(id -u cuttle)"; }
# opens FAMILY: can this login have a socket of the family? By number: 40 is vsock, 43 smc, 33 rxrpc.
opens() { python3 -c 'import socket, sys; socket.socket(int(sys.argv[1]), socket.SOCK_DGRAM if sys.argv[1] == "33" else socket.SOCK_STREAM, 2 if sys.argv[1] == "33" else 0)' "$1" 2>/tmp/err; }
loaded() { grep -E '^(vsock|hv_sock|[a-z_]*vsock[a-z_]*|vmw_vmci|smc|smc_diag|rxrpc) ' /proc/modules | cut -d' ' -f1 | xargs || true; }
# connects USER ADDRESS PORT: prints "yes", or the error's number.
connects() {
  sudo -u "$1" python3 -c '
import socket, sys
s = socket.socket(); s.settimeout(8)
try: s.connect((sys.argv[1], int(sys.argv[2]))); print("yes")
except OSError as e: print(e.errno)' "$2" "$3"
}
# firewall STATE: the runner's look at the guest's firewall, and at the rest of the
# guest if REST is 1, as the runner's account. The test fails when STATE isn't the case.
firewall() {
  local run='^TestFirewallFromTheSetup$'
  [ "${REST:-}" != 1 ] || run='^Test(Firewall|Guest)FromTheSetup$'
  sudo systemd-run --user -M cuttle@ --quiet --pipe --wait --collect -p NoNewPrivileges=yes --setenv=CUTTLE_TEST_GUEST=1 \
    --setenv=CUTTLE_TEST_FIREWALL="$1" --setenv=CUTTLE_TEST_CUTTLE=cuttle.test:8443 \
    /opt/guest.test -test.count=1 -test.v -test.run "$run" >/tmp/out 2>&1 || { cat /tmp/out; die "the firewall isn't $1, or another check fails"; }
  grep -F -- "--- PASS: TestFirewallFromTheSetup" /tmp/out || { cat /tmp/out; die "it didn't run"; }
  [ "${REST:-}" != 1 ] || grep -F -- "--- PASS: TestGuestFromTheSetup" /tmp/out || { cat /tmp/out; die "the rest didn't run"; }
  grep -F "$1: TCP:" /tmp/out
}
# families WANT: the runner's look for sockets that the firewall can't stop, as the
# runner's account. WANT is the family that it must name, or none.
families() {
  sudo systemd-run --user -M cuttle@ --quiet --pipe --wait --collect -p NoNewPrivileges=yes --setenv=CUTTLE_TEST_FAMILIES="$1" \
    /opt/guest.test -test.count=1 -test.v -test.run '^TestFamiliesFromTheSetup$' >/tmp/out 2>&1 || { cat /tmp/out; die "the runner's look at the families isn't: $1"; }
  grep -F -- "--- PASS: TestFamiliesFromTheSetup" /tmp/out || { cat /tmp/out; die "it didn't run"; }
  grep -F "$1: " /tmp/out
}

hv_refusals() {
  step "what this is: $(uname -r), $(systemd-detect-virt --vm), $(id)"
  loaded
  step "arguments"
  no usage hyperv
  no usage hyperv "$url" api-key
  no usage hyperv "$url" api-key 10.0.2.2
  no usage hyperv "$url" api-key 10.0.2.2 10.0.2.3 other
  no usage hyperv "$url" api-key 10.0.2.2 10.0.2.3 own-ca more
  no usage lima "$url" api-key 10.0.2.2 10.0.2.3
  no "Cuttle's address must be" hyperv "$url" api-key '10.0.2.2 accept' 10.0.2.3
  no "Cuttle's address must be" hyperv "$url" api-key 10.0.2.0/24 10.0.2.3
  no "Cuttle's address must be" hyperv "$url" api-key 127.0.0.1 10.0.2.3
  no "The DNS server must be" hyperv "$url" api-key 10.0.2.2 $'10.0.2.3\nDNSSEC=no'
  no "is no port" hyperv https://cuttle.test:99999 api-key 10.0.2.2 10.0.2.3
  no "in one place and" hyperv https://10.0.2.9:8443 api-key 10.0.2.2 10.0.2.3

  step "a guest for another kind"
  no "This is no lima guest" lima "$url" api-key
  SUDO="sudo env -u SUDO_USER" no "not as root" "${hv[@]}"

  step "Ubuntu's cloud image has what a guest for Hyper-V must not have"
  no "none of these packages" "${hv[@]}"
  local out p; out=$(sudo sh "$S" "${hv[@]}" 2>&1 || true)
  for p in "${extra[@]}"; do grep -q " $p[ .]" <<<"$out" || die "it doesn't name $p"; done
}

hv_purge() {
  step "without them, one refusal after the other"
  sudo DEBIAN_FRONTEND=noninteractive apt-get -q -y -o DPkg::Lock::Timeout=600 purge "${extra[@]}" >/dev/null
  no "cloud-init is on" "${hv[@]}"
  sudo touch /etc/cloud/cloud-init.disabled
  sudo touch /usr/bin/newuidmap; no "/usr/bin/newuidmap is here" "${hv[@]}"; sudo rm /usr/bin/newuidmap
  echo "192.0.2.9 other Cuttle.Test" | sudo tee -a /etc/hosts >/dev/null
  no "/etc/hosts has 192.0.2.9 for cuttle.test" "${hv[@]}"
  sudo sed -i '/Cuttle.Test/d' /etc/hosts
  local f
  for f in /etc/cron.allow /etc/at.allow; do
    echo cuttle | sudo tee $f >/dev/null; no "$f lets the account cuttle" "${hv[@]}"; sudo rm $f
  done
  # So that the rules are tried against SMC: the image has rxrpc and vsock, and no smc.
  sudo apt-get -q update >/dev/null
  sudo DEBIAN_FRONTEND=noninteractive apt-get -q -y -o DPkg::Lock::Timeout=600 install "linux-modules-extra-$(uname -r)" at >/dev/null
  modinfo -n smc vsock rxrpc
}

hv_restart_first() {
  step "the control: a program of this login gets each kind of socket"
  for f in 40 43 33; do opens $f || die "family $f: $(cat /tmp/err)"; done
  loaded
  step "so the script asks for a restart, before there is an account"
  local code=0
  sudo sh "$S" "${hv[@]}" >/tmp/out 2>&1 || code=$?
  tail -n 2 /tmp/out
  [ $code = 3 ] && grep -qF "RESTART THIS GUEST" /tmp/out || die "exit code $code"
  ! getent passwd cuttle || die "the account is there"
  [ ! -e $unit ] && [ ! -e $rules ] && [ ! -e /opt/cuttle ] || die "it went on"
  for i in /boot/initrd.img-*; do sudo lsinitramfs "$i" | grep -F "${block#/}" || die "$i doesn't have the file"; done
}

no_sockets() {
  local f
  for f in 40 43 33; do
    ! opens $f || die "a program here gets a socket of family $f"
    grep -F "Address family not supported" /tmp/err || { cat /tmp/err; die "family $f fails for another reason"; }
  done
  [ -z "$(loaded)" ] || die "loaded: $(loaded)"
}

hv_setup() {
  step "after the restart none of them"
  no_sockets
  step "the setup"
  sudo sh "$S" "${hv[@]}" | tee /tmp/out
  grep -F 'ssh joe@<guest> "sudo -H -u cuttle sh -c' /tmp/out || die "no line for the keys"
  ! grep -F limactl /tmp/out || die "a line for a Mac"
  cat $rules
  id cuttle
  for f in $rules /etc/cuttle/egress-check.sh /etc/systemd/system/cuttle-egress.service $block /etc/apt/preferences.d/cuttle-guest /etc/hosts; do owned "root:root 644" $f; done
  [ "$(systemctl is-active cuttle-egress) $(systemctl is-enabled cuttle-egress)" = "active enabled" ] || die "the firewall's unit"
  [ "$(systemctl is-enabled nftables 2>/dev/null)" = masked ] || die "nftables.service isn't masked"
  [ "$(systemctl show -p Requires --value "user@$(id -u cuttle)" | tr ' ' '\n' | grep -cx cuttle-egress.service)" = 1 ] || die "the account starts without the firewall"
  ! grep -E "^(cuttle|$(id -u cuttle)):" /etc/subuid /etc/subgid || die "the account has further numbers"
  systemd-analyze verify /etc/systemd/system/cuttle-egress.service
  for p in snapd fuse3 uidmap linux-cloud-tools-common; do
    apt-cache policy $p | grep -F "Candidate: (none)" || die "apt would install $p"
  done
  ! sudo apt-get -q -y -s install uidmap || die "apt installs uidmap"
  resolvectl dns; resolvectl domain
  [ "$(getent ahostsv4 cuttle.test | cut -d' ' -f1 | sort -u)" = 10.0.2.2 ] || die "Cuttle's name"

  step "no jobs of cron and at for the account; the login may"
  sudo cat /etc/cron.deny /etc/at.deny
  ! echo '0 0 1 1 * true' | (cd / && sudo -u cuttle crontab -) 2>/tmp/err || die "the account has a crontab"
  grep -F "not allowed" /tmp/err || { cat /tmp/err; die "crontab fails for another reason"; }
  ! echo true | (cd / && sudo -u cuttle at now + 1 hour) 2>/tmp/err || die "the account has a job of at"
  grep -F "You do not have permission to use at" /tmp/err || { cat /tmp/err; die "at fails for another reason"; }
  echo '0 0 1 1 * true' | crontab - && crontab -l && crontab -r || die "joe has no crontab"
  echo true | at now + 1 hour && atrm $(atq | cut -f1) || die "joe has no job of at"

  step "who gets out"
  local u
  for u in root joe; do [ "$(connects $u 10.0.2.2 8443)" = yes ] || die "$u can't reach Cuttle"; done
  [ "$(connects cuttle 10.0.2.2 8443)" = yes ] || die "the account can't reach Cuttle"
  [ "$(connects nobody 10.0.2.2 8443)" = 113 ] || die "nobody isn't refused: $(connects nobody 10.0.2.2 8443)"
  sudo install -m 0755 /tmp/ci/guest.test /opt/guest.test
}

# As the rules were once, in two parts. "Established" stood before the account's jump:
before_order() { sed -e '/ct direction original/d' -e '/^    ct state established,related accept$/d' -e 's/^    meta skuid [0-9]* jump runner$/    ct state established,related accept\n&/'; }
# And the last one let out every packet that has no account's number.
old_shape() { sed -e '/meta skuid 0-999 accept/d' -e '/61184-65519/{n;s/counter reject/meta skuid >= 1000 counter reject/}'; }

# The kernel's block, whole, without one family and without the file. The rules stay on throughout.
hv_families() {
  step "the kernel's block is there: the runner's look at the families passes"
  families none
  [ -z "$(loaded)" ] || die "loaded: $(loaded)"
  step "without its line for rxrpc, and then without the file: the runner refuses"
  sudo cp -p $block /root/block
  sudo sed -i '/^install rxrpc /d' $block
  ! cmp -s <(sudo cat /root/block) $block || die "nothing to change"
  families AF_RXRPC
  sudo rm $block
  families AF_SMC
  step "the file is back, but the modules stay until a restart: it still refuses"
  sudo mv /root/block $block
  families AF_SMC
}

# The rules alone, with the kernel able to load SMC; off is the control.
hv_rules() {
  step "the firewall without the kernel's block, on, off, on"
  sudo mv $block /root/block
  modinfo -n smc || sudo apt-get -q -y install "linux-modules-extra-$(uname -r)" >/dev/null # a newer kernel since
  firewall on
  sudo nft delete table inet cuttle_egress
  firewall off
  sudo nft -f $rules && sudo sh /etc/cuttle/egress-check.sh
  firewall on
  [ -n "$(loaded)" ] || die "SMC was never loaded"
  step "older rules, which SMC gets past: the runner sees it"
  sudo cat $rules | old_shape | before_order >/tmp/old.nft
  sudo nft -f /tmp/old.nft
  firewall old
  step "only the last rule is the older one: SMC gets out, and the account's listener can't answer it"
  sudo cat $rules | old_shape >/tmp/last.nft
  sudo nft -f /tmp/last.nft
  firewall last
  sudo nft -f $rules && sudo sh /etc/cuttle/egress-check.sh
  sudo mv /root/block $block

  step "with SMC loaded the script wants a restart, also now"
  local code=0
  sudo sh "$S" "${hv[@]}" >/tmp/out 2>&1 || code=$?
  [ $code = 3 ] && grep -F "The kernel has loaded smc" /tmp/out || { cat /tmp/out; die "exit code $code"; }
}

# Programs that listen, of the account (18081, by MPTCP 18083, by SMC 18084) and of
# this login (18082). Each reads what came and then sends "from <account>": closing a connection with
# something unread in it would throw the answer away. The log says what each one read.
# SMC is loaded since hv_rules, so the kernel's block does nothing here: these are the rules alone.
hv_serve() {
  cat >/tmp/serve.py <<'P'
import getpass, select, socket, sys
me = ("from " + getpass.getuser()).encode()
ls = []
for a in sys.argv[1:]:
    kind, port = a.split(":")
    family, proto = {"mptcp": (socket.AF_INET, 262), "smc": (43, 0)}.get(kind, (socket.AF_INET, 0))
    s = socket.socket(family, socket.SOCK_DGRAM if kind == "udp" else socket.SOCK_STREAM, proto)
    if family == 43:  # Python has no addresses for it, and they are those of IPv4
        s = socket.socket(socket.AF_INET, socket.SOCK_STREAM, fileno=s.detach())
    s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    s.bind(("0.0.0.0", int(port)))
    if kind != "udp": s.listen(8)
    ls.append(s)
print("listening", flush=True)
while True:
    for s in select.select(ls, [], [])[0]:
        try:
            if s.type == socket.SOCK_DGRAM: s.sendto(me, s.recvfrom(100)[1])
            else:
                with s.accept()[0] as c:
                    c.settimeout(5)
                    print(s.getsockname()[1], "read", c.recv(100), flush=True)
                    c.sendall(me)
        except OSError as e: print(e, flush=True)
P
  step "listeners of the account and of this login"
  opens 43 || die "no SMC: $(cat /tmp/err)"
  sudo systemd-run --user -M cuttle@ --quiet --collect --unit=ci-serve python3 /tmp/serve.py tcp:18081 udp:18081 mptcp:18083 smc:18084
  sudo systemd-run --uid=joe --quiet --collect --unit=ci-serve-joe python3 /tmp/serve.py tcp:18082 udp:18082
  until_true 20 "they listen" sh -c '[ "$(ss -Htuln | grep -cE ":1808[123] ")" = 5 ]'
  ss -tuln
}
# What the account's listeners read, for the job's log.
hv_served() { sudo journalctl -q --no-pager -o cat _UID="$(id -u cuttle)" | grep -E '^1808[0-9] read |Errno|timed out' || true; }
# hv_order before: the older order. hv_order now: the rules' own.
hv_order() {
  step "the rules' order: $1"
  if [ "$1" = before ]; then
    sudo cat $rules | before_order >/tmp/before.nft
    sudo nft -f /tmp/before.nft
    ! sudo sh /etc/cuttle/egress-check.sh >/tmp/out || die "the check takes that order"
    grep -F "chain output does not begin with" /tmp/out || { cat /tmp/out; die "it fails for another reason"; }
  else
    sudo nft -f $rules && sudo sh /etc/cuttle/egress-check.sh
  fi
  sudo nft list table inet cuttle_egress
}

hv_blocked() {
  step "after a restart: the firewall, and no SMC"
  no_sockets
  until_true 60 "the account's manager" sh -c "systemctl is-active user@$(id -u cuttle)"
  REST=1 firewall blocked
  families none
}

hv_again() {
  step "with its keys the runner starts, and refuses this machine: it is no Hyper-V"
  sudo -H -u cuttle sh -c 'umask 077; mkdir -p ~/.config/cuttle; cd ~/.config/cuttle; echo x >runner-token; echo x >anthropic-key'
  user start cuttle-runner
  until_true 30 "exit code 5" sh -c "sudo systemctl --user -M cuttle@ show -p ExecMainStatus --value cuttle-runner | grep -qx 5"
  log | tail -n 1
  log | grep -F -- "--guest=hyperv: this machine didn't start by UEFI" || die "it ended for another reason"
  user stop cuttle-runner

  step "the setup again, while a runner works: its rules come back, and it isn't cut off"
  printf '[Service]\nExecStart=\nExecStart=/bin/sleep 6000\n' | dropin
  user start cuttle-runner
  local pid m code=0; pid=$(prop MainPID) m=$(manager)
  sudo nft flush chain inet cuttle_egress runner
  sudo sh "$S" "${hv[@]}" >/tmp/out || { cat /tmp/out; die "it failed"; }
  sudo nft list chain inet cuttle_egress runner | grep -F "10.0.2.2 tcp dport 8443 accept" || die "the rules aren't back"
  [ "$pid" != 0 ] && [ "$(prop MainPID) $(manager)" = "$pid $m" ] || die "it was $pid under $m, and is $(prop MainPID) under $(manager)"
  [ "$(grep -c 'cuttle guest-setup' /etc/hosts)" = 1 ] || { cat /etc/hosts; die "Cuttle's line"; }
  for f in /etc/cron.deny /etc/at.deny; do [ "$(grep -cx cuttle $f)" = 1 ] || { cat $f; die "$f"; }; done

  step "another DNS server in the network's settings"
  local link; link=$(ip -o -4 route show default | sed -n 's/.* dev \([^ ]*\).*/\1/p')
  sudo mkdir -p /etc/systemd/network/10-netplan-"$link".network.d
  printf '[Network]\nDNS=192.0.2.53\n' | sudo tee /etc/systemd/network/10-netplan-"$link".network.d/ci.conf >/dev/null
  sudo networkctl reload; sudo networkctl reconfigure "$link"
  until_true 20 "the other server is known" sh -c "resolvectl dns | grep -F 192.0.2.53"
  hv_stops "doesn't ask the DNS server 10.0.2.3 alone. systemd-resolved has: 192.0.2.53"
  sudo rm -r /etc/systemd/network/10-netplan-"$link".network.d
  sudo networkctl reload; sudo networkctl reconfigure "$link"
  until_true 20 "it is gone" sh -c "! resolvectl dns | grep -F 192.0.2.53"

  step "rules for another account number"
  sudo sed -i "s/skuid $(id -u cuttle) jump/skuid 4242 jump/" $rules
  hv_stops "are for account number 4242"
  sudo sed -i "s/skuid 4242 jump/skuid $(id -u cuttle) jump/" $rules
  sudo mkdir /etc/systemd/system/user@4242.service.d
  sudo touch /etc/systemd/system/user@4242.service.d/cuttle-egress.conf
  hv_stops "is for another account number than cuttle's"
  sudo rm -r /etc/systemd/system/user@4242.service.d
  [ "$(prop MainPID)" = "$pid" ] || die "the runner was ended"

  step "rules that don't load: the runner is stopped, and the script says so"
  sed 's/policy accept;/policy nonsense;/' "$S" >/tmp/bad.sh
  ! cmp -s "$S" /tmp/bad.sh || die "nothing to change"
  # The control: with the firewall's unit left active, a start by hand asks nobody about the rules.
  sed '/^  systemctl stop "user@/s/ cuttle-egress.service//' /tmp/bad.sh >/tmp/half.sh
  ! cmp -s /tmp/bad.sh /tmp/half.sh || die "nothing to change"
  local u; u=user@$(id -u cuttle)
  hv_stops "so the runner is STOPPED" /tmp/half.sh
  sudo systemctl start "$u" || die "the control: $u doesn't start"
  hv_stops "so the runner is STOPPED" /tmp/bad.sh
  [ "$(systemctl is-active "$u")" != active ] && ! pgrep -u cuttle || die "something of the account runs"
  ! sudo systemctl start "$u" || die "$u starts by hand, with a file that doesn't load"
  ! pgrep -u cuttle || die "something of the account runs"
  sudo nft list chain inet cuttle_egress runner | grep -F "reject" || die "the rules of the run before are gone"
  sudo sh "$S" "${hv[@]}" >/tmp/out || { cat /tmp/out; die "it doesn't come back"; }
  until_true 30 "the runner is back" sh -c "sudo systemctl --user -M cuttle@ is-active cuttle-runner"
  user stop cuttle-runner
  sudo rm $unit.d/ci.conf; user daemon-reload
}
hv_stops() {
  ! sudo sh "${2:-$S}" "${hv[@]}" >/tmp/out 2>&1 || die "it ran, without: $1"
  grep -F -- "$1" /tmp/out || { cat /tmp/out; die "another reason than: $1"; }
}

hv_bad_file() {
  step "a bad file of rules: $1"
  sudo cp $rules /root/good.nft
  case $1 in
  cut) sudo sed -i '/meta skuid 0-999 accept/,$d' $rules ;;
  old) old_shape <$rules >/tmp/old.nft; sudo cp /tmp/old.nft $rules ;;
  esac
  cat $rules
  case $1 in
  cut) ! sudo nft -c -f $rules || die "nft takes it" ;;
  old) sudo nft -c -f $rules && grep -qF "meta skuid >= 1000 counter reject" $rules || die "it isn't the old one" ;;
  esac
}

# hv_down WHY: after a start with a bad file nothing of the account runs, and this login came in.
hv_down() {
  step "the start with that file"
  local u; u=user@$(id -u cuttle)
  [ "$(systemctl is-active cuttle-egress)" = failed ] || die "the firewall's unit is $(systemctl is-active cuttle-egress)"
  case $1 in
  shape) sudo journalctl -q -b -o cat -u cuttle-egress | grep -F "chain output does not end in a plain reject" || die "it failed for another reason" ;;
  failed) ! sudo nft list table inet cuttle_egress 2>/dev/null || die "there are rules" ;;
  esac
  [ "$(systemctl is-active "$u")" = inactive ] || die "$u is $(systemctl is-active "$u")"
  ! sudo systemctl start "$u" || die "$u starts by hand"
  ! pgrep -u cuttle || die "something of the account runs"
  # A sign-in of the account, by PAM as ssh does it: logind makes a session, and asks for the account's unit again.
  sudo systemd-run --quiet --wait --collect --pipe -p User=cuttle -p PAMName=login /bin/sh -c 'echo "session $XDG_SESSION_ID"' |
    grep -E '^session [a-z0-9]+$' || die "logind gave the sign-in no session"
  [ "$(systemctl is-active "$u")" = inactive ] || die "$u is $(systemctl is-active "$u") after a sign-in"
  ! pgrep -u cuttle || die "something of the account runs after a sign-in"
  hv_quiet
  sudo cp /root/good.nft $rules
}

# hv_quiet: logind and systemd are at rest after a start with a bad file. They once asked each other about the
# account's unit for ever, on some machines in about every third start: logind then takes a whole processor, and more and
# more memory. That needs systemd to load the unit for each answer and drop it again, so the unit must stay in memory:
# list-units shows only what is there, and loads nothing.
hv_quiet() {
  local g=/sys/fs/cgroup/system.slice/systemd-logind.service a b m p q u
  [ "$(systemctl is-active cuttle-egress)" = failed ] || die "the firewall's unit is $(systemctl is-active cuttle-egress)"
  u=user@$(id -u cuttle).service
  [ -n "$(systemctl list-units --all --plain --no-legend "$u")" ] || die "systemd doesn't keep $u in memory"
  sleep 5
  a=$(sed -n 's/^usage_usec //p' $g/cpu.stat) p=$(cut -d' ' -f14,15 /proc/1/stat | tr ' ' +)
  sleep 5
  b=$(sed -n 's/^usage_usec //p' $g/cpu.stat) q=$(cut -d' ' -f14,15 /proc/1/stat | tr ' ' +)
  m=$(cat $g/memory.current)
  echo "in 5 s logind took $(((b - a) / 1000)) ms and systemd $(((q - p) * 10)) ms; logind has $((m / 1048576)) MB"
  [ $((b - a)) -lt 500000 ] && [ $(((q - p) * 10)) -lt 500 ] && [ "$m" -lt 52428800 ] || die "logind and systemd don't come to rest"
  timeout 5 loginctl list-users >/dev/null || die "logind doesn't answer"
}

hv_good_file() {
  step "the script puts it right"
  sudo sed -i '/meta skuid 0-999 accept/,$d' $rules
  sudo sh "$S" "${hv[@]}" >/tmp/out || { cat /tmp/out; die "it failed"; }
  sudo cmp $rules /root/good.nft
  [ "$(systemctl is-active cuttle-egress "user@$(id -u cuttle)" | sort -u)" = active ] || die "the firewall or the account is down"
}
