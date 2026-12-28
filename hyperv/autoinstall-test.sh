#!/bin/bash
# Is autoinstall.yaml, with its blanks filled in, what cloud-init takes? Both the file and the part in it that is for
# the installed system. As a control, a broken one must fail.
set -euo pipefail
cd "$(dirname "$0")"
work=$(mktemp -d); trap 'rm -rf "$work"' EXIT
sed -e 's/@GUEST@/172.31.254.2/g; s/@HOST@/172.31.254.1/g; s/@RESOLVER@/192.0.2.1/g; s/@PUBKEY@/ssh-ed25519 AAAA cuttle-admin/g' autoinstall.yaml >"$work/whole"
! grep -E '@[A-Z]+@' "$work/whole"
python3 - "$work" <<'P'
import sys, yaml
w = sys.argv[1]
a = yaml.safe_load(open(w + "/whole"))["autoinstall"]
assert a["version"] == 1 and a["ssh"] == {"install-server": True, "allow-pw": False}
for name, change in ("inner", {}), ("broken", {"users": 7}):
    open(f"{w}/{name}", "w").write("#cloud-config\n" + yaml.safe_dump({**a["user-data"], **change}))
P
check() { cloud-init schema --config-file "$1"; }
check "$work/whole"
check "$work/inner"
! check "$work/broken" 2>/dev/null || { echo "a broken file passes"; exit 1; }
echo "all passed"
