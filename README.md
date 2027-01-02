# Reef

Reef lets the people who run a plant ask for changes in plain words. You say what you want on the plant's own screen;
an AI agent (yours, on your own Claude account) writes the change, Reef checks it and runs it in a twin of the plant,
and you approve or reject it on a review card. An approved change goes live in the running plant, and every request
and decision stays in a git repository.

**Development stage.** It works on one Linux machine for one person. What it does not do yet is listed at the end.

This page takes a clean Ubuntu 24.04 machine to an example plant running, a first request filed with your own agent,
approved, and the change live. Count on an hour, most of it builds. Run the commands in one terminal, in order. If you open a new terminal, run the `export` lines again first (`PATH` and `DEMO`). Steps that need you (reading a file, signing in to Claude) are shown as commands too, but are described in the text around them.

## With a release, or from source

You can download `reef` from the [releases page](https://github.com/joyautomation/reef/releases) or build it from this repository. Steps 1 and 2 say what differs; the rest of the page is the same. A release is read with its own README: after the clone in step 2 it is `~/reef-demo/reef/README.md`. A release has `reef` and `reef-mcp` for Linux on x86-64 and arm64 (this page is for x86-64), `reef-mcp` alone for Mac and Windows, and in each archive `THIRD_PARTY_LICENSES`, the license texts of the other people's code inside the programs.

## 0. What you need

- Ubuntu 24.04 on the machine itself or a virtual machine (not a container), **x86-64 only** (the downloads below are for it), a login with `sudo`, and a browser on that same machine.
- Access to this repository and to the public Nautilus repository, through `git` over https.
- A Claude account with Claude Code (for step 6).

## 1. Install the tools

```sh
sudo apt-get update
sudo apt-get install -y git curl ca-certificates xz-utils build-essential bubblewrap
```

Go (1.25 or later) builds `naut` in step 2, and Reef itself if you build from source. Ubuntu 24.04's own
package is too old. This downloads it from the official site, checks its sha256 (the value the site publishes for
this file), then unpacks:

```sh
mkdir -p $HOME/reef-dl
(cd $HOME/reef-dl && curl -fsSLO https://go.dev/dl/go1.27.5.linux-amd64.tar.gz &&
  printf '%s  %s\n' 174b28eaedab04ef98bf14ee72d24122d14f66fcde618c76028b61d9f88fff91 go1.27.5.linux-amd64.tar.gz | sha256sum -c -)
sudo tar -C /usr/local -xzf $HOME/reef-dl/go1.27.5.linux-amd64.tar.gz
export PATH=$PATH:/usr/local/go/bin
go version
```

You should see:

```text
go1.27.5.linux-amd64.tar.gz: OK
go version go1.27.5 linux/amd64
```

**Only to build from source** (with a release, skip this block): Node 22, which builds Reef's viewer.

```sh
(cd $HOME/reef-dl && curl -fsSLO https://nodejs.org/dist/v22.12.0/node-v22.12.0-linux-x64.tar.xz &&
  printf '%s  %s\n' 22982235e1b71fa8850f82edd09cdae7e3f32df1764a9ec298c72d25ef2c164f node-v22.12.0-linux-x64.tar.xz | sha256sum -c -)
sudo mkdir -p /usr/local/node && sudo tar -C /usr/local/node --strip-components=1 -xJf $HOME/reef-dl/node-v22.12.0-linux-x64.tar.xz
export PATH=$PATH:/usr/local/node/bin
node --version
```

You should see:

```text
node-v22.12.0-linux-x64.tar.xz: OK
v22.12.0
```

## 2. Get the programs

Everything goes under `~/reef-demo`: `reef`, and `naut`, the Nautilus controller that runs the plant's
units, built from the Nautilus commit this Reef was tested with.

```sh
export DEMO=$HOME/reef-demo
mkdir -p $DEMO/bin
```

Now get `reef`, in **one** of two ways.

**From source** (a viewer built by Node, then Go):

```sh
git clone https://github.com/joyautomation/reef.git $DEMO/reef
(cd $DEMO/reef/overlay && npm ci && npm run build && npm run build:diagram)
(cd $DEMO/reef && go build -o $DEMO/bin/reef ./cmd/reef)
```

**With a release:** put the newest version from the [releases page](https://github.com/joyautomation/reef/releases) in `v`. The clone is of the same version: it names the Nautilus commit, and has the README and docs that go with it.

```sh manual
v=v0.2.0 a=amd64
u=https://github.com/joyautomation/reef/releases/download/$v
(cd $HOME/reef-dl && curl -fsSLO $u/reef_${v}_linux_$a.tar.gz && curl -fsSLO $u/SHA256SUMS &&
  sha256sum -c --ignore-missing SHA256SUMS && tar -xzf reef_${v}_linux_$a.tar.gz) &&
  cp $HOME/reef-dl/reef $HOME/reef-dl/reef-mcp $DEMO/bin/ &&
  git clone --branch $v https://github.com/joyautomation/reef.git $DEMO/reef &&
  $DEMO/bin/reef version
```

`sha256sum` must print `OK` for the archive (the download is whole), and the last line your version. git's note about a "detached HEAD" is expected. You can also check that GitHub's workflow built the archive from this repository. That needs a current GitHub CLI from [cli.github.com](https://cli.github.com) (Ubuntu's `gh` package is too old), signed in with `gh auth login`: `gh attestation verify ~/reef-dl/reef_${v}_linux_$a.tar.gz --repo joyautomation/reef`.

**Both ways go on here:**

```sh
# this file names the Nautilus repository and commit (variables repo and commit) used below
. $DEMO/reef/overlay/diagram/NAUTILUS_PIN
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

**If units ran with a naut before 0.25.0, two things change at their next start,** without a change of yours and without an
approval. Reef starts a unit anew at each apply, each revert and each start of its own, so look at both before you update:

- **A PID that is in automatic at the start begins at its `CV_MAN`.** Before, it began at what the proportional term gave.
  With nothing at `CV_MAN` that is 0, or `CV_MIN` if that is higher, and the loop can take about `1/KI` seconds to come back.
  Give `CV_MAN` an output that is safe to start from. An alarm on `SAT_HI` or `SAT_LO` can also come where none came before.
- **What a function block declares `VAR RETAIN` is kept in every instance**, and so is a structure that holds such a block,
  when the unit has a `retain:` section. Before, only an instance that was declared `VAR RETAIN` itself was kept. The first
  start after the update still begins from the initial values. A block that has to start over each time declares the variable
  in a plain `VAR`.

`reef` and `naut` are now in `~/reef-demo/bin`.

## 3. Let Reef's sandbox start (once)

Reef runs the agent, its checks and the twins in a sandbox. Ubuntu 24.04 forbids that sandbox until an administrator
allows it for one group of accounts. The one setup is in [docs/Ubuntu-setup.md](docs/Ubuntu-setup.md); read "What it
opens" there first. For a trial on your own machine, use your login's own group (`id -gn`; it holds only you). **This lifts Ubuntu's limit for every program your login runs, not only Reef's.** On a machine others use, make an account of Reef's own first ("First: an account of its own" in that page).

```sh
sudo -u $USER $DEMO/bin/reef sandbox-setup | cat > ~/reef-sandbox-setup.sh
```

Read the file; the next command runs it as root:

```sh manual
less ~/reef-sandbox-setup.sh
```

```sh
sudo sh ~/reef-sandbox-setup.sh "$(id -gn)"
```

You should see:

```text
can now make user namespaces
```

## 4. Make the system repository

A system repository is a git repository that holds the plant: `system.yaml` and one folder per unit. This makes one
with the example plant `remote-fleet` (a SCADA unit and three field units that run simulated, no hardware). The path must not exist yet:

```sh
$DEMO/bin/reef init --repo $DEMO/system.git --example remote-fleet
```

You should see:

```text
made the system repo
```

### Or start with nothing

Leave out `--example` for a plant with no unit in it, and describe your own. Run this in place of the command above:

```sh manual
$DEMO/bin/reef init --repo $DEMO/system.git
```

Steps 5 and 6 stay the same (no unit starts in step 5). Then sign in to the front page, press **+ Request** and say what the
plant should be, one thing at a time: "A drinking water tank, 5 m high. The town draws from it. Show me the level." The agent
may ask first, for example how wide the tank is. Look at the new unit in its twin before you approve it, and send the next
request when it is applied. Everything runs simulated. Step 7 is about the example plant; how its card works is the same for yours.

To take a unit away, ask for it: "Take the unit tank away." Its card has a red flag that says which instance `system.yaml` has the unit on, what becomes of
its saved values, and which units read its tags by a Sparkplug import. A unit's tests can go only together with the whole unit, and not in a
request that also adds a unit: that would look the same as a new name with weaker tests. So to replace a unit, first take the old
one away, and then ask for the new one.

## 5. Start Reef

`REEF_TOKEN` is the password of the front page: any string of 16 or more characters that you will paste into
the sign-in page. This makes a random one the first time and keeps it in a file only you can read.
Behind a proxy on this machine, all browsers together have 8 failed tries a minute, and each address 4 of them.

```sh
export REEF_INSTANCE=dev-1   # the name of this plant in the example's system.yaml
[ -e $DEMO/sign-in-token ] || (umask 077; head -c 24 /dev/urandom | base64 | tr -d '/+=' > $DEMO/sign-in-token)
export REEF_TOKEN=$(cat $DEMO/sign-in-token)
nohup $DEMO/bin/reef serve --repo $DEMO/system.git --state $DEMO/state --naut $DEMO/bin/naut > $DEMO/serve.log 2>&1 &
SERVE=$!
for i in $(seq 180); do curl -fs -o /dev/null http://127.0.0.1:8080/_reef/login && break; kill -0 $SERVE 2>/dev/null || break; sleep 1; done
cat $DEMO/serve.log
```

The wait takes up to a minute, while the plant's four units (small Nautilus programs, one per machine of the plant)
start; it stops at once if serve ends, and gives up after three minutes. You should see:

```text
reef serve: instance dev-1 on http://127.0.0.1:8080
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

(paste the token, press Enter, then Ctrl-D). Then give the runner a token for Reef (once) and start it:

```sh
[ -e $DEMO/runner-token ] || $DEMO/bin/reef runner-token add --state $DEMO/state --name me --out $DEMO/runner-token --auth subscription
nohup $DEMO/bin/reef runner --server http://127.0.0.1:8080 --token-file $DEMO/runner-token --claude $DEMO/bin/claude --claude-token-file $DEMO/claude-token --naut $DEMO/bin/naut --state $DEMO/runner > $DEMO/runner.log 2>&1 &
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

Open `http://127.0.0.1:8080/_reef/login` in a browser on this machine. It has to be this machine: each plant
screen is on a port of its own, which one SSH tunnel does not reach, and no remote way is tried on this page.

1. Paste the token (`cat $DEMO/sign-in-token`) and press **Sign in**.
2. Under **Plant screens** pick **scada**. The unit's own screen opens.
3. Press **+ Request**, write what you want, for example `Add a comment line to the top of fleet.st saying what the
   program does` (fleet.st is the SCADA unit's program), and press **Send request**.
4. Go back to the front page and open the request. The agent works, then Reef checks the change and starts a twin;
   after a few minutes the card says **review** (if it stays on "gating" or "working" for more than ten, look at `~/reef-demo/runner.log` and `serve.log`), with the change, the checks and a link to the twin.
   The twin runs with `naut run --sim-only`, a second barrier under the sandbox: no device is connected and nothing real is
   reached. The card says where that makes it differ from the plant.
   At most 4 requests have a twin at once (`reef serve --max-twins`), and none starts while the machine has less than 1 GiB of memory left for each of its
   units and 1 GiB more, beside what the running twins may still take up to their limits: a twin must not cost a running unit its memory. A memory limit on the user's systemd manager, its `app.slice` or what is above them counts too, one on Reef's own unit doesn't: the twins don't run in it. The card says why there is none then.
5. Read the change. Press **Approve**. The card says **approved**, **applying**, then **applied**, and the unit restarts on the
   new program. **approved** can pass too quickly to be seen.

The approved change is a commit in the system repository: `git -C ~/reef-demo/system.git log --oneline`.

When a request is too big for one change, the agent can propose a list of steps instead. The list says **a plan to approve**,
and the card shows the steps. Reword, move or remove them, then press **Approve this list**. That approves no change. The
request is then **planned**: Reef files step 1 at once, and each next one by itself when the step before it is applied, also after
a restart. Each step is a request of its own, with its own checks, its own approval and its own budget. The plan stops when a step
is rejected, withdrawn, fails or is taken out by a revert. Its card then offers to file that step again, to reword it, to leave it out
or to end the plan. **Stop the plan** stops it at any time: a step that is filed already goes on, and is yours to withdraw.

To undo a change, press **Revert this change** on its card. It takes out only that change: later ones stay, and the card
names them. That files a request of its own, which is checked and approved like any other. With later changes in it, that
mix has not run on the plant before, and the card says so. When a later change overlaps with it, the change can't be taken
out alone. The card then finds what has to go with it, names that, and offers **Revert all 3 together** (or however many
they are, up to 8): one request, one approval and one restart for all of them. It files exactly what the card named, or
nothing if that has changed meanwhile. If a revert has to go with it, the older change that it took out comes back, and
the card names that one. If more than 8 would have to go, the card names the newest: take them out one at a time from
there. When nothing overlaps but later changes to the same file may need this one, the card also offers **Revert with 2
later changes too** (or however many). That takes out **all** later changes to its files but reverts, not only those that
need it. With no such offer, as when `main` was changed by hand, the card names the later changes to the same file,
and not each of them has to be in the way. Whole items that
the change added to a list in a YAML file, such as tags, can be taken out also when the items beside them changed later,
as long as they are still there as the change left them. (Not in a list within an item of another list, nor in one
written as `[a, b]`.) When main no
longer has the change, the card says so, and which revert took it out, if one did.
[Before you go back to an older version of Reef](#an-older-version-of-reef), let no revert of several changes be open.
If only rules or tests fail on the revert, its card offers **Approve although checks failed**: a check can be newer
than what the plant ran before the change. A failed build, and a check that didn't finish, can't be approved. The offer
needs the `naut` of step 2, built from that commit in a clean clone: with a newer one, or one built with `-tags` or
without its commit in it (`-buildvcs=false`), all checks work as before, but failed ones can't be approved.
A newer naut can also bring errors that can't be approved. So a revert to a version that once passed can be refused after an
update: naut 0.25.0 has `retain/no-store` (a tag says `retain: true`, and `nautilus.yaml` has no `retain:` section) and
`style/error` (the style file can't be read, or has something in it that naut doesn't know). The card names the rule and the
file. File a change that does what the revert was for and mends that file too.
When a unit keeps back a warning that naut would have given, and naut says so, the checks fail and name the rule and the file,
on a revert too (`reef/warnings-off`). That is so for `check: disable:` in `nautilus.yaml`, `@allow` in a screen's page and
`"allow"` in its mimic. Only `hmi/render-blocked` may be switched off. **Of some naut doesn't say so, and Reef can't know:** an
`@allow` in a program or on a tag's entry, and under `check: disable:` the rules about the structure of ladder and charts
(`LD005`, say), the I/O list (`IO…`), the requirements (`REQ…`), a deploy target (`logix/…`, `siemens/…`) and
`docs/intro-not-rendered`. Only the change's own lines show those.
When a unit didn't take a change, the card says so, and what the unit runs now. **Try again** on that card puts the same
commit on the plant once more, without new checks or a new approval: on the units that lack it, while no newer change has been
on its way there and no revert of it is open. If Reef ends before that try has a result, each start of Reef makes it again
until there is one.

A start of Reef doesn't try a failed change again: the unit starts on the version that it ran before, and the front page
and the card say so. A unit that failed only because something else wasn't up yet (a server that was still booting, say) needs
that click too. If the older version doesn't start either, the unit is down, and nothing newer is tried in its place.
Some failed changes are still tried without a click:

- by the next change that is approved, whatever it is about: it brings along what `main` has and a unit doesn't run, and its card
  says so, with a link, for each unit that didn't take a change and that the approval gives another version;
- at a start, on a unit that is new in the change and so has no older version;
- at a start, on a unit that the change was never tried on, as no copy of its saved values could be made: it wasn't stopped for
  the change, or an earlier start left it on its older version. If the change fails then, later starts don't try it again. A
  start that can make no copy either hasn't tried it, so the next start does, as long as there is no room;
- at a start, when it isn't known that the older version wrote the unit's saved values last. If the change fails again, the
  unit goes back;
- at a start, when Reef ended before the result of an apply was saved.

`reef serve` looks up `--naut` once, when it starts, and its checks and its units both use the file it found. After you
point it at another `naut`, a link too, restart Reef; that restarts the units as well. Until then they all go on with the
old one. If that file is gone or can't be executed, and `--naut` leads to another that can be, a unit still starts, from
that one, which the checks haven't looked at. A file replaced in place is started from its old path, and Reef only says
so; one rewritten in place with the same size and time isn't noticed. The front page, each card and the log of
`reef serve` say when `--naut` leads elsewhere or the checked file is no longer as it was, and failed checks can't be
approved until the restart.

`reef serve --remote <url>` pushes every approved change to a git server of yours before it goes onto the plant. It
waits for the checks you name with `--remote-ci-check`; for a git server without CI, give `--remote-no-ci`
([what that gives up](docs/Git-server.md#a-git-server-without-ci)). A revert
can go the other way round, with **Apply now, push later** on its card. Read
[docs/Git-server.md](docs/Git-server.md) first: until the push is through, there are two things not to do.

## 8. Stop it, start it again

```sh manual
pkill -f "$DEMO/bin/reef"
sleep 10
pgrep -af "$DEMO/bin/naut"
```

The last line should print nothing; if it prints something, `pkill -f "$DEMO/bin/naut"`. To start again in a new
terminal, run the `export` lines of step 1 and 2 (`PATH`, `DEMO`), then the blocks of step 5 and step 6's last block.
They keep the sign-in token and the runner token you already have, and skip `init` (step 4). To remove the sandbox setup:
[docs/Ubuntu-setup.md](docs/Ubuntu-setup.md).

## 9. Update to a newer release

This is for a release, not for a build from source. Stop Reef first (the block in step 8), and use a terminal that
has the `export` lines of steps 1 and 2 (`PATH`, `DEMO`). Put the new version in `v`:

```sh manual
v=v0.2.0 a=amd64
u=https://github.com/joyautomation/reef/releases/download/$v
(cd $HOME/reef-dl && curl -fsSLO $u/reef_${v}_linux_$a.tar.gz && curl -fsSLO $u/SHA256SUMS &&
  sha256sum -c --ignore-missing SHA256SUMS && tar -xzf reef_${v}_linux_$a.tar.gz) &&
  cp $HOME/reef-dl/reef $HOME/reef-dl/reef-mcp $DEMO/bin/ &&
  git -C $DEMO/reef fetch -q --tags origin &&
  git -C $DEMO/reef checkout -q $v &&
  $DEMO/bin/reef version
```

The last line should be the new version. Then run step 2's **Both ways go on here** block again, which builds the
`naut` that this version names, and start as step 8 says: the block of step 5 and the last block of step 6. Do not run
`init` (step 4) again: your system repository, its history, saved values and tokens stay. Sign in again in the browser,
as after every restart of `reef serve`. If the new release's README (now `$DEMO/reef/README.md`) names another Go
or Claude Code version in step 1 or 6, install that one before you build and start.

### Upgrading from v0.1.3 or earlier

Those versions are [from before the app was named Reef](#from-before-the-app-was-named-reef), and their state folder and
repository can't be used on. Read that first. What follows holds for a `system.yaml` that you copy into the new repository.

One unit now runs on one instance, and Reef runs only as the builder of its `system.yaml`. A `system.yaml` that
worked before can be refused. **When it is, `reef serve` exits and starts no units.** Its message says which it is:

| The message says | What to edit |
|---|---|
| a unit `is assigned to` two instances | Leave the unit under `assign:` once. |
| `only one instance can be the builder` | Keep one `{ role: builder, ... }` under `roles:`. |
| there are several instances `and none is the builder` | Add `{ role: builder, on: <name> }` under `roles:`, naming the instance that runs Reef. |
| `no instance is named` your `REEF_INSTANCE` | Set `REEF_INSTANCE` to one of the names it lists. |
| your instance `is not the builder` | Run Reef as the builder, or give this instance the builder role. |

A second machine that runs its own units with its own `reef serve` today **stops running them after the upgrade**:
without more, only the builder is served. To have it follow the builder, see
[An instance that follows the builder](docs/Git-server.md#an-instance-that-follows-the-builder).

To edit `system.yaml`, stop Reef and change it through a clone of the system repository (with the `DEMO` of step 2):

```sh manual
git clone -q $DEMO/system.git $DEMO/system-edit
```

Edit `$DEMO/system-edit/system.yaml` as the table says, then push it and start Reef again:

```sh manual
cd $DEMO/system-edit && git -c user.name=admin -c user.email=admin@localhost commit -qam 'system.yaml: fit for the new release' && git push -q origin HEAD:main
```

With a git server (`--remote`), that is not enough: Reef starts on the server's `main`, which still has the old
`system.yaml`, and starts no units. Before starting Reef, push the same commit to the git server's `main` too, as
somebody who may push there: `git push <git server url> HEAD:main`, from `$DEMO/system-edit`.

If `main` is protected there, push the commit to another branch and merge it through a pull request, with a merge
commit (not squashed or rebased). Then bring the merge back before starting Reef, from `$DEMO/system-edit`:
`git pull -q --ff-only <git server url> main && git push -q origin HEAD:main`.

The steps were run without a git server, and with a `file://` one: the plain push, and a merge commit made with
`git merge` in place of a pull request.

A change that would rename the builder's instance, or give the builder's role to another one, can't be approved. With signed
go-ahead records the newest one says who builds, and the role in `system.yaml` counts only as long as there is none. Everybody signs
in once more after the upgrade, since each instance now has a session of its own. The card and
the agent name a unit on another instance as not confirmed, never as applied. A program that waits for the state
`applied` must also take `applied-here` and `unconfirmed`. `unconfirmed` says that no unit here was given the change, and
that units on other instances can run it.

A change that goes from one instance to the next is `applying` for a service until the last one has it, and
`apply-failed` while it stands still on the way. That isn't always the last state: when a person has it tried again it is
`applying` once more, and then `applied`.

A change can touch only units that `system.yaml` gives to no instance. The card and the agent then say **merged**, not
applied, and name them. If a later change gives such a unit to an instance, it runs there with this change in it, and
the card of this one still says merged. A program that waits for `applied` over MCP must take `merged` too. A service
still reads `applied` there: it says that Reef has finished with the change. The result's list `unassigned` says
which units nothing ran at that time, so look at it before you call a unit changed.

## What does not work yet

- **Development stage.** Formats and commands change without notice. Downloads are the archives on the [releases page](https://github.com/joyautomation/reef/releases); there is no package for `apt` or another package manager.
- **One person.** One user, `admin`, signs in with one token. Nobody else can be added.
- **Linux only** for `reef` itself: Ubuntu 24.04, and a container does not work. This page has been run on x86-64
  only; on arm64, CI runs tests of the sandbox and of the gate. Releases have `reef-mcp` for Mac and Windows too.
  The runner needs Claude Code 2.1.346 exactly, and doesn't start in a virtual machine on Apple's virtualization
  ([why](docs/Remote-runner.md#in-a-virtual-machine-on-a-mac)).
- **WSL is not supported.** An agent that breaks out of the sandbox there can reach your Windows files and programs.
  Don't use Reef in WSL on a PC that can reach a plant.
- **Screens are not checked as this page sets it up.** The gate opens a changed unit's screens only in a browser
  of its own, which no step above installs; without it the card says that they were not opened. To add it, run
  `chmod go-w ~/.local ~/.local/share` (the browser is refused where your group can write, as Claude Code's installer
  may have left those folders), then `$DEMO/bin/reef gate-browser install` (it downloads a pinned Chrome). No restart
  is needed: the gate looks again before it opens screens, 10 minutes after its last look at the earliest. A restart
  of `reef serve` looks at once. `serve.log` says whether it works, and names any libraries to install. Even with it some screens are left out, and the card says so: open the twin
  and look before you approve.
- **Browser on the same machine only.** This page is for a browser on the machine that runs Reef. Reaching the plant screens from another machine is not covered yet: each is on a port of its own. [docs/MCP-setup.md](docs/MCP-setup.md)'s ways (Tailscale, a token copied with `scp`) connect an agent to the front's address; they do not open the plant screens.
- **A unit without `retain:` saves no values.** If its `nautilus.yaml` has no `retain:` section, a value that you write
  on the unit is back at its initial value after every restart. The example's three field units are such. The checks on
  the card warn of each setpoint that a change brings into such a unit, and only count those that were there before.
- **Keep few tabs in view.** With six or more tabs or windows of Reef visible at once, a page may not load, and a
  press on a button such as **Approve** may answer "No answer from Reef". Hidden tabs are fine.
- **Saved values can be lost when a change gives a tag another type.** If the saved value (a setpoint, say) doesn't fit
  the new type, the unit starts with that tag at its initial value; a struct with one such member starts whole at its
  initial value. A value whose tag the change renames or removes is dropped too. After the apply the card lists what was
  not taken over, with the old values, for as long as Reef keeps them (the last 20 starts of a unit). Reverting the
  change doesn't bring a value back by itself. That also holds for a change that takes out the unit's `retain:` section,
  or has it name another file than `retain.json`: once that version runs, Reef sets the saved values aside, in a copy.
  A later version that saves again, a revert too, starts from its initial values, not from the old ones. The card
  says so before you approve.
  A unit that was deleted and is made again under the same name with other files is another unit: it starts from its own
  initial values, the card says so, and the old ones are set aside in the same way. That also holds for a unit that still runs, on an instance
  that was off, or got both changes at once. A revert of the deletion brings the unit back with its values: it is the same unit if its files
  are those from just before it was deleted, or those of the version that saved the values. If the first start of the other unit fails, the old values
  go back to their place, unless their copy is damaged or can't be read, or the disk has no room for them: then they stay out, and the result says so.
  It is the same if Reef was killed while it put values back, and can't finish that at its next start: the unit goes on with what the failed
  version left, as that version's values. If Reef can't tell (the history of `main` is cut off or was rewritten), the unit starts with the old values: the card
  of a change that makes it again has its red flag, and the result says that it couldn't be told. If that start fails, what was saved before it
  goes back to its place too.
  A unit that was only taken off its instance goes on with what it had saved there. The card says when Reef last wrote those values,
  which isn't when somebody last changed one, and
  Reef doesn't know whether the unit has run on another instance since.
  The card of the revert lists
  the values that the change lost and that differ now, the old one and what is saved now, for as long as Reef has that
  list. (A revert of several changes lists what each of them lost. A value that two of them lost is there twice, each with
  the change that lost it, the one from before all of them first. Only one of the two can be ticked.) It says so when Reef can't tell what is saved now, or whether anything was lost. Tick an old value there and
  the unit starts the revert with it; what you don't tick stays as it is now, or starts from its initial value if the version that runs saves nothing. If what is saved changes before you
  approve, the approval is refused once and that value is unticked. If it changes after, it stays, and the result says
  so. A revert that fails puts the unit back with what it had. If Reef dies while a revert with ticked values is being
  applied, and is back only after more than 10 minutes, the unit goes on with what the failed revert left, as after any
  change, but Reef takes out the old values that it put in. One that changed since stays. So does the
  same value if a person has entered it since, where naut notes that: on a setpoint that is a number or a BOOL with
  `init`, or a member of an instance with an initial value in the project; in both only where that initial value is not
  the old one. Anywhere else (a struct, a TIME or a STRING setpoint, a setpoint without `init`, a program's variable)
  Reef can't tell it from its own and takes it out too. If the version before the revert can't be
  started at all then, the old values stay for its next start. They also stay if the revert
  had run well before Reef died: the unit then goes on with the old value, or with the initial value where the old one
  doesn't fit. The result says so. Some values have no box: one that the revert doesn't take,
  one too long to show in full, a member from a list that an older Reef made, and all of them when the unit doesn't run
  or the sandbox couldn't check. Enter those again.
  Nor has an old value a box that is outside the `min` and `max` that the revert gives its tag, in `nautilus.yaml` or in a
  file under `tag-files:`. The card gives the range,
  and naut refuses such a value when you enter it too. If the range only gets smaller after you approve, because another
  change came first, the value stays out and the result says so. It stays out too if Reef can't read the ranges then.
  The card also says it before you approve: Reef loads the change once in a sandbox, with a copy of what the unit has
  saved, and lists what would be lost, or says that it couldn't check. That is a few seconds after the checks have passed,
  and again when the unit was started anew. It can't check while the unit doesn't run what `main` has, or runs another
  version than the change was made on. An approval also applies what `main` has and a unit doesn't run (a change that failed
  and was put back), even to a unit that your change isn't about, and it starts a unit that is down. The card has a line
  for such a unit too, if it has something saved: that Reef couldn't check, and for one that is down, when that was last written.
  **A saved value also wins over a new initial value.** If a change gives a setpoint another `init`, a unit with
  `retain:` goes on with the value that it has saved, even when nobody ever changed that. The card says so before you
  approve, with both values, and so does the result: which values stay, and whether one is still the old initial value.
  Tick a value there and the unit starts with the new initial one instead. No box is ticked for you. The tick is for the
  two values that the card shows: if the saved one changes before you approve, the approval is refused once and that value
  is unticked. The new initial value is that of the version that the approval makes of your change and what `main` has. If
  another change to any file of the unit gets onto `main` before you approve, also to a note or a test, Reef checks again
  and has no box until that is done. If one does after you approve, or if the saved value changes then, the saved value stays, and
  the result says so. A change that fails puts the unit back with what it had, as with the old values above.
  Without a tick, enter the new value at the unit after the change is applied. There is no box, and only the name is
  given, for a TIME, a text, an enumeration or a struct, and for a value that the program has changed since the start. If Reef couldn't load
  the version that runs, the card says that it doesn't know whether the initial value is new. A new initial value of a program's own variable isn't noticed, and neither is one of a function block's variable: the saved value is used. The result says
  nothing if Reef couldn't find out before which initial values the two versions have.
  While it checks, what else is due waits: another request's approval, a new request's checks, a twin. That is 2 seconds as a rule, 4 when it also has to load the version that runs, and about 46 at the most. It doesn't cover substitutes, alarms that are shelved or acknowledged, edits
  made on the running unit, and I/O settings, and a value can still change before you approve.
  The card can't tell when a value fits the new version and means something else there (a level that is now in %, say).
  A change that fails is another matter: Reef then starts the old version on a copy of everything
  that the unit had saved, and the card names what that undid. The same holds
  when Reef is stopped while the new version is being tried (a restart of the machine, say): its next start goes back.
  If Reef is killed then, or the power fails, its next start goes back too, with those values if that is within 10 minutes
  of the first try. After that the unit goes on with what the failed version left, and the card names what differs. (A version that
  saves nothing left nothing. The unit then has the values from before back, however late, if Reef can tell that only
  versions that save nothing ran since. If it can't, the unit starts from its initial values, and the card says so and
  what it had saved.)
  An instance that follows another can get the next version while it is off. If Reef was killed while a version was being
  tried there, and the next one then fails, the unit goes back to the version before both, with what that one had saved
  itself, if the try began less than 10 minutes ago and had no result. Otherwise it starts with what the version in between
  saved, and the card says whose values those are and which are not its own. That is also so for a version that an older
  Reef started there: only from this one on does a start write down whether its version saves anything, and the files of
  a version that was cut off can't be read there later. The builder's own instance tries the same version once more at its
  next start, so as a rule that one has a result before a newer one comes.
  Saved values that the unit doesn't start with are then in a copy in the state directory, under `retain/`.
  A second Ctrl-C or SIGTERM while Reef is shutting down is such a kill.
- **Saved values over 16 MiB are not copied** (the size of the unit's saved file). The unit runs on, the front page says
  so, and which copy a later start loads. While it runs, Reef doesn't apply a change that would restart it, not even one
  that makes the values smaller, unless it already fails its health check: then the change goes in and it starts on that
  copy. Restarting `reef serve` applies it (once: if it fails then, a later start doesn't try it again; a start that has no room for a copy tries nothing, and the next one does), and the unit then starts from that older copy: write
  down what matters first. The same notice is there when a copy can't be written (a full disk). Each unit's copies can add
  up to about 15 times the size of its saved file, with the lists of values not taken over
  (for the last 20 starts) on top. What a run had saved when its values couldn't be copied stays in
  the state directory, in a folder of its own under `exports/`; the front page names each such file and its size.
  When a run that started straight after one that left such a folder leaves one too, the newer takes the place of the one
  before it, never of the first one. A run that ends well in between, or a start that fails once its run is noted, begins
  again with a new first one. Reef removes no other such folder: they stay until you delete them. With no room at all on the disk Reef may
  not be able to note a folder: the file stays, the front page doesn't name it, and `serve.log` has its path. The
  controller writes the saved file only when a value changes, so after a restart the values are copied once one does.
- **A unit's own messages** (its controller's log) are in the state directory, `units/<unit>.log`, and not in `serve.log`.
  When a unit starts on another version, a new log begins and the one before becomes `<unit>.log.1`. A restart of the same version,
  and a roll-back that puts the saved values back, go on in the same log. Reef cuts a log at 10 MB (at 40 MB while it has yet to look at a new version's first lines):
  its newest part then replaces `<unit>.log.1`, so what that file held of an earlier version is gone. A
  controller that outlives a killed Reef goes on writing, and nothing cuts its log until Reef runs again.
- The example plant runs simulated; connecting real devices is not part of this page.

## An older version of Reef

Before you go back to an older version, finish or reject every **revert of several changes** that is still open: approve
it and wait until its card says **applied**, or reject it. An older version can't tell what such a request is to take out.
It never does only a part of it, but it can fail it, with words that don't say why (such as "the step failed 3 times").
One that is applied stays applied, but an older version doesn't know which changes it took out: it offers to revert them again.

To see whether one is open, look for a request in the list whose title begins with **Revert 2 changes**, **Revert 3
changes** and so on, and that isn't **applied**, **rejected** or **failed**. In the state directory it is a file in
`requests/` with several ids in `revert_of`:

```sh manual
grep -lE '"revert_of": "[^" ]+ ' ~/reef-demo/state/requests/*.json | xargs -r grep -HE '^  "state"'
```

An older version doesn't know plans either. Before you go back, approve or reject every **plan to approve**: there, such a card
shows no list and offers nothing to press. A **planned** request keeps its list, but the card there doesn't show it, and no step is
filed: the plan goes on when a version that knows plans runs again. Stop it first if it shouldn't. It counts as open there: toward the requests that an agent may have open, for one. Don't press **Share** on it: that
version then saves it without its list, for good. Steps that are filed already go on as ordinary requests.

### From before the app was named Reef

Reef doesn't take the data of those versions over. It refuses an old state folder, an old system repository and a git server
with an old go-ahead, says so, and changes nothing in them.

1. **Stop the old `serve` first, and see that none of its units still runs**, on each machine: `pgrep -a naut` lists the
   controllers. Reef finds the units that an earlier `serve` left running by its state folder alone. With a new folder it
   doesn't see them, and **a second controller then drives the same outputs**. If one still runs, start the old `serve` once more on
   its old folder, with the old program, and stop it with Ctrl-C: that ends what it had left. When Reef refuses an old folder, it
   names what it sees still running there.
2. Only then start with a new state folder and a repository made by `reef init`. Reef can't tell an old system repository in
   which nothing was ever approved: make a new one there too.
3. Units publish in the Sparkplug group `reef` now, which had the old name too. If you copy units with a `links.yaml` into the
   new repository, run `reef links` there again. A program of yours that reads the units' topics has to subscribe to the new group.

## More

- [Connect your own agent over MCP](docs/MCP-setup.md) (Claude Code, Claude Desktop, Codex)
- [Reef on Ubuntu 24.04](docs/Ubuntu-setup.md)
- [A runner on another machine](docs/Remote-runner.md)
- [A revert before the git server has it](docs/Git-server.md)
- [Tag links: a unit that reads tags of another one](docs/Tag-links.md) (needs naut 0.25.0 or newer)
- [Signed go-aheads, for several instances](docs/Git-server.md#signed-go-aheads-for-several-instances)
- [An instance that follows the builder](docs/Git-server.md#an-instance-that-follows-the-builder)
- [One address for the other boxes](docs/Box-server.md), with no git server of your own
- [How a change goes from one instance to the next](docs/Git-server.md#a-change-goes-from-one-instance-to-the-next)
