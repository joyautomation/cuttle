# The steps of guest-hyperv-vm.sh inside its virtual machine. guest-in-vm.sh sources this.
hv=(hyperv "$url" api-key 10.0.2.2 10.0.2.3) # QEMU's own addresses for the host and for a DNS server
rules=/etc/cuttle/egress.nft
block=/etc/modprobe.d/cuttle-no-vsock.conf
extra=(snapd packagekit fwupd modemmanager udisks2 open-vm-tools lxd-installer multipath-tools open-iscsi fuse3)

manager() { systemctl show -p MainPID --value "user@$(id -u cuttle)"; }
# Families by number: vsock, smc, rxrpc, rds, pppox; appletalk, atmpvc, atmsvc, can, bluetooth, nfc, qipcrtr.
kinds="40 43 33 21 24 5 8 20 29 31 39 42"
ssh_file=/etc/ssh/sshd_config.d/20-cuttle-guest.conf
rare=/etc/modprobe.d/blacklist-rare-network.conf # Ubuntu's own, which stops rds
# opens FAMILY: can this login have a socket of the family?
opens() { python3 -c 'import socket, sys; f = int(sys.argv[1]); d = (socket.SOCK_DGRAM, 0); q = (socket.SOCK_SEQPACKET, 0); socket.socket(f, *{33: (socket.SOCK_DGRAM, 2), 21: q, 5: d, 8: d, 20: d, 29: (socket.SOCK_RAW, 1), 39: q, 42: d}.get(f, (socket.SOCK_STREAM, 0)))' "$1" 2>/tmp/err; }
loaded() { grep -E '^(vsock|hv_sock|[a-z_]*vsock[a-z_]*|vmw_vmci|smc|smc_diag|rxrpc|pppox|pppoe|pptp|l2tp_ppp|rds|rds_[a-z]*|appletalk|atm|can|can_[a-z0-9]*|bluetooth|nfc|qrtr) ' /proc/modules | cut -d' ' -f1 | xargs || true; }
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
  step "somebody signed in from another machine than the PC, and a second way out"
  hv_peer
  sudo ip netns exec peer python3 -c 'import socket, time; s = socket.create_connection(("198.51.100.1", 22), 5); time.sleep(10)' &
  until_true 8 "the connection" sh -c "ss -Htn state established 'sport = :22' | grep -F 198.51.100.2"
  no "by ssh from 198.51.100.2, and" "${hv[@]}"
  no "Run this by ssh from 10.0.2.2," "${hv[@]}"
  wait
  until_true 10 "its end" sh -c "! ss -Htn state established 'sport = :22' | grep -F 198.51.100.2"
  sudo ip route add default via 198.51.100.2 metric 9999
  no "Its default routes go to: 10.0.2.2 198.51.100.2." "${hv[@]}"
  sudo ip link del ci0; sudo ip netns del peer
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
  step "the modules, and Ubuntu's packages that have them"
  local m
  for m in vsock smc rxrpc rds rds_tcp pppox pppoe pptp l2tp_ppp appletalk atm can can_raw can_bcm can_isotp can_j1939 can_gw bluetooth nfc qrtr; do dpkg -S "$(modinfo -n $m)"; done
  # One that is built in could not be blocked.
  ! grep -E '/(vsock|hv_sock|smc|rxrpc|rds|rds_tcp|pppox|pppoe|appletalk|atm|can|can-[a-z0-9]*|bluetooth|nfc|qrtr)\.ko' "/lib/modules/$(uname -r)/modules.builtin" || die "built in"
  # This one is, so the account keeps it.
  grep -x CONFIG_MCTP=y "/boot/config-$(uname -r)" || die "MCTP is a module now: block it"
}

