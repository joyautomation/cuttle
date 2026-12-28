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
for p in 18081 18082 18083 18084; do nic+=",hostfwd=tcp:127.0.0.1:$p-:$p,hostfwd=udp:127.0.0.1:$p-:$p"; done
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
# answers WHAT WANT: what the account's listeners send, by TCP, MPTCP and UDP. The login's always answers.
# And so does the account's by SMC, under either order. That is a known limit of the rules: the kernel makes
# the socket below, so its packets have no account's number, neither when the connection is made nor for what is
# left to send when the program closes it. Plain TCP on this side is enough, since SMC falls back to it.
# Only modprobe's block stops that one: hv_blocked has it, and hv_families that the runner refuses without it.
answers() {
  local p
  for p in tcp:18082 udp:18082; do [ "$(from ${p/:/ })" = "from joe" ] || die "$1: the login's listener doesn't answer by $p"; done
  for p in tcp:18081 udp:18081 tcp:18083; do
    got=$(from ${p/:/ }); echo "$1: $p: $got"
    [ "$got" = "$2" ] || die "$1: $p gave \"$got\", not \"$2\""
  done
  got=$(from tcp 18084); echo "$1: a listener by SMC (known limit: only the kernel's block stops it): $got"
  in_vm hv_served
  [ "$got" = "from cuttle" ] || die "$1: the listener by SMC gave \"$got\", not the known limit's \"from cuttle\""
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
in_vm hv_families
in_vm hv_rules
in_vm hv_serve
in_vm hv_order before
answers "the older order of the rules" "from cuttle"
in_vm hv_order now
answers "the rules" nothing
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
stop
echo; echo "all passed"
