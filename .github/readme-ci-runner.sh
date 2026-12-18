# Sourced by CI's `readme` job after README step 6's runner block (so $DEMO, PATH are set).
# The runner of that block ran with the real Claude Code 2.1.346 and a dummy login token: it started (the block's
# text check saw "taking from"), and no request was filed, so it ran no agent.
# 1. Another Claude Code version is refused, with the version and the install command.
# 2. A script plays the agent for the browser walk, in place of Claude.
pkill -f "$DEMO/bin/cuttle runner"
sleep 2
printf '#!/bin/sh\necho "9.9.9 (Claude Code)"\n' > $DEMO/other-claude; chmod 755 $DEMO/other-claude
if $DEMO/bin/cuttle runner --server http://127.0.0.1:8080 --token-file $DEMO/runner-token --claude $DEMO/other-claude \
  --claude-token-file $DEMO/claude-token --naut $DEMO/bin/naut --state $DEMO/runner-refused > $DEMO/refused.log 2>&1; then
  echo "a runner on Claude Code 9.9.9 started"; exit 1
fi
cat $DEMO/refused.log
grep -F "is 9.9.9, and subscription mode runs only on [2.1.346]" $DEMO/refused.log
grep -F 'curl -fsSL https://claude.ai/install.sh | bash -s 2.1.346' $DEMO/refused.log
$DEMO/bin/cuttle runner-token add --state $DEMO/state --name ci --out $DEMO/ci-runner-token --auth api-key
nohup $DEMO/bin/cuttle runner --server http://127.0.0.1:8080 --token-file $DEMO/ci-runner-token --fake-agent "$GITHUB_WORKSPACE/.github/fake-agent.sh" --naut $DEMO/bin/naut --state $DEMO/runner-fake > $DEMO/runner-fake.log 2>&1 &
sleep 10
grep -F "taking from" $DEMO/runner-fake.log
