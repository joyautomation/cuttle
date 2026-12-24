# Cuttle

Cuttle lets the people who run a plant ask for changes in plain words. You say what you want on the plant's own screen;
an AI agent (yours, on your own Claude account) writes the change, Cuttle checks it and runs it in a twin of the plant,
and you approve or reject it on a review card. An approved change goes live in the running plant, and every request
and decision stays in a git repository.

**Development stage.** It works on one Linux machine for one person. What it does not do yet is listed at the end.

This page takes a clean Ubuntu 24.04 machine to an example plant running, a first request filed with your own agent,
approved, and the change live. Count on an hour, most of it builds. Run the commands in one terminal, in order. If you open a new terminal, run the `export` lines again first (`PATH` and `DEMO`). Steps that need you (reading a file, signing in to Claude) are shown as commands too, but are described in the text around them.

## Install from a release

This works from the first release on; until there is one, build from source as below. A release has `cuttle` and `cuttle-mcp` for Linux on x86-64 and arm64, and `cuttle-mcp` alone for Mac and Windows. Take the version from the [releases page](https://github.com/joyautomation/cuttle/releases), and `arm64` for `amd64` on an arm64 machine:

```sh manual
v=v0.1.0 a=amd64
u=https://github.com/joyautomation/cuttle/releases/download/$v
curl -fsSLO $u/cuttle_${v}_linux_$a.tar.gz && curl -fsSLO $u/SHA256SUMS
sha256sum -c --ignore-missing SHA256SUMS
tar -xzf cuttle_${v}_linux_$a.tar.gz && ./cuttle version
```

`sha256sum` must print `OK` for the archive. That shows the download is whole. To check also that GitHub's workflow built it from this repository, with the [GitHub CLI](https://cli.github.com): `gh attestation verify cuttle_${v}_linux_$a.tar.gz --repo joyautomation/cuttle`. The archive's `THIRD_PARTY_LICENSES` has the license texts of the other people's code inside the programs.

The walk below has been run on x86-64 only, and its downloads are for it; on arm64 it is CI that runs the sandbox's tests. Cuttle still needs the other programs of step 1 (git, bubblewrap, naut and, for the runner, Claude Code), and step 3.

## 0. What you need

- Ubuntu 24.04 on the machine itself or a virtual machine (not a container), **x86-64 only** (the downloads below are for it), a login with `sudo`, and a browser on that same machine.
- Access to this repository and to the public Nautilus repository, through `git` over https.
- A Claude account with Claude Code (for step 6).

## 1. Install the tools

```sh
sudo apt-get update
sudo apt-get install -y git curl ca-certificates xz-utils build-essential bubblewrap
```

Cuttle needs Go 1.25 or later and Node 22, which Ubuntu 24.04's own packages are too old for. These download
from the official sites, check their sha256 (the values the sites publish for these two files), then unpack:

```sh
mkdir -p $HOME/cuttle-dl
(cd $HOME/cuttle-dl && curl -fsSLO https://go.dev/dl/go1.27.5.linux-amd64.tar.gz && curl -fsSLO https://nodejs.org/dist/v22.12.0/node-v22.12.0-linux-x64.tar.xz &&
  printf '%s  %s\n' 174b28eaedab04ef98bf14ee72d24122d14f66fcde618c76028b61d9f88fff91 go1.27.5.linux-amd64.tar.gz 22982235e1b71fa8850f82edd09cdae7e3f32df1764a9ec298c72d25ef2c164f node-v22.12.0-linux-x64.tar.xz | sha256sum -c -)
sudo tar -C /usr/local -xzf $HOME/cuttle-dl/go1.27.5.linux-amd64.tar.gz
sudo mkdir -p /usr/local/node && sudo tar -C /usr/local/node --strip-components=1 -xJf $HOME/cuttle-dl/node-v22.12.0-linux-x64.tar.xz
export PATH=$PATH:/usr/local/go/bin:/usr/local/node/bin
go version && node --version
```

You should see:

```text
go1.27.5.linux-amd64.tar.gz: OK
node-v22.12.0-linux-x64.tar.xz: OK
go version go1.27.5 linux/amd64
v22.12.0
```

## 2. Get the programs

Everything goes under `~/cuttle-demo`. Cuttle comes with a viewer built by Node, then Go; `naut` is the Nautilus
controller that runs the plant's units, built from the Nautilus commit this Cuttle was tested with.

```sh
export DEMO=$HOME/cuttle-demo
mkdir -p $DEMO/bin
git clone https://github.com/joyautomation/cuttle.git $DEMO/cuttle
(cd $DEMO/cuttle/overlay && npm ci && npm run build && npm run build:diagram)
(cd $DEMO/cuttle && go build -o $DEMO/bin/cuttle ./cmd/cuttle)
```

```sh
# this file names the Nautilus repository and commit (variables repo and commit) used below
. $DEMO/cuttle/overlay/diagram/NAUTILUS_PIN
git init -q $DEMO/nautilus
git -C $DEMO/nautilus fetch -q --depth 1 "$repo" "$commit"
git -C $DEMO/nautilus checkout -q FETCH_HEAD
(cd $DEMO/nautilus && go build -o $DEMO/bin/naut ./cmd/naut)
$DEMO/bin/naut version
```

You should see a line starting with:

```text
nautilus
```

`cuttle` and `naut` are now in `~/cuttle-demo/bin`.

## 3. Let Cuttle's sandbox start (once)

Cuttle runs the agent, its checks and the twins in a sandbox. Ubuntu 24.04 forbids that sandbox until an administrator
allows it for one group of accounts. The one setup is in [docs/Ubuntu-setup.md](docs/Ubuntu-setup.md); read "What it
opens" there first. For a trial on your own machine, use your login's own group (`id -gn`; it holds only you). **This lifts Ubuntu's limit for every program your login runs, not only Cuttle's.** On a machine others use, make an account of Cuttle's own first ("First: an account of its own" in that page).

```sh
sudo -u $USER $DEMO/bin/cuttle sandbox-setup | cat > ~/cuttle-sandbox-setup.sh
```

Read the file; the next command runs it as root:

```sh manual
less ~/cuttle-sandbox-setup.sh
```

```sh
sudo sh ~/cuttle-sandbox-setup.sh "$(id -gn)"
```

You should see:

```text
can now make user namespaces
```

## 4. Make the system repository

A system repository is a git repository that holds the plant: `system.yaml` and one folder per unit. This makes one
with the example plant `remote-fleet` (a SCADA unit and three field units that run simulated, no hardware). The path must not exist yet:

```sh
$DEMO/bin/cuttle init --repo $DEMO/system.git --example remote-fleet
```

You should see:

```text
made the system repo
```

## 5. Start Cuttle

`CUTTLE_TOKEN` is the password of the front page: any string of 16 or more characters that you will paste into
the sign-in page. This makes a random one the first time and keeps it in a file only you can read.

```sh
export CUTTLE_INSTANCE=dev-1   # the name of this plant in the example's system.yaml
[ -e $DEMO/sign-in-token ] || (umask 077; head -c 24 /dev/urandom | base64 | tr -d '/+=' > $DEMO/sign-in-token)
export CUTTLE_TOKEN=$(cat $DEMO/sign-in-token)
nohup $DEMO/bin/cuttle serve --repo $DEMO/system.git --state $DEMO/state --naut $DEMO/bin/naut > $DEMO/serve.log 2>&1 &
SERVE=$!
for i in $(seq 180); do curl -fs -o /dev/null http://127.0.0.1:8080/_cuttle/login && break; kill -0 $SERVE 2>/dev/null || break; sleep 1; done
cat $DEMO/serve.log
```

The wait takes up to a minute, while the plant's four units (small Nautilus programs, one per machine of the plant)
start; it stops at once if serve ends, and gives up after three minutes. You should see:

```text
cuttle serve: instance dev-1 on http://127.0.0.1:8080
```

If the log says something else, read it: a refusal naming "user namespaces" means step 3.

## 6. Connect your agent

The agent runs in a separate program, the runner, as you and on your Claude account. The runner accepts **only
Claude Code 2.1.346** (its handling of your login token is checked version by version), so install exactly that.
Claude Code updates itself, and an update would make the runner refuse to start; so keep a copy of the file for the
runner, which the updater doesn't touch:

```sh
curl -fsSL https://claude.ai/install.sh | bash -s 2.1.346
cp $HOME/.local/share/claude/versions/2.1.346 $DEMO/bin/claude
$DEMO/bin/claude --version
```

You should see:

```text
2.1.346 (Claude Code)
```

Now make a long-lived login token (it opens a browser to sign in to Claude and prints the token):

```sh manual
$DEMO/bin/claude setup-token
```

Copy the token it prints into a file that only you can read, and nowhere else:

```sh manual
(umask 077; cat > $DEMO/claude-token)
```

(paste the token, press Enter, then Ctrl-D). Then give the runner a token for Cuttle (once) and start it:

```sh
[ -e $DEMO/runner-token ] || $DEMO/bin/cuttle runner-token add --state $DEMO/state --name me --out $DEMO/runner-token --auth subscription
nohup $DEMO/bin/cuttle runner --server http://127.0.0.1:8080 --token-file $DEMO/runner-token --claude $DEMO/bin/claude --claude-token-file $DEMO/claude-token --naut $DEMO/bin/naut --state $DEMO/runner > $DEMO/runner.log 2>&1 &
sleep 10
cat $DEMO/runner.log
```

You should see:

```text
taking from http://127.0.0.1:8080
```

With any other Claude Code version the runner exits and says which version and what to install. It uses your Claude
account's allowance, and your agent reads the plant's values and programs, so read
[docs/MCP-setup.md](docs/MCP-setup.md)'s "Read this first" for what that means.

## 7. File a request and approve it

Open `http://127.0.0.1:8080/_cuttle/login` in a browser on this machine. It has to be this machine: each plant
screen is on a port of its own, which one SSH tunnel does not reach, and no remote way is tried on this page.

1. Paste the token (`cat $DEMO/sign-in-token`) and press **Sign in**.
2. Under **Plant screens** pick **scada**. The unit's own screen opens.
3. Press **+ Request**, write what you want, for example `Add a comment line to the top of fleet.st saying what the
   program does` (fleet.st is the SCADA unit's program), and press **Send request**.
4. Go back to the front page and open the request. The agent works, then Cuttle checks the change and starts a twin;
   after a few minutes the card says **review** (if it stays on "gating" or "working" for more than ten, look at `~/cuttle-demo/runner.log` and `serve.log`), with the change, the checks and a link to the twin.
5. Read the change. Press **Approve**. The card says **approved**, the request says **applied**, and the unit
   restarted on the new program.

The approved change is a commit in the system repository: `git -C ~/cuttle-demo/system.git log --oneline`.

To undo a change, press **Revert this change** on its card. That files a request of its own, which is checked and
approved like any other. If only rules or tests fail on it, its card offers **Approve although checks failed**: the plant
ran before the change that it takes out, and a check can be newer than that. A failed build, and a check that didn't
finish, can't be approved. The offer needs the `naut` of step 2, built from that commit in a clean clone: with a newer
one, or one built with `-tags` or without its commit in it (`-buildvcs=false`), all checks work as before, but failed ones
can't be approved.
`cuttle serve` looks up `--naut` for its checks once, when it starts: after you point it at another `naut`, a link too,
restart Cuttle.

## 8. Stop it, start it again

```sh manual
pkill -f "$DEMO/bin/cuttle"
pgrep -af "$DEMO/bin/naut"
```

The second line should print nothing; if it prints something, `pkill -f "$DEMO/bin/naut"`. To start again in a new
terminal, run the `export` lines of step 1 and 2 (`PATH`, `DEMO`), then the blocks of step 5 and step 6's last block.
They keep the sign-in token and the runner token you already have, and skip `init` (step 4). To remove the sandbox setup:
[docs/Ubuntu-setup.md](docs/Ubuntu-setup.md).

## What does not work yet

- **Development stage.** Formats and commands change without notice. Downloads, once there is a release, are the archives on the [releases page](https://github.com/joyautomation/cuttle/releases); there is no package for `apt` or another package manager.
- **One person.** One user, `admin`, signs in with one token. Nobody else can be added.
- **Linux only** for `cuttle` itself: Ubuntu 24.04, and a container does not work. This page has been run on x86-64
  only; on arm64, CI runs tests of the sandbox and of the gate. Releases have `cuttle-mcp` for Mac and Windows too.
  The runner needs Claude Code 2.1.346 exactly.
- **Screens are not checked as this page sets it up.** The gate opens a changed unit's screens only in a browser
  of its own, which no step above installs; without it the card says that they were not opened. To add it, run
  `$DEMO/bin/cuttle gate-browser install` (it downloads a pinned Chrome) and restart `cuttle serve`; `serve.log` then
  says whether it works on your machine. Even with it some screens are left out, and the card says so: open the twin
  and look before you approve.
- **Browser on the same machine only.** This page is for a browser on the machine that runs Cuttle. Reaching the plant screens from another machine is not covered yet: each is on a port of its own. [docs/MCP-setup.md](docs/MCP-setup.md)'s ways (Tailscale, a token copied with `scp`) connect an agent to the front's address; they do not open the plant screens.
- The example plant runs simulated; connecting real devices is not part of this page.

## More

- [Connect your own agent over MCP](docs/MCP-setup.md) (Claude Code, Claude Desktop, Codex)
- [Cuttle on Ubuntu 24.04](docs/Ubuntu-setup.md)
- [A runner on another machine](docs/Remote-runner.md)
