#!/bin/bash
# CI: the escape tests with no_new_privs, as a runner in a guest runs, on an
# Ubuntu 24.04 with its limit on user namespaces. The exemption of the copy of
# bubblewrap must survive no_new_privs, and every wall must hold. It uses sudo
# and changes /opt and AppArmor's profiles: for a throwaway CI machine only.
set -euo pipefail
[ "${CI:-}" = true ] || { echo "for CI only" >&2; exit 1; }
cuttle=$1
limit=/proc/sys/kernel/apparmor_restrict_unprivileged_userns
sudo sysctl -q -w kernel.apparmor_restrict_unprivileged_userns=1
sudo chmod 0755 /opt # as GitHub's image has it, it's 0777; Ubuntu's own is 0755
"$cuttle" sandbox-setup | cat > ~/cuttle-sandbox-setup.sh
sudo sh ~/cuttle-sandbox-setup.sh "$(id -gn)"
setpriv --no-new-privs grep -x "NoNewPrivs:	1" /proc/self/status
! setpriv --no-new-privs /usr/bin/bwrap --ro-bind / / --unshare-all --unshare-user true || { echo "FAIL: the limit isn't on" >&2; exit 1; }
bash "$(dirname "$0")/escape-tests.sh" "$RUNNER_TEMP/escape-nnp" setpriv --no-new-privs go test -count=1 -v ./internal/sandbox
[ "$(cat $limit)" = 1 ] || { echo "FAIL: the limit went off meanwhile" >&2; exit 1; }
