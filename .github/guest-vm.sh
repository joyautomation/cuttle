#!/bin/bash
# CI's workflow "guest": `cuttle guest-setup` in a virtual machine with a fresh
# Ubuntu 24.04. guest-vm.sh CUTTLE NAUT GUEST_TEST
#
# The machine starts twice from one disk. First it has the names of a virtual
# machine on a Mac, so the script takes it for one, and so does the runner, which
# works in none yet. Then it is what it is, KVM, and the runner takes a request.
set -euo pipefail
[ "${CI:-}" = true ] || { echo "for CI only" >&2; exit 1; }
cuttle=$1 naut=$2 guest_test=$3
here=$(cd "$(dirname "$0")" && pwd)
image=https://cloud-images.ubuntu.com/releases/noble/release-20261213/ubuntu-24.04-server-cloudimg-amd64.img
sum=ce8aacfc51dca2628edf87901336f21d0443bb9961d8523e727f33d76c2c77e2
T=$(mktemp -d); cd "$T"
url=https://cuttle.test:8443

die() { echo "FAIL: $*" >&2; exit 1; }
step() { echo; echo "== $*"; }
trap 'code=$?; [ $code = 0 ] || for f in console.log serve.log caddy.log; do [ ! -e "$T/$f" ] || { echo "== the end of $f"; tail -n 30 "$T/$f"; }; done; kill $(jobs -p) 2>/dev/null; exit $code' EXIT

step "this machine is no guest: the script refuses it"
"$cuttle" guest-setup | cat >guest-setup.sh
code=0; sudo sh guest-setup.sh lima $url api-key >out 2>&1 || code=$?
cat out
[ $code = 1 ] && grep -qF "This is no lima guest" out && grep -qF "Nothing was changed." out || die "exit code $code"
[ ! -e /etc/cuttle ] && [ ! -e /opt/cuttle ] || die "it changed something"

step "the machine"
curl -fsS --proto '=https' --retry 3 -o base.img $image
echo "$sum  base.img" | sha256sum -c
qemu-img create -q -f qcow2 -b base.img -F qcow2 disk.qcow2 20G
ssh-keygen -q -t ed25519 -N '' -f key
# The login as Lima makes it: the Mac's user number, and a home with a second name.
cat >user-data <<U
#cloud-config
users:
  - name: joe
    uid: "501"
    homedir: /home/joe.guest
    shell: /bin/bash
    sudo: ALL=(ALL) NOPASSWD:ALL
    lock_passwd: true
    ssh_authorized_keys: ["$(cat key.pub)"]
write_files:
  - {path: /etc/cuttle-ci-vm, content: "a machine to throw away"}
runcmd:
  - ln -s joe.guest /home/joe.linux
  - usermod -aG systemd-journal joe
  - sh -c 'echo "10.0.2.2 cuttle.test" >>/etc/hosts'
U
cloud-localds seed.img user-data
opts=(-i key -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR -o ConnectTimeout=5)
vm() { ssh "${opts[@]}" -p 2222 joe@127.0.0.1 "$@"; }
in_vm() { vm bash /tmp/ci/guest-in-vm.sh "$1"; }
start() { # the machine's names and processor
  qemu-system-x86_64 -accel kvm -m 6144 -smp 4 -display none -monitor none -serial file:console.log \
    -drive file=disk.qcow2,if=virtio -drive file=seed.img,if=virtio,format=raw,readonly=on \
    -nic user,model=virtio-net-pci,hostfwd=tcp:127.0.0.1:2222-:22 "$@" &
  qemu=$!
  for _ in $(seq 60); do vm true 2>/dev/null && break; kill -0 $qemu || die "qemu ended"; sleep 2; done
  vm cloud-init status --wait || [ $? = 2 ] || die "cloud-init" # 2: done, with a warning
  vm mkdir -p /tmp/ci
  scp -q "${opts[@]}" -P 2222 "$here/guest-in-vm.sh" "$here/fake-agent.sh" "$guest_test" joe@127.0.0.1:/tmp/ci/
}
stop() { vm sudo poweroff || true; wait $qemu; }

