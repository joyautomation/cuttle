#!/usr/bin/env bash
# The tests that need the claude CLI or apport, on GitHub's runner only: it
# shuts the runner's way to the model's API and changes its core_pattern.
# Every one of them must pass: a skip fails the job.
set -euo pipefail
[ "${GITHUB_ACTIONS:-}" = true ] || { echo "walls.sh changes the machine: GitHub's runner only" >&2; exit 2; }
command -v claude >/dev/null && command -v naut >/dev/null || { echo "claude and naut must be on PATH" >&2; exit 1; }
log=$RUNNER_TEMP/walls.log
die() { echo "walls: $*" >&2; exit 1; }

# No secret is here, and the tests answer for the API themselves. So that none
# of them can reach the real one anyway, its addresses are refused and its name
# leads to this machine.
ips=$(getent ahosts api.anthropic.com | awk '{print $1}' | sort -u)
[ -n "$ips" ] || die "api.anthropic.com has no address to shut"
for ip in $ips 160.79.104.0/23 2607:6bc0::/48; do
  case $ip in *:*) t=ip6tables ;; *) t=iptables ;; esac
  sudo "$t" -I OUTPUT -d "$ip" -j REJECT
done
printf '127.0.0.1 api.anthropic.com\n::1 api.anthropic.com\n' | sudo tee -a /etc/hosts >/dev/null
# Without -f, any answer at all is curl's success.
! curl -sS -o /dev/null --max-time 10 https://api.anthropic.com || die "api.anthropic.com still answers by name"
for ip in $ips; do
  ! curl -sS -o /dev/null --max-time 10 --resolve "api.anthropic.com:443:$ip" https://api.anthropic.com || die "api.anthropic.com still answers at $ip"
done

# passed <test>...: nothing was skipped, and each of these passed.
passed() {
  ! grep -E -- '--- SKIP: ' "$log" || die "a test was skipped"
  local t
  for t; do
    grep -qE -- "--- PASS: $t " "$log" || die "$t didn't pass here"
  done
}

# What handles a crash here, and after a failure what it did: the runner is
# gone once the job ends. Only text fields of a crash report, never its dump:
# this log is public.
handler() {
  echo "core_pattern: $(cat /proc/sys/kernel/core_pattern)"
  echo "core_pipe_limit: $(cat /proc/sys/kernel/core_pipe_limit)"
  echo "apport.service: $(systemctl is-active apport || true)"
}
why() {
  handler
  sudo tail -n 60 /var/log/apport.log || true
  ls -la /var/crash || true
  sudo dmesg | grep -iE 'core|apport' | tail -n 30 || true
  local f
  for f in /var/crash/_usr_share_apport_*.crash; do
    [ -e "$f" ] || continue
    echo "== $f"
    sudo awk '/^[^ ]/ { show = /^(ProblemType|ExecutablePath|Signal|Traceback):/ } show' "$f"
  done
}
# phase <function>: each runs whatever the one before it did, so that one run
# of the job says all that is wrong.
failed=
phase() {
  local rc
  set +e
  (set -e; "$1")
  rc=$?
  set -e
  [ "$rc" = 0 ] || { failed="$failed $1"; why; }
}

live_tests() {
  CUTTLE_REQUIRE_CLAUDE=1 go test -race -v -count=1 -timeout 15m -run '^TestLiveCLI' \
    ./internal/adapter/claude ./internal/sandbox 2>&1 | tee "$log"
  passed TestLiveCLI TestLiveCLICommandsOfTheBrief TestLiveCLICuttleCheck TestLiveCLIModels TestLiveCLINoNonStreamFallback TestLiveCLIOverBudget TestLiveCLISubscription \
    TestLiveCLITreeConfigIgnored TestLiveCLIWritesOnlyInTheTree
}

# The crash tests run with core dumps going to apport, as on a plain Ubuntu.
# The runner's own systemd-coredump takes the CLI's core too slowly for the
# test's control. Each phase is a subshell, so the trap puts core_pattern back
# however it ends.
to_apport() {
  old=$(cat /proc/sys/kernel/core_pattern)
  trap 'sudo sysctl -qw "kernel.core_pattern=$old"' EXIT
  sudo sysctl -w 'kernel.core_pattern=|/usr/share/apport/apport -p%p -s%s -c%c -d%d -P%P -u%u -g%g -F%F -- %E'
  sudo touch /var/log/apport.log
  # Empty, so that what an earlier crash wrote does not pass for this test's.
  sudo truncate -s 0 /var/log/apport.log
  sudo chmod 0644 /var/log/apport.log
}
# The test reads or relies on apport: with it never called it would prove little.
called() {
  grep -q . /var/log/apport.log && return
  # Seen once on arm64, cause not known: say what was so then, before
  # core_pattern is put back, and whether a line still comes.
  local i
  handler
  for i in $(seq 1 30); do
    sleep 1
    ! grep -q . /var/log/apport.log || { echo "a line came ${i} s late:"; head -n 20 /var/log/apport.log; break; }
  done
  ls -l --full-time /var/log/apport.log || true
  pgrep -af /usr/share/apport/ || echo "no apport process"
  sudo journalctl -b --no-pager --since "-5 min" | grep -iE 'apport|coredump|core_pattern|sysctl|out of memory' | tail -n 60 || true
  die "apport was never called"
}

cli_crash_test() {
  to_apport
  CUTTLE_REQUIRE_CLAUDE=1 go test -race -v -count=1 -timeout 10m -run '^TestRealCLICrash$' ./internal/sandbox 2>&1 | tee "$log"
  passed TestRealCLICrash
  called
}

apport_test() {
  to_apport
  CUTTLE_REQUIRE_APPORT=1 go test -race -v -count=1 -timeout 10m -run '^TestCoreDumpHandler$' ./internal/sandbox 2>&1 | tee "$log"
  passed TestCoreDumpHandler
  called
}

handler
before=$(cat /proc/sys/kernel/core_pattern)
phase live_tests
phase cli_crash_test
phase apport_test
[ "$(cat /proc/sys/kernel/core_pattern)" = "$before" ] || die "core_pattern wasn't put back"
[ -z "$failed" ] || die "failed:$failed"
