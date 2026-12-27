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
boot() {
  start -cpu host,kvm=off -smbios "type=0,vendor=Microsoft Corporation" -smbios "type=1,manufacturer=Microsoft Corporation,product=Hyper-V"
  [ "$(vm systemd-detect-virt --vm)" = microsoft ] || die "the machine is $(vm systemd-detect-virt --vm)"
}
again() { step "a restart"; stop; boot; }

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
in_vm hv_rules
again
in_vm hv_blocked
in_vm hv_again
in_vm hv_bad_file cut
again
in_vm hv_down failed
in_vm hv_bad_file old
again
in_vm hv_down shape
in_vm hv_good_file
again
in_vm hv_blocked
stop
echo; echo "all passed"
