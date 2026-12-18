#!/bin/sh
# Cuttle's sandbox setup for Ubuntu 24.04. The owner's page is docs/Ubuntu-setup.md.
#
# Whoever has sudo writes this script to a file of their own, reads that file and
# runs that same file. ACCOUNT is the account that runs Cuttle:
#
#   sudo -u ACCOUNT cuttle sandbox-setup | cat > ~/cuttle-sandbox-setup.sh
#   less ~/cuttle-sandbox-setup.sh
#   sudo sh ~/cuttle-sandbox-setup.sh GROUP    install; do it all again after an update of bubblewrap
#   sudo sh ~/cuttle-sandbox-setup.sh --undo   take it all away again
#
# GROUP is a group that holds only the accounts that run Cuttle.
#
# Why: Ubuntu lets a program make user namespaces only if it has an AppArmor
# profile that says so. Cuttle's sandbox is made of them, through bubblewrap.
# This installs two files and changes nothing else. Ubuntu's own bubblewrap
# and its limit stay as they are:
#
#   /opt/cuttle/libexec/cuttle-bwrap   a copy of /usr/bin/bwrap that only root and GROUP can run
#   /etc/apparmor.d/cuttle-bwrap       a profile that lifts the limit for that copy
#
# What it opens: everyone in GROUP can make user namespaces through the copy,
# and Ubuntu's limit no longer holds for what runs inside Cuttle's sandbox, the
# agent's code included. There, bubblewrap itself turns user namespaces off.
set -eu
PATH=/usr/sbin:/usr/bin:/sbin:/bin
export PATH
umask 022

copy=/opt/cuttle/libexec/cuttle-bwrap
profile=/etc/apparmor.d/cuttle-bwrap
newprofile=/etc/apparmor.d/.cuttle-bwrap.new # AppArmor skips names with a dot first
limit=/proc/sys/kernel/apparmor_restrict_unprivileged_userns
loaded=/sys/kernel/security/apparmor/profiles
made=  # the directories this run made
half=  # the file under /opt it is writing

say() { echo "cuttle sandbox setup: $*"; }
stop() { say "$*" >&2; exit 1; }

profile_text() {
  cat <<'PROFILE'
abi <abi/4.0>,
include <tunables/global>
profile cuttle-bwrap /opt/cuttle/libexec/cuttle-bwrap flags=(unconfined) {
  userns,
}
PROFILE
}

# Only root may be able to change what is at the copy's path.
check_dir() {
  if [ -L "$1" ] || ! [ -d "$1" ] || [ "$(stat -c %u "$1")" != 0 ] || [ -n "$(find "$1" -maxdepth 0 -perm /022)" ]; then
    stop "$1 must be a directory that only root can write to.${2:-}"
  fi
}

is_loaded() {
  [ -e "$loaded" ] || return 1
  list=$(cat "$loaded") || stop "can't read $loaded, so can't tell whether the profile is loaded"
  case "
$list" in *"
cuttle-bwrap ("*) return 0 ;; esac
  return 1
}

# However a run ends, it leaves no half-made file or empty directory of its own.
tidy() {
  rm -f "$newprofile"
  [ -z "$half" ] || rm -f "$half"
  [ -z "$made" ] || rmdir $made 2>/dev/null || true
}

undo() {
  # The profile first: without it the copy has no exemption, whatever comes next.
  if is_loaded; then profile_text | apparmor_parser -K -R || true; fi
  rm -f "$profile" "$newprofile"
  if is_loaded; then stop "NOT undone: AppArmor still has the profile cuttle-bwrap loaded"; fi
  for d in /opt /opt/cuttle /opt/cuttle/libexec; do
    if ! [ -e "$d" ] && ! [ -L "$d" ]; then break; fi
    check_dir "$d" " The profile is gone, but nothing under /opt was touched: look there yourself"
  done
  rm -f "$copy" "$copy.new"
  rmdir /opt/cuttle/libexec /opt/cuttle 2>/dev/null || true
  say "undone"
  [ ! -e /opt/cuttle ] || say "/opt/cuttle stays, since it holds other files"
}

install_copy() {
  [ -n "$1" ] || stop "name a group that holds only the accounts that run Cuttle"
  entry=$(getent group -- "$1") || stop "there is no group $1"
  group=${entry%%:*} rest=${entry#*:*:}
  gid=${rest%%:*} members=${rest#*:}
  [ -e /usr/bin/bwrap ] || stop "bubblewrap isn't installed: sudo apt install bubblewrap"
  if [ -L /usr/bin/bwrap ] || ! [ -f /usr/bin/bwrap ] || [ "$(stat -c %u /usr/bin/bwrap)" != 0 ] || [ -n "$(find /usr/bin/bwrap -perm /022)" ]; then
    stop "/usr/bin/bwrap must be a file that only root can write to"
  fi
  if ! [ -e "$limit" ]; then
    say "this machine doesn't have Ubuntu's limit, so there is nothing to do"
    return
  fi
  if ! [ -d /etc/apparmor.d ] || ! command -v apparmor_parser >/dev/null; then
    stop "AppArmor's tools aren't here. Inside a container this setup can't help"
  fi

  trap tidy EXIT
  trap 'exit 1' HUP INT TERM
  for d in /opt /opt/cuttle /opt/cuttle/libexec; do
    if ! [ -e "$d" ] && ! [ -L "$d" ]; then mkdir -m 0755 "$d"; made="$d $made"; fi
    check_dir "$d"
  done

  # The profile gets its name only once AppArmor has taken it.
  rm -f "$newprofile"
  profile_text >"$newprofile"
  apparmor_parser -K -r "$newprofile" || stop "AppArmor doesn't take the profile, so nothing was installed. Inside a container this setup can't help"
  mv -fT "$newprofile" "$profile"

  # In one step, so a sandbox that starts meanwhile finds the old copy or the new one.
  half=$copy.new
  rm -f "$half"
  install -o root -g "$group" -m 0750 /usr/bin/bwrap "$half"
  mv -fT "$half" "$copy"

  say "done. Start Cuttle again."
  say "the group $group (gid $gid) can now make user namespaces through $copy."
  say "In it are the accounts listed as its members (${members:-none}) AND every account that has gid $gid as its primary group, which no such list shows."
}

main() {
  [ "$(id -u)" = 0 ] || stop "run this with sudo"
  [ $# -le 1 ] || stop "give one group, or --undo"
  if [ "${1:-}" = --undo ]; then undo; else install_copy "${1:-}"; fi
}

# Last, so a file that was cut short does nothing.
main "$@"
