#!/bin/bash
# apt-install.sh [apt-get option...] PACKAGE...: installs Ubuntu's packages on a CI machine. A mirror that takes a
# connection and sends nothing would hold the job until its own limit, so each try has a time limit, and there are two.
set -euo pipefail
[ $# -gt 0 ] || { echo "usage: apt-install.sh [apt-get option...] PACKAGE..." >&2; exit 2; }
update=${APT_UPDATE_SECONDS:-90} install=${APT_INSTALL_SECONDS:-240}
opts=(-qq -o Acquire::http::Timeout=20 -o Acquire::https::Timeout=20 -o Acquire::Retries=2 -o DPkg::Lock::Timeout=60)

# As root, so that timeout may end apt-get and what it started.
apt() { local s=$1; shift; sudo DEBIAN_FRONTEND=noninteractive timeout -k 10 "$s" apt-get "${opts[@]}" "$@"; }
try() { apt "$update" update && apt "$install" install -y "$@"; }

try "$@" && exit 0
echo "::warning::apt-get failed or took too long; trying once more" >&2
sudo DEBIAN_FRONTEND=noninteractive timeout -k 10 60 dpkg --configure -a || true # a try that was ended can leave a package half installed
try "$@"