hv_restart_first() {
  step "the control: a program of this login gets each kind of socket"
  grep -x "alias net-pf-21 off" $rare
  ! opens 21 || die "Ubuntu's own file doesn't stop rds"
  # Away until hv_families is through, or it would hide whether our block works.
  sudo mv $rare /root/rare
  for f in $kinds; do opens $f || die "family $f: $(cat /tmp/err)"; done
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
  for f in $kinds; do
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
  for f in $rules /etc/cuttle/egress-check.sh /etc/systemd/system/cuttle-egress.service $block $ssh_file /etc/apt/preferences.d/cuttle-guest /etc/hosts; do owned "root:root 644" $f; done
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

# hv_ssh WHAT: for the try from the PC whether ssh lets the account in, with a key in its own home.
hv_ssh() {
  case $1 in
  key) sudo -H -u cuttle sh -c 'umask 077; mkdir ~/.ssh; cat >~/.ssh/authorized_keys' <~/.ssh/authorized_keys ;;
  open) sudo mv $ssh_file /root/ssh_file; sudo systemctl reload ssh ;;
  shut) sudo mv /root/ssh_file $ssh_file; sudo systemctl reload ssh ;;
  end)
    sudo journalctl -q -b -o cat -t sshd | grep -F "User cuttle from 10.0.2.2 not allowed because listed in DenyUsers" || die "sshd refused it for another reason"
    sudo rm -r ~cuttle/.ssh
    ;;
  esac
}

# As the rules were once, in two parts. "Established" stood before the account's jump:
before_order() { sed '/^  chain input {$/,$!{/^    ct state established,related accept$/d;s/^    meta skuid [0-9]* jump runner$/    ct state established,related accept\n&/}'; }
# And there was no chain for what comes in.
no_input() { sed '/^  chain input {$/,/^  }$/d'; }
# And the last one let out every packet that has no account's number.
old_shape() { sed -e '/meta skuid 0-999 accept/d' -e '/61184-65519/{n;s/counter reject/meta skuid >= 1000 counter reject/}'; }

