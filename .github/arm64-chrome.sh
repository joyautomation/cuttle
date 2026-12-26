#!/usr/bin/env bash
# For CI's arm64 machines: GitHub's image has no Google Chrome, which one test
# of the sandbox starts as "google-chrome", as naut would find it. Playwright's
# Chromium, at the version of overlay's lockfile, stands in for it. --with-deps
# also installs the libraries that the gate's own browser needs.
set -euo pipefail
(cd overlay && npm ci && npx playwright install --with-deps chromium)
found=("$HOME"/.cache/ms-playwright/chromium-*/chrome-linux*/chrome)
[ "${#found[@]}" = 1 ] && [ -x "${found[0]}" ] || { echo "no single Chromium: ${found[*]}" >&2; exit 1; }
# No -f: if the image one day has a google-chrome of its own, this fails, which
# is better than quietly replacing the browser that the test is meant to find.
sudo ln -s "${found[0]}" /usr/local/bin/google-chrome
