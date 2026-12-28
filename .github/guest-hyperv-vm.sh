#!/bin/bash
# CI's workflow "guest": `cuttle guest-setup` for Hyper-V, in a virtual machine
# that has the name of one there. guest-hyperv-vm.sh CUTTLE GUEST_TEST
#
# KVM is no Hyper-V: there is no VMBus and no UEFI, so `cuttle runner
# --guest=hyperv` refuses this machine. What this shows is the script, over
# several restarts, and the guest's firewall by the runner's own look at it.
set -euo pipefail
[ "${CI:-}" = true ] || { echo "for CI only" >&2; exit 1; }
cuttle=$1 guest_test=$2
here=$(cd "$(dirname "$0")" && pwd)
. "$here/guest-vm-lib.sh"

nic=,ipv6=off # else QEMU names a second DNS server, by IPv6
# So that this machine can be one that connects to a program in the guest: hv_serve has the ports.
for p in 18081 18082 18083 18084 18085 18086 18087; do nic+=",hostfwd=tcp:127.0.0.1:$p-:$p,hostfwd=udp:127.0.0.1:$p-:$p"; done
boot() {
  start -cpu host,kvm=off -smbios "type=0,vendor=Microsoft Corporation" -smbios "type=1,manufacturer=Microsoft Corporation,product=Hyper-V"
  [ "$(vm systemd-detect-virt --vm)" = microsoft ] || die "the machine is $(vm systemd-detect-virt --vm)"
}
again() { step "a restart"; stop; boot; }

# from PROTOCOL PORT: what a program in the guest sends to this machine when this
# one connects or sends first, or "nothing". Only data counts: QEMU itself takes the connection
# here, whatever the guest does with it.
from() {
  python3 - "$1" "$2" <<'P'
import socket, sys
s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM if sys.argv[1] == "udp" else socket.SOCK_STREAM)
s.settimeout(8)
got = b""
try:
    s.connect(("127.0.0.1", int(sys.argv[2])))
    s.send(b"hello")
    got = s.recv(100)
except OSError:
    pass
print(got.decode() or "nothing")
P
}
# crowd PORT: the same from six that connect and stay, so that the listener's queue is full.
crowd() {
  python3 - "$1" <<'P'
import select, socket, sys, time
cs = []
for _ in range(6):
    cs.append(socket.create_connection(("127.0.0.1", int(sys.argv[1])))); time.sleep(0.15)
end, got = time.time() + 8, b""
while time.time() < end and cs and not got:
    for s in select.select(cs, [], [], 0.5)[0]:
        try: got = got or s.recv(100)
        except OSError: pass
        cs.remove(s)
print(got.decode() or "nothing")
P
}
# version PORT: what an RxRPC socket's kernel says when somebody asks for its version. No program there has a part in it.
version() {
  python3 - "$1" <<'P'
import socket, struct, sys
s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM); s.settimeout(5)
s.connect(("127.0.0.1", int(sys.argv[1])))
got = b""
try:
    s.send(struct.pack("!5I4B2H65x", 1, 0, 0, 0, 1, 13, 1, 0, 0, 0, 1234)) # 13 is VERSION, 1 that a client asks; it reads the text's first byte
    got = s.recv(200)
except OSError:
    pass
print("its version" if b"AF_RXRPC" in got else got or "nothing")
P
}
# answers STATE: what the guest's listeners send to the PC, with the rules of hv_order STATE.
#   before   all answer
#   now      none does, whoever listens: only ssh comes in
#   noinput  the login's do, and the account's don't, but for those where the kernel answers: a queue that is full, SMC and
#            RxRPC. Those packets have no account's number. It comes after "now", so it shows that the listeners were still there.
answers() {
  local p got want bad=
  for p in from:tcp:18082 from:udp:18082 from:tcp:18081 from:udp:18081 from:tcp:18083 crowd:18085 crowd:18086 from:tcp:18084 version:18087; do
    got=$(${p//:/ }); echo "$1: $p: $got"
    case $1:$p in
    now:*) want=nothing ;;
    *:version:*) want="its version" ;;
    *18082) want="from joe" ;;
    noinput:*1808[13]) want=nothing ;;
    *) want="from cuttle" ;;
    esac
    [ "$got" = "$want" ] || bad+=" $p gave \"$got\", not \"$want\";"
  done
  in_vm hv_served
  [ -z "$bad" ] || die "$1:$bad"
}

# signs_in: does ssh let the account in from here, which is the PC for the guest? It has no shell, so it asks for none and stays: 124 is the end of our time.
signs_in() {
  local code=0
  timeout 10 ssh "${opts[@]}" -o BatchMode=yes -N -p 2222 cuttle@127.0.0.1 || code=$?
  case $code in 124) echo yes ;; 255) echo no ;; *) echo "exit code $code" ;; esac
}

step "the machine"
new_disk
cat >user-data <<U
#cloud-config
users:
  - name: joe
    shell: /bin/bash
    sudo: ALL=(ALL) NOPASSWD:ALL
    lock_passwd: true
    ssh_authorized_keys: ["$(cat key.pub)"]
write_files:
  - {path: /etc/cuttle-ci-vm, content: "a machine to throw away"}
U
cloud-localds seed.img user-data
# What stands for Cuttle: only a connect is made to it.
python3 -m http.server --bind 127.0.0.1 8443 >/dev/null 2>&1 &

boot
tar -C "$(dirname "$cuttle")" -cf - "$(basename "$cuttle")" | vm tar -xf -
vm './cuttle guest-setup | cat > ~/guest-setup.sh'
in_vm hv_refusals
in_vm hv_purge
in_vm hv_restart_first
again
in_vm hv_setup
step "ssh from the PC with a key in the account's own home: refused, let in without our line, refused"
in_vm hv_ssh key
[ "$(signs_in)" = no ] || die "ssh lets the account in"
in_vm hv_ssh open
[ "$(signs_in)" = yes ] || die "the control: the key doesn't work without our line either"
in_vm hv_ssh shut
[ "$(signs_in)" = no ] || die "ssh lets the account in"
in_vm hv_ssh end
in_vm hv_families
in_vm hv_rules
in_vm hv_serve
in_vm hv_order before
answers before
in_vm hv_order now
answers now
in_vm hv_others now
in_vm hv_flow
in_vm hv_order noinput
answers noinput
in_vm hv_others noinput
again
in_vm hv_blocked
in_vm hv_again
in_vm hv_bad_file cut
again
in_vm hv_down failed
in_vm hv_bad_file old
for _ in 1 2 3 4 5 6 7 8 9; do again; in_vm hv_quiet; done
again
in_vm hv_down shape
in_vm hv_good_file
again
in_vm hv_blocked
in_vm hv_every_family
stop
echo; echo "all passed"