# The kernel's block, whole, without one family and without the file. The rules stay on throughout.
hv_families() {
  step "the kernel's block is there: the runner's look at the families passes"
  families none
  [ -z "$(loaded)" ] || die "loaded: $(loaded)"
  step "without its lines for one family, and then without the file: the runner refuses"
  sudo cp -p $block /root/block
  # From the last that the runner tries to the first, since a module that is loaded stays.
  local c
  for c in "pppo[xe]:AF_PPPOX" "rds[a-z_]*:AF_RDS" "rxrpc:AF_RXRPC"; do
    sudo cat /root/block | sed "/^install ${c%:*} /d" | sudo tee $block >/dev/null
    ! cmp -s <(sudo cat /root/block) $block || die "nothing to change"
    families "${c#*:}"
    # The account can have rds listen, too: 276 is SOL_RDS, 8 its transport and 2 TCP.
    [ "$c" != "rds[a-z_]*:AF_RDS" ] || sudo -u cuttle python3 -c 'import socket; socket.socket(21, socket.SOCK_SEQPACKET).setsockopt(276, 8, 2)'
  done
  loaded
  sudo mv /root/rare $rare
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

# Programs that listen, of the account (18081, by MPTCP 18083, by SMC 18084, by RxRPC 18087) and of
# this login (18082). Each reads what came and then sends "from <account>": closing a connection with
# something unread in it would throw the answer away. The log says what each one read. Two more of the account
# have room for one in their queue (18085, by MPTCP 18086, by IPv6 18088), and send at once.
# SMC, RxRPC and RDS are loaded since hv_families, so the kernel's block does nothing here: these are the rules alone.
hv_serve() {
  cat >/tmp/serve.py <<'P'
import ctypes, getpass, select, socket, struct, sys
me = ("from " + getpass.getuser()).encode()
ls, small = [], []
for a in sys.argv[1:]:
    kind, port, room = (a + ":8").split(":")[:3]
    if kind == "rxrpc":  # the kernel answers for it, so there is nothing to read here
        s = socket.socket(33, socket.SOCK_DGRAM, 2)
        # struct sockaddr_rxrpc: the service, and then a socket's address for IPv4
        at = struct.pack("=HHHHH", 33, 1234, socket.SOCK_DGRAM, 16, socket.AF_INET) + struct.pack("!H4x8x", int(port))
        at = at.ljust(36, b"\0")
        if ctypes.CDLL(None, use_errno=True).bind(s.fileno(), at, len(at)): raise OSError(ctypes.get_errno(), "rxrpc")
        rx = s
        continue
    family, proto = {"mptcp": (socket.AF_INET, 262), "smc": (43, 0), "tcp6": (socket.AF_INET6, 0)}.get(kind, (socket.AF_INET, 0))
    s = socket.socket(family, socket.SOCK_DGRAM if kind == "udp" else socket.SOCK_STREAM, proto)
    if family == 43:  # Python has no addresses for it, and they are those of IPv4
        s = socket.socket(socket.AF_INET, socket.SOCK_STREAM, fileno=s.detach())
    s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    if family == socket.AF_INET6: s.setsockopt(socket.IPPROTO_IPV6, socket.IPV6_V6ONLY, 1)
    s.bind(("::" if family == socket.AF_INET6 else "0.0.0.0", int(port)))
    if kind != "udp": s.listen(int(room))
    ls.append(s)
    if room == "1": small.append(s)
print("listening", flush=True)
while True:
    for s in select.select(ls, [], [])[0]:
        try:
            if s.type == socket.SOCK_DGRAM: s.sendto(me, s.recvfrom(100)[1])
            else:
                with s.accept()[0] as c:
                    c.settimeout(5)
                    if s not in small: print(s.getsockname()[1], "read", c.recv(100), flush=True)
                    c.sendall(me)
        except OSError as e: print(e, flush=True)
P
  step "listeners of the account and of this login"
  opens 43 || die "no SMC: $(cat /tmp/err)"
  sudo systemd-run --user -M cuttle@ --quiet --collect --unit=ci-serve python3 /tmp/serve.py tcp:18081 udp:18081 mptcp:18083 smc:18084 tcp:18085:1 mptcp:18086:1 tcp6:18088:1 rxrpc:18087
  sudo systemd-run --uid=joe --quiet --collect --unit=ci-serve-joe python3 /tmp/serve.py tcp:18082 udp:18082
  until_true 20 "they listen" sh -c '[ "$(ss -Htuln | grep -cE ":1808[123568] ")" = 8 ]'
  hv_peer
  ss -tuln
}
# What the account's listeners read, for the job's log.
hv_served() { sudo journalctl -q --no-pager -o cat _UID="$(id -u cuttle)" | grep -E '^1808[0-9] read |Errno|timed out' || true; }

# hv_peer makes another machine: a network of its own in this guest, with an address that isn't the PC's.
hv_peer() {
  sudo ip netns add peer
  sudo ip link add ci0 type veth peer name ci1 netns peer
  sudo ip addr add 198.51.100.1/30 dev ci0; sudo ip link set ci0 up
  sudo ip -n peer addr add 198.51.100.2/30 dev ci1; sudo ip -n peer link set ci1 up
  # Their own addresses by IPv6 are of use only when nobody else has said that he has them.
  until_true 10 "addresses by IPv6" sh -c '[ "$( (ip -6 -o addr show dev ci0 scope link; sudo ip -n peer -6 -o addr show dev ci1 scope link) | grep -vc tentative)" = 2 ]'
}
# asks PORT [PROTOCOL [ADDRESS [...]]]: what that machine gets from this guest's port: "nothing", "connected", or the first bytes.
# Six clients, who stay: the queue of the account's listener is then full, and the kernel answers for it.
asks() {
  sudo ip netns exec peer python3 - "$@" <<'P'
import select, socket, sys, time
port, proto, host = (sys.argv[1:] + ["0", "198.51.100.1"][len(sys.argv) - 2:])[:3]
family, _, _, _, at = socket.getaddrinfo(host, int(port), type=socket.SOCK_STREAM)[0]
cs = []
for _ in range(6):
    s = socket.socket(family, socket.SOCK_STREAM, int(proto))
    s.setblocking(False)
    try: s.connect(at)
    except BlockingIOError: pass
    cs.append(s); time.sleep(0.15)
end, got = time.time() + 6, "nothing"
while time.time() < end and cs and got in ("nothing", "connected"):
    for s in select.select(cs, [], [], 0.5)[0]:
        # An end, too, shows that there was a connection: rds takes one and closes it.
        try: got = s.recv(12).decode() or "connected"
        except ConnectionResetError: got = "connected"
        except OSError: pass
        cs.remove(s)
    for s in cs:
        try: s.getpeername(); got = "connected" if got == "nothing" else got
        except OSError: pass
print(got)
P
}
# hv_others STATE: what a machine that isn't the PC gets. Without the rules for what comes in ssh, RDS' own port and the listeners
# with a full queue answer it; with them nothing does. Only data counts for the listeners: "connected" is no answer of theirs.
# By IPv6 the rules without input refuse the guest's answer to who has its address, since that has no account either, so
# nobody gets as far as the listener. But a machine that knows the guest's hardware address needs no such answer: "known".
hv_others() {
  step "another machine than the PC, with the rules: $1"
  local p got want bad= six
  six=$(ip -6 -o addr show dev ci0 scope link | sed -E 's/.*inet6 ([^/]*).*/\1/')
  for p in 22 16385 18085 "18086 262" "18088 0 $six%ci1" "18088 0 $six%ci1 known"; do
    # The try before this one has told the guest the other machine's hardware address, where the rules let it in.
    [[ $p != *known ]] || sudo ip -n peer neigh replace "$six" lladdr "$(cat /sys/class/net/ci0/address)" dev ci1 nud permanent
    got=$(asks $p); echo "$1: port $p: $got"
    case $1:$p in
    noinput:22) want=SSH-2.0-Open ;;
    noinput:16385) want=connected ;;
    noinput:*%ci1) want=nothing ;;
    noinput:*) want="from cuttle" ;;
    *) want=nothing ;;
    esac
    [ "$got" = "$want" ] || bad+=" port $p gave \"$got\", not \"$want\";"
  done
  sudo ip -n peer neigh del "$six" dev ci1
  [ -z "$bad" ] || die "$1:$bad"
  if [ "$1" = now ]; then ! sudo ip netns exec peer ping -c 1 -W 3 198.51.100.1 || die "it answers a ping"; fi
  hv_served
}

