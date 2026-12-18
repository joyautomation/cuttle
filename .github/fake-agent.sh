#!/bin/sh
# CI's stand-in for Claude in README step 6: reads the brief on stdin, makes one harmless change.
cat >/dev/null
echo agent-running
echo "@turn"
printf '\n(* changed by CI'"'"'s fake agent *)\n' >> units/scada/README.md
echo "changed units/scada/README.md"
echo "@cost 0.01"
