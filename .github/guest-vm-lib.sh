# What guest-vm.sh and guest-hyperv-vm.sh share: a virtual machine with Ubuntu's
# own image. Sourced, with $here and $guest_test set. The shell is then in a new
# directory, $T.
image=https://cloud-images.ubuntu.com/releases/noble/release-20261213/ubuntu-24.04-server-cloudimg-amd64.img
sum=ce8aacfc51dca2628edf87901336f21d0443bb9961d8523e727f33d76c2c77e2
T=$(mktemp -d); cd "$T"
url=https://cuttle.test:8443

die() { echo "FAIL: $*" >&2; exit 1; }
step() { echo; echo "== $*"; }
# why_not prints what the machine says about its login service, if it still lets this login in.
why_not() {
  echo "== the machine's own words"
  timeout 180 ssh "${opts[@]}" -p 2222 joe@127.0.0.1 'uptime
    timeout 20 loginctl list-users
    sudo systemctl status systemd-logind dbus systemd-resolved --no-pager -n 5
    systemctl list-jobs --no-pager
    systemctl --failed --no-pager
    for u in systemd-logind dbus "user@$(id -u cuttle)" cuttle-egress systemd-resolved; do echo "-- $u"; sudo journalctl -b --no-pager -o short-monotonic -u "$u" | tail -n 25; done' 2>&1 | cut -c1-300 || true
}
trap 'code=$?; [ $code = 0 ] || { [ -z "${qemu:-}" ] || ! kill -0 "$qemu" 2>/dev/null || why_not; }; [ $code = 0 ] || for f in console.log serve.log caddy.log; do [ ! -e "$T/$f" ] || { echo "== the end of $f"; tail -n 30 "$T/$f"; }; done; kill $(jobs -p) 2>/dev/null; exit $code' EXIT

# new_disk makes the machine's disk, and a key for its login.
new_disk() {
  curl -fsS --proto '=https' --retry 3 -o base.img $image
  echo "$sum  base.img" | sha256sum -c
  qemu-img create -q -f qcow2 -b base.img -F qcow2 disk.qcow2 20G
  ssh-keygen -q -t ed25519 -N '' -f key
}

# The login is joe, who has sudo; user-data (seed.img) makes it.
opts=(-i key -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR -o ConnectTimeout=5)
vm() { ssh "${opts[@]}" -p 2222 joe@127.0.0.1 "$@"; }
in_vm() { vm bash /tmp/ci/guest-in-vm.sh "$@"; }
start() { # the machine's names and processor
  qemu-system-x86_64 -accel kvm -m 6144 -smp 4 -display none -monitor none -serial file:console.log \
    -drive file=disk.qcow2,if=virtio -drive file=seed.img,if=virtio,format=raw,readonly=on \
    -nic "user,model=virtio-net-pci,hostfwd=tcp:127.0.0.1:2222-:22${nic:-}" "$@" &
  qemu=$!
  for _ in $(seq 60); do vm true 2>/dev/null && break; kill -0 $qemu || die "qemu ended"; sleep 2; done
  vm cloud-init status --wait || [ $? = 2 ] || die "cloud-init" # 2: done, with a warning
  vm mkdir -p /tmp/ci
  scp -q "${opts[@]}" -P 2222 "$here"/guest-in-vm.sh "$here"/guest-hyperv-in-vm.sh "$here"/fake-agent.sh "$guest_test" joe@127.0.0.1:/tmp/ci/
}
stop() { vm sudo poweroff || true; wait $qemu; }