# hv_order before: the older order. hv_order now: the rules' own. hv_order noinput: without those for what comes in.
hv_order() {
  step "the rules' order: $1"
  if [ "$1" = before ]; then
    sudo cat $rules | no_input | before_order >/tmp/before.nft
    sudo nft -f /tmp/before.nft
    ! sudo sh /etc/cuttle/egress-check.sh >/tmp/out || die "the check takes that order"
    grep -F "chain output does not begin with" /tmp/out || { cat /tmp/out; die "it fails for another reason"; }
  elif [ "$1" = noinput ]; then
    sudo cat $rules | no_input >/tmp/noinput.nft
    sudo nft -f /tmp/noinput.nft
    ! sudo sh /etc/cuttle/egress-check.sh >/tmp/out 2>&1 || die "the check takes rules without the chain input"
    grep -F "chain input is not where" /tmp/out || { cat /tmp/out; die "it fails for another reason"; }
  else
    sudo nft -f $rules && sudo sh /etc/cuttle/egress-check.sh
  fi
  sudo nft list table inet cuttle_egress
}

# The rules as an older script left them, with the account's chain that began with connections.
older_rules() { sed -e '/^  chain runner {$/a\    ct state established,related ct direction original accept' -e 's/ip saddr 127\.0\.0\.3 /ip saddr 127.0.0.2 /'; }
# hv_flow: a program of the system asks a server by UDP and ends, as systemd-resolved does, and then one of the account's sends from
# the same port to the same server. With the rule that the account's chain once began with, that arrives. The same by a ping,
# whose id is in the port's place. This image lets no account have a socket for that; others do, so it is let here for the trial.
hv_flow() {
  step "a flow by UDP, and one by ping, that a system account opened"
  cat >/tmp/flow.py <<'P'
import socket, sys
s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM); s.settimeout(3)
s.bind(("0.0.0.0", int(sys.argv[1])))
try: s.sendto(sys.argv[2].encode(), ("198.51.100.2", 53)); print(sys.argv[2], "answered:", s.recv(100).decode())
except OSError as e: print(sys.argv[2], "not answered:", e)
P
  cat >/tmp/ping.py <<'P'