start -cpu host,kvm=off -smbios "type=0,vendor=Apple Inc." -smbios "type=1,manufacturer=Apple Inc.,product=Apple Virtualization Generic Platform"
[ "$(vm systemd-detect-virt --vm)" = apple ] || die "the machine doesn't pass for an Apple one"
# As the page says it: the person unpacks the archive and prints the script there.
tar -C "$(dirname "$cuttle")" -cf - "$(basename "$cuttle")" | vm tar -xf -
vm './cuttle guest-setup | cat > ~/guest-setup.sh'
in_vm refusals
in_vm killed
in_vm setup
in_vm account
in_vm guards
in_vm copy

step "Cuttle on this machine, behind Caddy, as docs/Remote-runner.md has it"
"$cuttle" init --repo system.git --example remote-fleet
export CUTTLE_INSTANCE=dev-1 CUTTLE_TOKEN=not-a-secret-only-for-ci
"$cuttle" serve --repo "$T/system.git" --state "$T/state" --naut "$naut" --addr 127.0.0.1:8080 \
  --runner-addr 127.0.0.1:8081 --runner-origin $url >serve.log 2>&1 &
for _ in $(seq 180); do curl -fs -o /dev/null http://127.0.0.1:8080/_cuttle/login && break; sleep 1; done
grep -F "runners: --server" serve.log
cat >Caddyfile <<C
{
	skip_install_trust
	auto_https disable_redirects
}
$url {
	bind 127.0.0.1
	tls internal
	reverse_proxy 127.0.0.1:8081
}
C
XDG_DATA_HOME=$T/caddy XDG_CONFIG_HOME=$T/caddy caddy run --config Caddyfile >caddy.log 2>&1 &
root=$T/caddy/caddy/pki/authorities/local/root.crt
for _ in $(seq 30); do [ -s "$root" ] && break; sleep 1; done
"$cuttle" runner-token add --state state --name vm --out runner-token
echo sk-ant-api03-not-a-key-only-for-ci >anthropic-key

step "the keys, by the script's own line"
line=$(vm sudo sh guest-setup.sh lima $url api-key own-ca | sed -n 's/^  limactl shell <guest> //p')
[ -n "$line" ] || die "the script prints no line for the keys"
for f in runner-token=runner-token anthropic-key=anthropic-key root.crt=$root; do
  # limactl hands the words over as they are, and so does this text to ssh's shell.
  words=${line%" < <file>"}
  vm "${words//<name>/${f%%=*}}" <"${f#*=}"
done
vm "sudo sh -c 'cd ~cuttle/.config/cuttle && stat -c \"%U %a %s %n\" . *'"
in_vm starts
in_vm unguarded
stop

step "the same disk, as the machine that it is"
start -cpu host
[ "$(vm systemd-detect-virt --vm)" = kvm ] || die "it is still an Apple one"
in_vm booted

step "a request"
"$cuttle" service-token add --state state --name ci --out service-token
api() { curl -sS --fail-with-body -H "Authorization: Bearer $(cat service-token)" "$@"; }
api -F text="Say what the program does" -F refs='[{"kind":"reef-gap","id":"vm/1"}]' http://127.0.0.1:8080/_cuttle/service/v1/requests >request.json ||
  die "it doesn't take the request: $(cat request.json)"
id=$(jq -er .id request.json)
echo "$id"
for _ in $(seq 100); do
  state=$(api "http://127.0.0.1:8080/_cuttle/service/v1/requests/$id" | jq -r .state)
  case $state in review | failed | rejected | questions) break ;; esac
  sleep 3
done
[ "$state" = review ] || die "the request is $state"
# A round that failed on the runner also ends in review, so look for the agent's change.
git --git-dir system.git show "req/$id:units/scada/README.md" | grep -F "changed by CI's fake agent" || die "$id is in review without the agent's change"
echo "$id is in $state"
"$cuttle" runner-token revoke --state state --name vm
in_vm revoked
stop
echo; echo "all passed"
