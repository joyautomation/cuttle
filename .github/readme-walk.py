#!/usr/bin/env python3
"""Turns README.md's fenced blocks into one bash script, so CI runs the commands the page tells a newcomer to run.

  ```sh            a command block: run, in order, in one shell (so exports carry on)
  ```sh manual     needs a person (reads a file, signs in to Claude): not run
  ```text         what the block before it must print: every line must be in its output

Any other fence fails, so a new kind of block can't go unchecked. Options:
  --swap OLD=NEW  replace OLD by NEW in the run blocks; OLD must occur (so a rewritten
                  line can't silently stop being swapped)
  --before PATTERN=>CODE / --after PATTERN=>CODE
                  run CODE (shell) before or after the run block that contains PATTERN; PATTERN must occur
  --skip TEXT     leave out the run blocks that contain TEXT (local walks without sudo)
"""
import re, sys, shlex

def main():
    args = sys.argv[1:]
    swaps, skips, path, extra = [], [], "README.md", []
    while args:
        a = args.pop(0)
        if a == "--swap":
            old, _, new = args.pop(0).partition("=>")
            swaps.append((old, new))
        elif a in ("--before", "--after"):
            pat, _, code = args.pop(0).partition("=>")
            extra.append((a[2:], pat, code))
        elif a == "--skip":
            skips.append(args.pop(0))
        else:
            path = a
    text = open(path).read()
    blocks = re.findall(r"^```([^\n]*)\n(.*?)^```$", text, re.S | re.M)
    if text.count("```") != 2 * len(blocks):
        sys.exit("readme-walk: an unclosed or odd fence")
    out = ['set -euo pipefail', 'OUT=${WALK_OUT:?}; mkdir -p "$OUT"; N=0',
           'trap \'rc=$?; [ $rc = 0 ] || { echo "FAILED in README block $N:"; cat "$OUT/$N" 2>/dev/null; }\' EXIT']
    used, extra_used = set(), set()
    n = 0
    prev_run = None
    for info, body in blocks:
        info = info.strip()
        if info == "sh manual":
            prev_run = None
            continue
        if info == "text":
            if prev_run == "skipped":
                continue
            if prev_run is None:
                sys.exit("readme-walk: a ```text block that follows no run block")
            for old, new in swaps:
                body = body.replace(old, new)
            for line in body.splitlines():
                if line.strip():
                    out.append(f'grep -qF -- {shlex.quote(line)} "$OUT/{prev_run}" || {{ echo "block {prev_run} did not print: "{shlex.quote(line)}; exit 1; }}')
            continue
        if info != "sh":
            sys.exit(f"readme-walk: a fence marked {info!r}: use sh, sh manual or text")
        if any(s in body for s in skips):
            prev_run = "skipped"
            continue
        for i, (old, new) in enumerate(swaps):
            if old in body:
                body = body.replace(old, new)
                used.add(i)
        n += 1
        prev_run = n
        for k, (when, pat, code) in enumerate(extra):
            if when == "before" and pat in body:
                extra_used.add(k)
                out.append(f'N=x{n}b; echo "=== before README block {n}"; {{\n{code}\n}} > "$OUT/x{n}b" 2>&1; cat "$OUT/x{n}b"')
        out.append(f'N={n}; echo "=== README block {n}"; {{\n{body}}} > "$OUT/{n}" 2>&1; cat "$OUT/{n}"')
        for k, (when, pat, code) in enumerate(extra):
            if when == "after" and pat in body:
                extra_used.add(k)
                out.append(f'N=x{n}a; echo "=== after README block {n}"; {{\n{code}\n}} > "$OUT/x{n}a" 2>&1; cat "$OUT/x{n}a"')
    for i, (old, _) in enumerate(swaps):
        if i not in used:
            sys.exit(f"readme-walk: --swap text not found in any block: {old}")
    for k, (when, pat, _) in enumerate(extra):
        if k not in extra_used:
            sys.exit(f"readme-walk: --{when} pattern not found in any block: {pat}")
    print("\n".join(out))

main()