import socket, sys
s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM, socket.IPPROTO_ICMP); s.settimeout(3)
s.bind(("0.0.0.0", int(sys.argv[1])))
# An echo request. The kernel fills in the sum and the id.
try: s.sendto(bytes([8, 0, 0, 0, 0, 0, 0, 1]) + sys.argv[2].encode(), ("198.51.100.2", 0)); print(sys.argv[2], "answered:", s.recv(100)[8:].decode())
except OSError as e: print(sys.argv[2], "not answered:", e)
P
  sudo ip netns exec peer timeout 60 python3 -uc '
import socket
s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM); s.bind(("198.51.100.2", 53)); print("ready")
while True:
    d, a = s.recvfrom(100); print("got", d.decode()); s.sendto(b"yes", a)' >/tmp/flow.log 2>&1 &
  until_true 10 "the server" grep -q ready /tmp/flow.log
  sudo cat $rules | older_rules >/tmp/flow.nft
  local state port=40000 pings; pings=$(sysctl -n net.ipv4.ping_group_range); echo "groups that may ping: $pings"
  sudo sysctl -qw net.ipv4.ping_group_range="0 2147483647"
  for state in older now; do
    port=$((port + 1))
    if [ $state = now ]; then sudo nft -f $rules; else sudo nft -f /tmp/flow.nft; fi
    if [ $state = older ]; then ! sudo sh /etc/cuttle/egress-check.sh || die "the check takes the older rule"; fi
    sudo -u systemd-resolve python3 /tmp/flow.py $port "$state-system"
    sudo -u cuttle python3 /tmp/flow.py $port "$state-account" | tee /tmp/flow.$state
    sudo -u systemd-resolve python3 /tmp/ping.py $port "$state-system" | tee /tmp/ping.$state
    sudo -u cuttle python3 /tmp/ping.py $port "$state-account" | tee -a /tmp/ping.$state
  done
  sudo sysctl -qw net.ipv4.ping_group_range="$pings"
  sudo nft -f $rules && sudo sh /etc/cuttle/egress-check.sh
  cat /tmp/flow.log
  for state in now-system older-system older-account; do grep -qx "got $state" /tmp/flow.log || die "the control: $state didn't arrive"; done
  grep -qx "older-account answered: yes" /tmp/flow.older || die "the control: the account gets no answer"
  ! grep -x "got now-account" /tmp/flow.log || die "the account sends on the system's flow"
  for state in now-system older-system older-account; do grep -qx "$state answered: $state" /tmp/ping.${state%-*} || die "the control: no answer to the ping of $state"; done
  grep -x "now-account not answered: .*Operation not permitted" /tmp/ping.now || die "the account pings on the system's flow"
}

