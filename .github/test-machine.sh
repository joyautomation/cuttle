#!/usr/bin/env bash
# What the Go tests need of a CI machine, beside Go: a systemd user manager and
# naut at the pin. Later steps get it through $GITHUB_ENV.
set -euo pipefail
# For the sandbox's scope limits (TestBwrapOOM skips without one).
sudo loginctl enable-linger "$USER"
for _ in $(seq 1 50); do [ -S "/run/user/$(id -u)/bus" ] && break; sleep 0.2; done
{
  echo "XDG_RUNTIME_DIR=/run/user/$(id -u)"
  echo "DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/$(id -u)/bus"
} >> "$GITHUB_ENV"
# The commit that the diagram viewer is built from too. The tests that need naut
# or its source fail in CI without them, and don't skip.
repo=$(sed -n 's/^repo=//p' overlay/diagram/NAUTILUS_PIN)
commit=$(sed -n 's/^commit=//p' overlay/diagram/NAUTILUS_PIN)
src="$RUNNER_TEMP/nautilus"
git init -q "$src"
git -C "$src" fetch -q --depth 1 "$repo" "$commit"
git -C "$src" checkout -q FETCH_HEAD
(cd "$src" && go build -o "$RUNNER_TEMP/naut" ./cmd/naut)
{
  echo "CUTTLE_TEST_NAUT=$RUNNER_TEMP/naut"
  echo "CUTTLE_TEST_NAUT_SRC=$src"
  echo "CUTTLE_TEST_HMI_UNIT=$src/examples/lift-station"
} >> "$GITHUB_ENV"