hv_blocked() {
  step "after a restart: the firewall, and no SMC"
  no_sockets
  until_true 60 "the account's manager" sh -c "systemctl is-active user@$(id -u cuttle)"
  REST=1 firewall blocked
  families none
  step "an older script's rules, which have none for what comes in: the runner refuses"
  sudo nft 'flush chain inet cuttle_egress input; delete chain inet cuttle_egress input'
  firewall older
  step "the rules of the script before this one: the same"
  sudo cat $rules | older_rules >/tmp/older.nft
  sudo nft -f /tmp/older.nft
  sudo nft list chain inet cuttle_egress runner | grep -F "ct direction original accept" || die "it isn't the older one"
  firewall older
  sudo nft -f $rules && sudo sh /etc/cuttle/egress-check.sh
  firewall blocked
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
  sudo cp $rules /root/good.nft
  sudo cat /root/good.nft | no_input >/tmp/noinput.nft # as an older script left it
  sudo cp /tmp/noinput.nft $rules
  sudo nft -f $rules
  sudo nft flush chain inet cuttle_egress runner
  sudo sh "$S" "${hv[@]}" >/tmp/out || { cat /tmp/out; die "it failed"; }
  sudo nft list chain inet cuttle_egress runner | grep -F "10.0.2.2 tcp dport 8443 accept" || die "the rules aren't back"
  sudo nft list chain inet cuttle_egress input | grep -F "ip saddr 10.0.2.2 tcp dport 22 accept" || die "the rules for what comes in aren't there"
  sudo cmp $rules /root/good.nft
  [ "$pid" != 0 ] && [ "$(prop MainPID) $(manager)" = "$pid $m" ] || die "it was $pid under $m, and is $(prop MainPID) under $(manager)"
  [ "$(grep -c 'cuttle guest-setup' /etc/hosts)" = 1 ] || { cat /etc/hosts; die "Cuttle's line"; }
  for f in /etc/cron.deny /etc/at.deny; do [ "$(grep -cx cuttle $f)" = 1 ] || { cat $f; die "$f"; }; done

  step "Cuttle has another address: the script again, and the account reaches it there, and opens no new connection to the old one"
  hv_peer
  sudo ip netns exec peer timeout 300 python3 -m http.server --bind 198.51.100.2 8443 >/dev/null 2>&1 &
  until_true 10 "the other Cuttle" sh -c '[ "$(sudo ip netns exec peer ss -Htln | grep -c ":8443 ")" = 1 ]'
  [ "$(connects cuttle 198.51.100.2 8443) $(connects cuttle 10.0.2.2 8443)" = "113 yes" ] || die "the control"
  sudo sh "$S" hyperv "$url" api-key 198.51.100.2 10.0.2.3 >/tmp/out || { cat /tmp/out; die "it failed"; }
  [ "$(connects cuttle 198.51.100.2 8443) $(connects cuttle 10.0.2.2 8443)" = "yes 113" ] || die "the account's way to Cuttle"
  firewall blocked # names and Anthropic too, and Cuttle by its name
  sudo sh "$S" "${hv[@]}" >/tmp/out || { cat /tmp/out; die "it failed"; }
  [ "$(connects cuttle 198.51.100.2 8443) $(connects cuttle 10.0.2.2 8443)" = "113 yes" ] || die "the account's way back"
  firewall blocked
  sudo cmp $rules /root/good.nft
  sudo ip link del ci0; sudo ip netns del peer
  [ "$(prop MainPID)" = "$pid" ] || die "the runner was ended"

  step "settings that sshd doesn't take: the script says so, and what keeps the account out stays"
  echo "Nonsense yes" | sudo tee /etc/ssh/sshd_config.d/99-ci.conf >/dev/null
  hv_stops "sshd doesn't take its settings"
  sudo rm /etc/ssh/sshd_config.d/99-ci.conf
  owned "root:root 644" $ssh_file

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

# Every family of sockets that the account gets, by the numbers of the kernel, with some kinds and protocols each: some
# exist for one pair only. Last, since it loads modules. The account may ask for any; what the firewall can't stop must not be there.
hv_every_family() {
  step "the families of sockets that the account gets"
  cut -d' ' -f1 /proc/modules | sort >/tmp/before
  sudo -u cuttle python3 - <<'P' | tee /tmp/families
import errno, socket
for f in range(64):
    got = {}
    for k in (1, 2, 3, 4, 5, 6, 10):
        for p in (0, 1, 2, 6, 17, 33, 115, 132, 136, 256, 262):
            try: socket.socket(f, k, p).close(); e = "yes"
            except OSError as x: e = errno.errorcode.get(x.errno, x.errno)
            if e != "EAFNOSUPPORT": got.setdefault(e, []).append(f"{k}/{p}")
    if got: print(f, {n: n for n in dir(socket) if n.startswith("AF_") and getattr(socket, n) == f}, {e: len(v) if e != "yes" else " ".join(v) for e, v in got.items()})
P
  echo "modules that this loaded:"; cut -d' ' -f1 /proc/modules | sort | comm -13 /tmp/before - | xargs
  local f
  for f in $kinds; do ! grep "^$f " /tmp/families || die "family $f is there"; done
  # Those that we know the account to have: unix, inet, inet6, netlink, alg, kcm, mctp. Another one, as from a newer kernel, needs a look:
  # does the firewall see what it sends? If not, it belongs into the setup's list of modules.
  local got; got=$(sed -n "/'yes'/s/ .*//p" /tmp/families | xargs)
  echo "the account gets: $got"
  [[ " $got " == *" 2 "* ]] || die "not even inet: the list can't be right"
  for f in $got; do case $f in 1 | 2 | 10 | 16 | 38 | 41 | 45) ;; *) die "the account gets family $f, which nobody has looked at" ;; esac; done
}
