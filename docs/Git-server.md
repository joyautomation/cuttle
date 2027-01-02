# The git server

`reef serve --remote <url> --remote-token-file <file>` pushes every approved change to a git server of yours, before
it goes onto the plant. The URL is `https://...` or `file:///...`; the token file has mode 0600. Then say what the
server checks: name each check of its CI with `--remote-ci-check`, or give `--remote-no-ci`. With neither, `serve`
doesn't start.

## A git server without CI

`--remote-no-ci` is for a plain git server: one that runs nothing on a pushed commit, such as a bare repository on
another disk. Reef pushes the branch `reef/<id>`, puts the change on `main` and pushes `main`, with no wait in
between. It goes with no `--remote-ci-*` setting.

Reef's own checks are unchanged, and you still approve each change. What you give up is the second opinion: nothing
outside this machine checks a commit before it goes onto the plant. If your git server has CI, name its checks.

A server that refuses the push of the branch sends the request back to review, and one that refuses the push of `main`
leaves it not applied, as with CI. A revert waits instead, and is tried again. A token file is needed for a `file://`
remote too, and over `https://` the user name sent with the token is always `x-access-token`.

A request that was waiting for CI when you restarted `serve` with `--remote-no-ci` goes on without that check. So does
a revert whose check had FAILED, and a request whose check failed while `serve` was down. Your approval and Reef's
own checks stand. The request's activity says once that it goes on without the check, and what was last heard of it.
The card and the MCP tools keep the same line as the flag `no-server-check`. A request that was approved but not yet
on its way to the git server gets no such line: it never waited for a check there.

## A revert before the server has it

With `reef serve --remote`, an approved change is pushed to your git server first and goes onto the plant after it. A
revert doesn't have to wait for that: while its push isn't through, its card on the front page offers **Apply now, push
later**. The second step says why it waits and which other changes go along. One revert goes at a time: until the git
server has it, no other is offered.

The commit on `main` names who did it and why the revert was waiting **when they clicked**
(`Reef-Sent-Before-Push: ana (at the click: remote down)`). The git server can be back by the time the commit is made.

A unit that can't run the revert is put back to what it ran. The card then offers **Try again**, which puts the same
revert on the plant once more: before its push is through, and after it until a newer change has been on its way there.
A restart of Reef doesn't try it again on such a unit, which goes on with the change that you took out. The front page
says so.

Whatever keeps a revert from the git server, its approval stays and it waits: no answer, a refused token, a protected
`main`, checks there that failed or never ran. When its push of `main` is refused, or somebody changed `main` there by
hand, the card shows one line of git commands that lets the revert through, for somebody who may change `main`. They
paste it as it is into a clone whose `origin` is this git server. The line needs the branch `reef/<id>`, which Reef
puts there. If the server refuses that branch, there is no line, and the card says so.

A revert that is approved, and whose branch the git server refuses or whose checks there aren't green, holds back every
other approval, for as long as that lasts. Get the checks green, apply it now, or stop or withdraw it.

Until the push is through:

- The plant runs a commit that the git server doesn't have. The front page says so in red.
- Reef changes nothing else on the plant. It tries the push again by itself.
- When another instance may run units (see [A unit can't move](#what-it-obeys-and-what-not)), a revert that changes a unit of
  that one, or which instance has a unit, isn't offered: the other one hears of it only through the git server.
- **Don't go back to an older version of Reef.** That one starts the plant on the git server's commit, which still
  has the change that you took out. A revert of several changes has [more to look
  at](../README.md#an-older-version-of-reef), also when it isn't on the plant yet.
- **Don't move `main` of the system repository back.** `reef serve` doesn't start when `main` lacks such a revert. Put
  `main` on a commit that has it again. The error names the revert and its commit; so does `merge` in the revert's file
  under `requests` in the state folder.

## Signed go-aheads, for several instances

A system can have more instances than the one that builds. They need to know which version a person approved, and the git
server alone can't tell them: whoever can push to it could name any. So the builder signs. With `--signing-key`, every
push of `main` takes a **go-ahead** along: a small signed record at `refs/reef/go` that names, for each instance, the
commit that it may run and a hash of that commit's files. `main` and the go-ahead land together or not at all, with four
exceptions: the first go-ahead follows `main`, with one instance `main` can go alone to a server that takes no go-aheads,
somebody can let `main` in by hand, and a server can take the go-ahead and refuse `main`. In the first and the third case
Reef adds the go-ahead, and in the last one it sends `main` again with the go-ahead that is there.

The other instances obey it: see [An instance that follows the builder](#an-instance-that-follows-the-builder). In a system that
never had a `--signing-key`, `main` goes to the git server as before.

### Make the keys

On the builder, once, as the user that runs `reef serve`:

```sh
reef builder-key new --name plc-1 --out ~/keys/plc-1.key
```

`plc-1` is the builder's name in `system.yaml` and in `REEF_INSTANCE`. The command writes the private key (mode 0600)
and `plc-1.key.pub`. It never prints the private key, and neither does anything else in Reef.

A second machine that may become the builder gets a key **of its own**, made there. It must be for the same system, so
give it the first one's public file:

```sh
reef builder-key new --name plc-2 --out ~/keys/plc-2.key --system-from plc-1.key.pub
```

Then start the builder with its private key and the other one's public key:

```sh
reef serve ... --signing-key ~/keys/plc-1.key --builder-key ~/keys/plc-2.key.pub
```

**A unit's process runs as the same user as serve, so it is trusted like serve; today only reef check's rules on the
manifest keep a unit from naming paths on the machine.** On the builder that also covers the
file behind `--signing-key`: a unit's process there could read it.

Keep the key files out of the system repo, the state folder, `/usr` and the other folders that a sandbox can read. `serve`
refuses a key there. Keys never come from the repo or from `system.yaml`, since a request can change those.

### Keep a copy offline

If the builder's disk is lost and no copy of its key exists, every other instance has to be given a new one by hand.

1. Copy the private key to a USB stick: `cp ~/keys/plc-1.key /media/stick/`.
2. Check the copy: `reef builder-key show /media/stick/plc-1.key`. It must say `a private key, whole`, and the key id must
   be the one that `reef builder-key show ~/keys/plc-1.key` prints. Many sticks know no file modes. `show` then adds that
   `reef serve` doesn't take the key from there. That's no fault of the copy: after copying it back, run `chmod 600` on it.
3. Unplug the stick and lock it away. Whoever has the key and may push to the git server decides what the plant runs.

### Set up the git server

- Only the builders may push `main` and `refs/reef/*`, and nobody else may delete or force them. On a plain git server, give
  only the builders' account write access to the repository. Rules for branches often don't cover `refs/reef/*`: check that yours do.
- The server must take an atomic push (`git push --atomic`) and a ref outside `refs/heads`.

This was tried with git 2.43 and a `file://` repository. Hosted git servers haven't been tried yet.

A server that takes no go-aheads is no use for several instances: `serve` says so and doesn't start. With one instance,
`main` goes there as it does without a key, and the log warns. If the server took go-aheads before and stops, `serve` starts
and the units run, but with several instances no change goes out.

Before the first go-ahead, the server's `main` and Reef's must be the same commit. If they aren't, a system of one instance
sorts that out with its next change. With several, push Reef's `main` there by hand once. `~/system.git` stands for the
system repo (`--repo`), and the address for the one given with `--remote`. The log has the line with yours:

```sh
git --git-dir ~/system.git push https://git.example.com/plant.git refs/heads/main:refs/heads/main
```

It forces nothing. If git refuses it, the server's `main` has commits that Reef's lacks: look at those first.

With a `--builder-key`, Reef keeps the rules for several instances, however many the system has: another builder can exist.

### What can't be signed

A version with a symlink, a submodule, one path twice, or a file name that Reef refuses isn't signed, and a change that has
one goes back to review. If such a file is on `main` already, take it out in the system repo by hand. With one instance, or
before the first go-ahead, you can also start `serve` once without `--signing-key` to let the change through that removes it.

### Starting without the key again

Once a go-ahead has landed, leaving out `--signing-key` doesn't free `main`. The units start in every case.

| What this Reef knows | What happens to `main` |
|---|---|
| another instance is the builder now | nothing is pushed, with the key or without it |
| it signed before, several instances | nothing is pushed until `serve` has the key again |
| it signed before, one instance | it is pushed without a go-ahead, and the log warns |

Reef reads this from its own system repo. It doesn't stop a machine whose system repo was lost or restored from an old
copy, or a person who may push. Only the git server's own rules do.

### When the go-ahead on the server isn't Reef's last one

Reef never writes over a go-ahead that it doesn't expect. It says so on the card, and the log has the whole text with the
command to use. The units keep running.

| What Reef says | What it can be | What to do |
|---|---|---|
| the go-ahead is gone | somebody deleted the ref, or the server was restored | First make sure that no other builder has taken over. Then put it back with the command in the log. With one instance and no `--builder-key`, Reef does it by itself |
| it is an older one | the server was restored from a copy | the same |
| no key held here signed it | somebody else wrote there | Find out who can push. Then the same |
| it has this Reef's own key, and this Reef didn't make it, or the server's `main` is newer and this Reef signed it | this machine or its system repo was restored from a copy | [Put a builder back from a copy](#put-a-builder-back-from-a-copy). With several instances, `serve` ends before it starts a unit |
| the same | **somebody has a copy of the key** | See below |
| the go-ahead saved in the system repo doesn't hold with the keys given | `serve` was given a new key | See below |
| another instance is the builder now | it has taken over, with its own key | This Reef pushes nothing any more. It can [follow the new one](#make-it-the-builder-when-the-builder-is-lost) |
| another instance was made the builder over an old go-ahead | the server had an old go-ahead when it took over | Put nothing back: an instance that obeys the new builder would refuse the old one for good. See [Some instances obey the old builder](#some-instances-obey-the-old-builder) |

### A key was stolen or lost

These steps are for the key that signed the last go-ahead. For the key of an instance that only **may** become the builder:
take its right to push away first. Then make new join files without that key (`reef instance add`), and join every instance
with `--new-keys`, as in step 5. Start the builder's `reef serve` without that `--builder-key` too. The go-ahead stays.

A thief needs the key **and** the right to push. Take the right away first, since that works at once:

1. Withdraw the builders' push access at the git server, and give a new token only to the builder that you trust. Then look at
   what the server's `main` has. It must be what you approved.
2. Make a new key with `reef builder-key new`. If the other builder's key stays, name its public file with `--system-from`.
   Every instance has to join again with it (step 5).
3. **First look whether a change is halfway**, on some instances and not on others. The first go-ahead of the new key has every
   instance run what is on `main`, also one where that change was stopped or hadn't come yet. If an instance must not get it,
   revert the change now, while `serve` still runs.

   **Look also whether a unit is on its way to another instance**, and let that end first if you can. The instance that it
   leaves may run it still, and the new key knows nothing of the go-aheads that say so. Reef has a note of it in the state
   folder, and refuses the first go-ahead of the new key while `system.yaml` has such a unit on its new instance. Then put the
   unit back where it was in `system.yaml`. Or take it out, and give it a new name on the new instance once the old one has
   ended. After that change the server's `main` isn't Reef's any more, so push Reef's `main` there by hand once, with the line
   that the log has.

   Then stop `reef serve`. The last go-ahead is signed with the old key, and with the new one Reef would refuse every change
   because of it. Remove it here and on the server.

   **Only do this if no other builder has taken over since, and only after step 1.** Whoever may still push with the old key
   could put a go-ahead back.

   When the server's `main` isn't Reef's, put it right before that: until then the first go-ahead, or the next change, is
   refused. The first line prints the commit that the server has. Look at it, in a clone of your own. The second
   line puts Reef's `main` there, **also over commits that Reef doesn't have**, so first keep what you still need of them.
   Git refuses it when the server has another commit by then than the one that you looked at. If the first line prints
   nothing, the server has no `main`: put nothing in the place of `ID-THAT-IT-PRINTED`.

```sh
git ls-remote https://git.example.com/plant.git refs/heads/main
git --git-dir ~/system.git push --force-with-lease=refs/heads/main:ID-THAT-IT-PRINTED https://git.example.com/plant.git refs/heads/main:refs/heads/main
```

   Then remove the go-ahead. **First check that `~/system.git/joined.json` is there**: it is the list of the instances that
   got a join file. Without it, the builder takes the system for a new one after this step, and each file of step 5 says
   that it is the first one for its instance: another machine, or an empty folder, can then join with it for a day, and
   nobody is asked whether the instance still runs elsewhere.

   If it isn't there, start `reef serve` once with the **new** `--signing-key`, wait until it listens, and stop it. While
   a go-ahead is saved here, that start makes the list with every name, and it signs and pushes nothing: the new key doesn't
   vouch for the old go-ahead. Then check again. If the list still isn't there, this repo has no go-ahead saved, for
   instance since it was made anew from the server. Take the server's over, and start with the new key once more:

```sh
git --git-dir ~/system.git fetch https://git.example.com/plant.git +refs/reef/go:refs/reef/go
```

   Not with the old key: the server's go-ahead may be the thief's, and with the old key Reef would take it for its own last
   one and sign the next change on top of it.

   **If that start ends and says that the system repo or its state folder is from a copy**, because the repo was made anew from
   the server beside the old state folder, leave all this out: no start, and no `git fetch`. Remove the go-ahead with the lines
   below, and do what stands after them.

   If the repo was put back from an older copy, do [that part](#put-a-builder-back-from-a-copy) first, with the old key's `.pub`
   file, so that it has the newest `main`.

   Then remove it:

```sh
git --git-dir ~/system.git for-each-ref --format='delete %(refname)' refs/reef/go refs/reef/pending refs/reef/given-up |
  git --git-dir ~/system.git update-ref --stdin
git --git-dir ~/system.git push https://git.example.com/plant.git :refs/reef/go
```

   Only if that start had said that it is from a copy, run this now, before step 4, with the **new** key's `.pub` file. With the
   go-ahead removed it has nothing to compare or to take over. It shows `main`: compare it with the one that you looked at
   in step 1, and type nothing if it differs. It makes a list by which no file of step 5 is a first one:

```sh
reef builder catch-up --repo ~/system.git --state ~/state \
  --remote https://git.example.com/plant.git --remote-token-file ~/keys/remote.token --signing-key ~/keys/plc-1-new.key.pub
```

4. Start `reef serve` with the new `--signing-key`. When the server's `main` and Reef's are the same commit, it signs the
   first go-ahead at once.

5. For every other instance make a new file (`reef instance add`), carry it there and join with `--new-keys`, after you
   have compared the key ids. An instance runs on with what it has until you stop its `reef serve` for the join. **Join with
   new keys only while that machine can reach the git server:** the new keys can't vouch for the version saved there, so
   after the join none of its units runs until it has heard a go-ahead that they signed.

For a key that is lost, with no copy, do steps 2 to 5. The lines leave it in place when Reef has saved that another instance
is the builder now, and it goes on refusing.

## An instance that follows the builder

A second machine runs its own units with `reef serve --follow <the git server>`. It asks the server for a new go-ahead every
10 seconds, checks it with keys that you carried there, and brings its units to the version that it names. It never pushes.
It needs a way to the builder to [say what it runs](#let-the-builder-show-what-it-runs): without that, every change that has
work for it stops there, see [below](#a-change-goes-from-one-instance-to-the-next). Requests are approved on the
builder. The instance's pages can [send them there](#let-the-builder-take-requests-from-it).

### Set one up

1. On the builder, get the instance and its units into `system.yaml` with a normal request, and have it merged.
2. On the builder, make the file for it:

```sh
reef instance add plc-2 --repo ~/system.git --signing-key ~/keys/plc-1.key --out plc-2.join
```

   Name every other builder's public file with `--builder-key`. If `plc-2` may become the builder one day, that is also its
   own, and every other instance has to join with a file that names it too.
3. Carry the file to the new machine yourself, on a stick or with `scp`. Nothing in it is secret, but whoever can change it
   on the way chooses whom the instance obeys. **One file is for one machine**: two that join with it would both run its
   units, and Reef can't see that yet.
4. On the new machine:

```sh
reef instance join plc-2.join --state ~/state
```

   Compare the key ids that it prints with those that `add` printed. It also prints the instance's own sign-in token, once.

   For a new machine it asks nothing. See [When the join asks for a word](#when-the-join-asks-for-a-word) for the others.
5. Give the machine a token for the git server that can **only read**, in a file with mode 0600. Reef can't check that it
   is one. Then start it, with the sign-in token in `REEF_TOKEN`:

```sh
reef serve --follow https://git.example.com/plant.git --follow-token-file ~/git.token --state ~/state
```

With `--follow-pin`, the instance knows the git server [by its key](#know-a-server-by-its-key), without a CA.

The flags for a builder (`--repo`, `--remote...`, `--signing-key`, runners) are refused with `--follow`. The front page shows
the version, the number of the go-ahead, when the server was last heard, and why something isn't obeyed.

**A unit's process runs as the same user as serve, so it is trusted like serve; today only reef check's rules on the
manifest keep a unit from naming paths on the machine.**

### When the join asks for a word

Two machines that run as the same instance drive the same outputs. So `reef instance join` has you type the instance's name
when another one may run as it, and keeps nothing before that:

- **The builder made a file for that name before**, or can't know: its list is from before this version of Reef, or it was
  [made the builder](#make-it-the-builder-when-the-builder-is-lost) later. Each old name is asked for once more than needed after
  the update.
- **The state in the folder is lost or damaged.** What ran there isn't known any more. Also when only a part of the folder
  is left, or the file is the first one for its name but more than a day old (`--old-file`): it may have been used
  elsewhere meanwhile.
- **The state folder is from a copy.** See [Put an instance back from a copy](#put-an-instance-back-from-a-copy).

Type the name only when the machine that was this instance is switched off, or its `reef serve` and its units are stopped for
good. There is no flag for it. A script gives the name on stdin: `echo plc-2 | reef instance join plc-2.join --state ~/state`.

It doesn't ask when the state in the folder is sound, also with `--new-keys`, nor when `--was-builder` names the repo in
which that instance signed its last go-ahead as the builder. Then it does ask when that repo or its state folder is from a copy,
or when the newest go-ahead saved there isn't signed with a key of the join file. A copy of folders in which this version of
Reef never ran as the builder isn't seen. **It can't see a disk image of the whole
machine:** there, look yourself whether the old one still runs.

**What it can't see:** one file that is used on two machines. The builder's page says when two of them report to it.

An older Reef refuses a file that is the first one for its name ("it is not a reef instance, join file"): update that machine
first. The list is `joined.json` in the builder's system repo, with `joined.lock` beside it. Leave them there.
`reef instance add` writes to both, so run it as the user that runs the builder's `reef serve`. The list is made at
serve's start once a go-ahead is saved, or once the git server was heard and has none. Until then, also while this repo has
no go-ahead and the server has one, no file is the first one for its name, so a join on a new machine asks. **Don't make join files with an older Reef** once
there is one: they aren't noted.

### What it obeys, and what not

It runs a version only if a carried key signed it for this instance, the go-ahead is newer than every one before and follows
them without a gap, and the files are exactly the signed ones, at every start of a unit. If it was off, it holds each
go-ahead that it missed to the same rules, also to the one that a term belongs to one builder's key. It also refuses a version that
`reef check` refuses, even a signed one. **Whatever is refused, or can't be reached, leaves the units running as they are.**

- **The server is gone:** the units run on. After a restart it waits 15 seconds for the server and then starts them on the
  saved version. The page says so.
- **`main` on the git server doesn't count:** the signature is the approval. If the server takes the go-ahead and refuses `main`,
  the instances run the change, while the builder's card says that its push is pending and the builder's own units wait.
  Reef keeps trying with the same go-ahead, so an instance that obeys it already sees nothing new, and it goes through by itself once the server lets `main` in, unless a person stops the push. A stop
  doesn't take the change back from an instance that has it: the card then says which units there can run it. The change goes
  no further, and nothing else lands until a person tries it again or reverts it.
- **A stop asks the server first what it has**, since a push can arrive though its answer is lost. If it has all of the change,
  the push isn't stopped and the change goes on. If it gives no answer, or the look fails, the card says that this isn't
  known, and why, and which units can run the change if it did arrive. **Try again** or a revert settles it once a push
  gets through. The look has 15 seconds, so with a large history or a slow line it can end as "not known" when somebody
  changed the server's `main` by hand: Reef then has to fetch that `main` first.
- **"Not pushed" is what the server answered when it was asked.** A mirror that is behind can answer so for a change that is
  there, and a push that was cut off can still arrive after the look. The next push finds that.
- **When only `main` is missing, `main` travels alone**, and the server doesn't check once more that the go-ahead there is
  still this builder's. If another builder takes over in that moment, `main` can still move to the change, which no
  instance obeys. So the builder asks the server once more after that push. One that was replaced sees the new builder there,
  doesn't put the change on its own units, and puts nothing on the server any more. Without an answer the change waits.
- **The server names a newer go-ahead and gives the old one**, as a mirror that is behind can: the units run on, the page says
  so, and the instance asks again, at most 5 minutes apart, until it gets the one that was named.
- **After a refusal the instance waits before it fetches again**, a little longer each time and at most 5 minutes, whatever the
  server names by then. So a right go-ahead that comes after a refused one can take up to 5 minutes, and one more `--poll`,
  until it is fetched. The same holds after a fetch that broke off. The wait ends for good with the next one that is obeyed.
- **Only the versions that are obeyed stay on the disk**, each with its history. A go-ahead is fetched apart from what the units run.
  Reef packs its version anew out of that and removes the rest. While it is looked at it can take about 4.5 GB, and
  what is new in the version once more, so leave that much free. For good, each version that is obeyed takes the room of the
  files that it changed: each of them whole, compressed, also when only a line of it changed.
- **Git may take only so much memory for what a git server gives:** 128 MB to ask for refs and to read a go-ahead, 512 MB to
  fetch a version or to push. That is for each process of git, and there can be four at once. A server that gives more than that
  isn't read, and the page or the log names that limit. There is no setting for it. An ordinary system
  repo stays far below. The limit needs Linux 4.7 or newer: on a machine that doesn't keep it, Reef warns in its log when it
  starts. When the machine's own hard limit on memory for data is lower, Reef can't talk to the git server, and says so.
- **What a git server makes git write during a push** is held to 64 MB in all, which Reef looks at each second. Above that
  it ends the push, says so, and tries again later. An ordinary git server makes it write nothing.
- **A unit doesn't take a version:** it goes back to the one before, and that version isn't tried on it again, also when a
  newer go-ahead names it or the instance starts again. The next other version is. A new unit has none to go back to and is
  down: it is started again at the next go-ahead, like every unit that is down. Where the
  version couldn't be tried at all, as when the disk was full, the unit runs on, and the next go-ahead tries it again.
- **The system doesn't name the instance any more:** its units stop. The builder's card says before the approval which units
  stop, and where.
- **A unit can't move to another instance yet**, and an instance that has units can't be renamed. The old one could be cut off
  and run the unit still. The builder refuses a change that gives an instance a unit that another one ever had. If it
  must run elsewhere, do it in two changes: first take the unit out of `system.yaml`, and only when it has ended on the old
  instance, put it on the new one with a new name. With one change both could run at the same time. This also holds for a unit
  that was put on the wrong instance by mistake. What the old one had saved doesn't come along.

  The rule holds on a builder without `--signing-key`, or without a git server, too: as soon as a go-ahead is saved in its
  system repo, or any version of `system.yaml` has named two instances. Only a system that always had one instance is free of
  it, and that one can also get another name.

### What a machine needs to say that a unit has stopped

Reef can't move a unit to another instance yet. An instance can already be told by a signed go-ahead to let go of one. Its report
then says that it has, or has a code for why not, and its log says what to do. It says that it has only after a look at the whole
machine, which needs two things:

- **`/run/lock` that the user of `reef serve` can write.** Each controller holds a lock there, so that one which another
  `reef serve` left running is seen. Debian and Ubuntu let every user write there. Where only root can, put this line into
  `/etc/tmpfiles.d/00-reef.conf`:

      d /run/lock 1777 root root -

  Then run `sudo systemd-tmpfiles --create /etc/tmpfiles.d/00-reef.conf` and restart `reef serve`. Keep the `00-`: of two files
  with the same path systemd takes the first by name. Without the lock the units run as always.
- **A `/proc` that shows every process.** With the mount option `hidepid`, or `ProtectProc=` in the service, only a `reef serve`
  that runs as root sees them all.

A controller that runs as another user is seen, but not of which unit it is. While one runs, the instance doesn't say that a unit
has stopped. In a container `reef serve` sees only that container.

### Go back at the machine

When a change does harm and nobody can wait for a revert, a person on the front page of the instance itself can leave it with
**Go back**. It needs no builder and no git server. Before the second click the page says which change is left, which
units go back to which version, and whether the builder is told.

- **Only the units that the newest version changed here, and that run it now, go back,** each to what it ran before. Every other unit,
  and one that is down or new, stays as it is, and the page names it.
- They restart for it and go on with the values that are saved now. What the older version doesn't know isn't used. The page then
  lists what wasn't taken over.
- A unit that goes back can read tags of another one, or be read by it. One that goes back is compared with the units that it reads, and
  its link to one that doesn't have those tags is cut. One that stays isn't touched: its page says when what it reads is gone or has
  another type, or that a link which was cut would fit again. It gets the link back at its next start.
- **From then on the machine doesn't follow approved versions,** and its page says so in red. New go-aheads are still
  fetched and checked. Pressing **Let go** ends that. So does an approved change that gives this instance other files: for
  any unit of it, a file that all units read, or a unit more or less. A change for other instances only, or the same change tried again, doesn't.
- It survives a restart. The builder's front page shows who went back and when, if the instance [reports](#let-the-builder-show-what-it-runs).
- Only a person who is signed in on the instance's front page can do it: no agent, no token, and no page of a unit.

**If nobody can reach that page,** let go on the machine itself, as the user that runs Reef. It shows who holds the units and asks
before it does anything. `reef serve` can run meanwhile, and takes it up by itself at its next look at the git server:

```sh
reef instance let-go --state ~/state --by "Ana"
```

Your name and the time are saved on that machine, as with a click on the page.

**If Reef can't read whether a person holds the units** (`back.json` in the state folder is damaged), it doesn't guess: each unit
starts on the version that it ran last, and new versions wait until somebody lets go. A unit that the newest go-ahead has taken away
from this instance doesn't start: another one may run it by now. If the file is gone altogether, Reef can't tell
that there was one, and follows what is approved.

**An older Reef doesn't know of "Go back".** Put back on such a machine, it ignores the hold and runs the newest approved version.

**A go-ahead that follows a refused one can be refused too, by every instance and also when it is right in itself:** what it
builds on doesn't hold. That is so when a term has two builders' keys, or goes down. The page names the number and says why. The
units run on, and nothing after it is obeyed until the instance joins with a file that names a newer go-ahead:

1. On the builder, once its newest go-ahead is right and on the git server, make a new file with `reef instance add`, as in
   [An instance that follows the builder](#an-instance-that-follows-the-builder).
2. Carry it to the instance yourself. Stop `reef serve` there, run `reef instance join <file> --state ~/state`, and start it
   again. It obeys that go-ahead and the ones after it.
3. Do this for each instance, each with a file of its own.

### A change goes from one instance to the next

An approved change doesn't reach every instance at once. The builder's own units run it first. Then the builder signs it for
one instance after the other, in the order of `system.yaml`, and waits until that one has been well with it for 5 minutes on
end: heard, on the new version, and healthy, for each unit that the change touches. `--rollout-window` on the builder sets
that time, from 1 minute to 24 hours. Instances that have nothing to do for the change get it with the last one, and a new
one gets it at once, as it has no version to stay on. The card shows the order before the approval, and then who has the change.

**While a person holds an instance** with [Go back](#go-back-at-the-machine), the card says so before the approval, and what the change does there:

- **It gives the instance nothing else than the version that the person left:** the hold stays, and nobody waits for that instance. At the end
  the card names it, as it doesn't run the change.
- **It is what the units there run now,** as with the revert of what was left: the hold ends by itself, and nothing restarts for it.
- **It gives the instance other files:** the change ends the hold, and your approval says that you have read that. If somebody goes back
  after the card was shown, the change stops before that instance. **Try again** then says who holds it, and ends that hold.

**The builder knows of a hold only from the instance's [report](#let-the-builder-show-what-it-runs).** Until it has that, as when the instance
can't reach the builder, has no report token, or somebody went back a few seconds ago, no card shows the hold and nothing stops. The next change
that gives the instance other files then ends the hold there, and brings back the change that the person left. So when you go back while the
builder can't be reached, tell whoever approves changes.

A change also stops when somebody goes back from that change itself. Then **Try again** isn't offered until somebody lets go there; or revert the
change. It stops as well at an instance that can't read whether anybody holds it. None of these can be left out with **Go on without**.

**This needs the reports.** An instance without a report token can't say how it does, so a change that has work for it stops
there at once. If your instances run already, give each of them a token before you update the builder, as under
[Let the builder show what it runs](#let-the-builder-show-what-it-runs):

```sh
reef instance-token add --state ~/state --name plc-2 --out plc-2.token
```

**It stops, and goes to nobody else,** when an instance refuses the change, goes back to an older version, isn't well with it
or isn't heard for 10 minutes, or when a person presses **Stop**. An instance that comes and goes is waited for at most
10 minutes and twice the window. One that already had its window counts still: before the next instance gets the change, and
before the end, the builder looks once more whether it refused the change or left it. If it is only silent by then, nothing stops, and
the card names it at the end, with when it was last heard.

A stop takes nothing back: the instances that have the change run it, and the others stay on the version before. **Nothing
else lands until a person decides:**

- **Try again.** After a stop by a person, or for an instance that wasn't heard, it goes on where it stood. After a refusal it
  goes out as a new version and starts from the first instance, each with its whole time once more, as a unit never tries a version twice that it refused. If the push itself was stopped or refused, it is pushed once more.
- **Go on without** an instance that nobody hears. It gets the change all the same and takes it when it is back; the builder
  only doesn't wait for it. If it is back by the end and doesn't run the change well, the card names it and says what is wrong: another version, a unit that is down or isn't healthy. A new try waits for it again.
  **It isn't offered when the change takes a unit away from that instance,** as the instance may still run it. That is also so for
  the revert of a change that gave it the unit. Then only the instance ends the stop: get it heard again, or give it a token with
  `reef instance-token add`, and press **Try again**. Until then nothing else lands.
- **Revert it.** Those that have the change get the revert first, a minute apart when they are well, and then the others. The approval of the revert
  stops the change at once. If that approval is lost, as when `main` moved, the change stays stopped and its card says so.

**A revert of a change that went everywhere** is as quick for each instance that gets exactly the files again that it ran before
the change, and that reported then that it was healthy with them. Those come first, a minute apart. An instance that a newer change
has altered since would get a mix that it never ran: it comes after them, and is waited for as with any other change. So is one that
loses a unit by the revert, and every instance when the change itself went out with an older Reef, which didn't save what ran before.
**A revert that takes out another revert is never quick,** alone or with others: it brings back what somebody took out, and that it ran well before
says nothing about that. This also holds while that other revert is on its way still. It goes to one instance after the other as any change does.
Until its turn an instance keeps the change, and the card of the revert says how long that is for the last one. One that nobody hears
doesn't hold up the others that go back a minute apart; the revert stops at it once they all have it.

**Commits that you put on `main` by hand** belong to no request, so nobody approved them and nobody waits for them: Reef signs such a commit for
all instances at once, as it always did. While a change is on its way or stopped, nothing by hand goes out. The
card of a revert names the commits by hand that would go out with it, and its approval holds for exactly those. A commit by
hand on top of a change whose push was refused, so that no instance was ever told of it, goes to nobody: both go out with the next request that is approved, one
instance after the other.

**Before you go back to an older Reef on the builder,** let a change that is on its way end, or revert it. A Reef from before
the buttons above holds `main` for such a change, brings it to nobody else, has no button for it, and signs its revert for all
instances at once. An even older one doesn't know that the change is on its way, and signs the next one for everybody.

**Started without the git server or the signing key,** Reef moves nothing between the instances. The card of a change that is on
its way says so, and it goes on once Reef is started with both.

### Let the builder show what it runs

Without this the builder's front page lists the instance as "Never heard", and changes stop at it. With it, the instance tells the builder every 15
to 20 seconds, and at a change, which version each of its units runs and whether it is healthy.

1. The builder needs an address for other machines: the one for runners, `--runner-addr` and `--runner-origin` with a proxy
   that ends https. [A runner on another machine](Remote-runner.md#1-give-the-runners-an-address-on-the-reef-host) says how.
2. On the builder, make a token for the instance, under its name in `system.yaml`:

```sh
reef instance-token add --state ~/state --name plc-2 --out plc-2.token
```

3. Carry the file to the instance, mode 0600. **This one is secret**, other than the join file.
4. Start the instance's `reef serve --follow ...` with two more options, and `--report-ca <file>` if the proxy's certificate is
   from a CA of your own:

```sh
--report https://<name>:8443 --report-token-file ~/plc-2.token
```

   Or give `--report-pin` in place of `--report-ca`, to know the address [by its key](#know-a-server-by-its-key).

**What the page shows is the instance's word.** The builder compares it with what it signed, and checks none of it. A report
decides one thing: whether a change goes on to the next instance.

- **A change to a unit of another instance** ends as "not confirmed". While every instance that it reaches reports that it runs
  the change, or a newer version, and is healthy, the page says "Reported running on plc-2" in its place. When one falls silent
  it reads "not confirmed" again, with what was reported last. A change that takes a unit off an instance stays "not confirmed",
  and so does one that was reverted, or whose unit the instance has no more. The page can't tell that a later change took
  something back by hand: "or a newer version" is meant so.
- **What needs a look is said beside the instance:** two programs that report under one name, an instance that went back to an
  older go-ahead (a machine put back from a copy), a clock that is minutes off, and a version that the builder doesn't have.
- **A newer version of `system.yaml`** can't be approved before each other instance has reported that its Reef can read it.
  Update Reef there first. An instance that doesn't report has to be set up to do so, or taken out of the system.
- **An instance that says nothing for a minute** reads "NOT HEARD SINCE", with what it reported last. So does every instance
  after a restart of the builder, until it reports again.
- **The builder is gone, or refuses the reports:** the units run on, and the instance's own page says why. A change that is on its way waits, and
  each instance has the whole of its time again once the builder is back.
- **What the token opens:** the one call that takes reports, for that one instance. Whoever steals it can make the builder's page
  wrong about that instance, and so have a change stop there or go on from there, and nothing else. A token made with `--requests` opens more: see below.
- **Replace a token:** `reef instance-token revoke`, then `add`, and put the new file in the place of the old one on the
  instance. It is used within seconds, without a restart. `reef instance-token list` shows them all.
- **An instance that you took out of the system** is listed until it reports that its units have stopped, or until you
  revoke its token.

### Know a server by its key

For a server whose certificate no CA signed, such as one with a certificate that it made itself, give an instance the key that the
server must have: `--follow-pin` for the git server, `--report-pin` for the address of `--report`. Each needs an `https://` address.

```sh
--follow-pin 'sha256//<44 characters>' --report-pin 'sha256//<44 characters>'
```

This is the form of `curl --pinnedpubkey`: the SHA-256 of the server's public key, in base64. Work it out on the server itself,
from its certificate, and carry it to the instance as you carry the join file:

```sh
openssl x509 -in server.crt -noout -pubkey | openssl pkey -pubin -outform der | openssl dgst -sha256 -binary | base64
```

- **Only the key counts.** The CA, the name and the dates in the certificate aren't looked at. A server with another key gets
  nothing, no token either, and the system's CAs are never tried instead. Redirects aren't followed, and no proxy is used. The server has to
  speak TLS 1.3.
- **A new certificate for the same key changes nothing.** With a new key, the instance hears the server no more: its units run on and
  its page says why. Give it the new pin, and start it again. Whoever has the server's key can pass for it, so make a new one if it is stolen.
- **Each start with `--follow-pin` tries whether git keeps to a pin,** against a server of Reef's own on this machine, before it asks the git
  server anything. If git or its TLS library doesn't, or Reef can't try it, the git server isn't asked at all. The units start on the saved
  version, as when the server can't be reached, and the page and the log say why. Reef tries again when it would next ask, and follows once a try
  has passed: a git that was put right needs no restart. Reports don't need git, so they go on.
- **The pins are for following only.** `reef builder promote`, `reef builder catch-up`, a builder's `--remote` and `reef runner --server`
  check the certificate by a CA, as without a pin.

### Let the builder take requests from it

People can write requests on the instance's own pages, with **+ Request** on its front page and on the pages of its units. The
instance sends them to the builder over the address and with the token that it reports with (`--report`), so nothing else has to be
set up on it. Its pages also list what was filed there. Requests are read, answered and approved on the builder's page only.

1. Give the instance a token with that right. The right is never added to a token that exists, so an older token has to go first:

```sh
reef instance-token revoke --state ~/state --name plc-2
reef instance-token add --state ~/state --name plc-2 --requests --out plc-2.token
```

2. Put the new file in the place of the old one on the instance. The old token is refused from the moment that it is revoked,
   also for a request whose files are still on their way. A machine with a new token under the same name lists the titles that the
   old one filed: for another machine take another name.
3. The proxy at the runners' address must let uploads of about 220 MB through (ten files of 20 MB and a picture of the screen).

4. Reload the instance's front page. It has **+ Request** within about 20 seconds. As long as the token hasn't the right, it says that
   requests are made on the builder.

- **When the builder can't be reached,** the page says so, and the text and the files stay in it until it is closed. The instance keeps
  no request and sends none later.
- **The list** shows a request's title and state, about 20 seconds old at most, and links to its card on the builder. There is a link only if the builder has a
  `--front-origin` that other machines can open. The page names that host: look at it before you sign in there.
- **A unit's page** lists what was filed from that unit's pages. The front page lists all that was filed on the instance.

**To take the right away,** do the same without `--requests`. `reef instance-token list` shows which tokens have it.

- **What the builder knows of such a request** is which instance's token it came with, and that the newest go-ahead gives that
  instance the unit it names. That it was a person, and what they typed, is the instance's word. The card says so.
- **Where it was filed limits nothing.** The agent that works on it can change any unit, as with every request. Read the change.
- **Limits, for each instance:** 10 open requests and 20 a day (UTC), whichever of its tokens filed them and after a restart too, and
  two uploads at once. The same words and files from the same page within 10 minutes are one request.
- **A stolen box** can file that many, and each can cost a round of the agent. It sees the titles and states of the requests that it
  filed itself, and nothing of any other. It can't approve, answer, comment or read a card. It can also fill the builder's disk by up to about 4.4 GB a day with files.
- **A password typed on a stolen box is stolen.** Whoever types the builder's sign-in token into a page that such a box drew gives it
  the right to approve. Look at the address before you sign in.
- **Use another host for the builder than for the instance.** Browsers share cookies between the ports of one host, so on one host
  "it can't approve" doesn't hold.
- **Which runner works it:** a pool runner. A person's own runner takes it only once that person has picked it up on the builder, and
  then it works from that person's words. **A plan is different:** if the agent proposes a list of steps, whoever approves the list
  files its steps as their own requests, so their own runner may work them without a pick-up. The card says so before the approval.
- **Before you go back to an older Reef on the builder,** revoke the tokens with this right and remove their entries: a Reef from
  before it refuses the whole file `instances.json`, and with it every report. Finish or reject the open requests of instances first:
  an older Reef drops the mark that says where they came from, and it doesn't come back.

### Make it the builder, when the builder is lost

An instance that follows can become the builder while its units run: no controller is stopped for it. That takes two things
that you prepare while the builder is well, for `plc-2` here:

- its own key: `reef builder-key new --name plc-2 --out ~/keys/plc-2.key --system-from plc-1.key.pub`;
- **every** instance, `plc-2` too, has joined with a file that names `plc-2.key.pub` (`reef instance add ... --builder-key`).
  The others obey nothing that `plc-2` signs otherwise.

Then, when the builder is lost, on `plc-2`, as the user that runs `reef serve`:

```sh
reef builder promote --state ~/state --by ann --signing-key ~/keys/plc-2.key \
  --remote https://github.com/acme/plant.git --remote-token-file ~/keys/push.token --remote-ci-check gate
```

`reef serve --follow` can go on running, and has to be of the same version. The token must be one that can push. Name the CI's
checks as you would for `reef serve`, or give `--remote-no-ci`. The command makes and checks all that a builder needs. What is
missing it says, and the instance follows on as before. Then it shows the newest go-ahead, and signs only once you have typed
the instance's name. It refuses while a person holds the units there on an older version, and when no single version holds all
those that the instances may run. Nobody checks the name after `--by`: it is saved, and the page shows it.

Afterwards:

- The service file of `plc-2` stays as it is, with `--follow`. Each start sees by the signed go-ahead who builds.
- No runner is connected. Make new tokens on `plc-2` with `reef runner-token add`. The old builder's don't work there.
- The other instances obey `plc-2` by themselves. To see them on its page, make each a token there with
  `reef instance-token add`, and give it the address of `plc-2` as its `--report`.
- The role in `system.yaml` may still name the old builder. The signed go-ahead counts. A request can put it right.
- To start it as an ordinary builder later (`--repo ~/state/follow/system.git`, without `--follow`), wait until a
  change has gone through it: before that, such a start is refused, and also while a person holds units there. Then **the
  machine's controllers stay down** until it is started with `--follow`, so change the service file on the day itself, and
  watch that start. Give it all flags of a builder. They count, and the log says which ones aren't what the command was
  given. A later start with `--follow` goes back to what the command was given.
- Revoke the old builder's access to the git server, if the machine is gone for good.

When the page says in red that nobody builds, `plc-2` is the builder and something it needs is gone, such as a key file. Put it
back, or run the command again with the right files. The units run on. At a start they get the version that each of them ran,
also without the git server, and no unit gets a change until `plc-2` builds again. A person can still press **Go back** there.
`plc-2` doesn't build while units are held, and the page says by whom. It goes on by itself once somebody lets go.

**Keep the file that `plc-2` joined with** (`plc-2.join`), on another machine too. When the saved state of `plc-2` is lost or
damaged after it was made the builder, **none of its controllers starts**, with `--follow` or without, and `plc-2` can't make a
file for itself. The one it joined with is the way out: with `reef serve` stopped, run
`reef instance join plc-2.join --state ~/state --old-file`, type `plc-2` when it asks, and start it with `--follow`. It goes by
the newest go-ahead that it signed itself, and builds again. **If its service was without `--follow`, change the service file too,
for good:** each later start without it is refused, and the controllers stay down. What each unit didn't take before is forgotten
with the lost state.

**The old builder comes back.** It sends out nothing more and says who builds, if it was started with `--builder-key
plc-2.key.pub`; add that first if not. To have it follow, and keep the values that its controllers saved:

1. Start its `reef serve` once, and wait until the log says `plc-2 is the builder now`. Stop it.
2. On `plc-2`: `reef instance add plc-1 --repo ~/state/follow/system.git --signing-key ~/keys/plc-2.key.pub --builder-key
   plc-1.key.pub --out plc-1.join`. Carry the file to `plc-1`.
3. On `plc-1`: `reef instance join plc-1.join --state <its state folder> --was-builder <its --repo>`.
4. Change its service to `reef serve --follow`, with the new `REEF_TOKEN` that the join printed. Do it on the same day: a
   start without `--follow` is refused from now on, and **the machine's controllers stay down** until the one with it.

The tokens of its runners, services and agents don't count any more: the join moves their files aside, in the state folder.
Remove them from the runners. If `plc-1` is made the builder again one day, make new ones.

### Some instances obey the old builder

This happens when the git server was put back from a copy, or is a mirror that is behind, and an instance is made the builder
over the old go-ahead there. An instance that had heard of more from the old builder refuses the new one, and runs on as it was.
The others obey the new one. The old builder says in red that the new one was made the builder **over an old go-ahead**.

There is one way out: everybody goes on with the new builder. Putting the old go-ahead back helps nobody, since those that
obey the new builder would refuse it for good. With `plc-2` as the new builder and `plc-1` as the old one:

1. Open every instance's own page, and write down which builder it obeys. Approve nothing on `plc-1` any more.
2. Write down the changes on `plc-1` that were approved after the copy of the git server was made. `plc-2` doesn't have them.
   **An instance that obeyed them goes back to the version of `plc-2` in step 4**, so see first that its plant can take that.
3. On `plc-2`, file those changes anew and approve them. They go to the instances that obey `plc-2`, and wait for the others.
4. For each instance that still obeys `plc-1`, such as `plc-3`, make a file on `plc-2`:
   `reef instance add plc-3 --repo ~/state/follow/system.git --signing-key ~/keys/plc-2.key.pub --builder-key plc-1.key.pub
   --out plc-3.join`. On `plc-3`, stop `reef serve`, run `reef instance join plc-3.join --state ~/state`, and start it again.
   Its page then names `plc-2`. Its saved values and its sign-in token stay.
5. Then the old builder: see **The old builder comes back** above. Its log says `plc-2 is the builder now` only once the number of
   `plc-2`'s go-ahead is higher than its own last one. Until then approve changes on `plc-2`, and start `plc-1` again after that.

`plc-1` giving up doesn't bring the others along: an instance that refuses `plc-2` goes on refusing it until step 4.

### Join again

- **The state is lost or damaged:** no unit starts, and the page says so. Make a new file on the builder and join with it. It
  [asks for a word](#when-the-join-asks-for-a-word). (For
  an instance that was made the builder itself, see [there](#make-it-the-builder-when-the-builder-is-lost).) An
  old file works too, but go-aheads from after it was made could then be played back to the instance, so after a day `join`
  wants `--old-file`.
- **The builder has other keys:** join with `--new-keys`, and only while the machine can reach the git server. Until the
  instance has heard a go-ahead that the new keys signed, none of its units runs.
- With the same keys, `join` never goes below the go-ahead that the instance has obeyed, unless the file is of a later builder.

### Put an instance back from a copy

A copy of the state folder knows only the go-aheads up to that day. When `serve` sees that its state is from a copy, it starts
no unit until you say that no other copy of the instance runs:

```sh
reef instance confirm --state ~/state
```

Before that, close the pages in which a twin is open. The copy doesn't know which ports twins have had since it was made: a unit can
get one of them, and a page that is still open would show that unit in the place of the twin.

| Put back how | Does it see it? |
|---|---|
| The state folder, copied with `cp`, `tar` or `rsync` into an empty place | yes |
| The same, put back over the folder that is still there | yes, when something that matters was saved in between: for an instance that follows a new go-ahead, for a builder a start, or a change that reached `main` here |
| A backup made of hard links (`cp -al`, `rsync --link-dest`), moved back into place | **no** |
| The machine's system installed anew, with the old state | yes. A new container image with an `/etc/machine-id` of its own counts as that too: leave the file out of the image, or mount it |
| **The whole disk from an image, a snapshot of the machine or of the file system** | **no** |
| **A clone that runs beside the first machine** | **no**, unless it got a machine id of its own |

It sees this on ext4, xfs and btrfs. On any other file system it warns at every start that it can't tell. Tried in a virtual
machine: a copied folder on ext4, and that ext4, xfs and btrfs don't raise a false alarm after a remount.

**Make a backup of a state folder in use with `cp -a`, not with `cp -al`.** The hard links of `cp -al` give the file in which a
running unit saves its values a second name, and Reef doesn't take such a file. Until naut saves again, which it does only
when a saved value has changed, and that can take days:

- the page says that the unit's saved values are not copied,
- every change to that unit is refused, and the unit runs on as it was.

To end it, delete that file in the backup, not in the state folder. The refusal names the file, and this finds its other name:

```sh
find <backup> -samefile ~/state/exports/<export>/units/<unit>/retain.json
```

### Put a builder back from a copy

A builder's system repo from a copy doesn't know what was approved after it was made. A unit can have moved to another instance
since, and two controllers would then drive the same outputs. So with more than one instance, `serve` starts no unit, and leaves
controllers that still run as they are, when:

- the git server has a go-ahead, or a `main`, that this builder signed and that the repo doesn't know, or
- the repo or the state folder shows that it is from a copy, or a `catch-up` was cut off. Then `serve` doesn't start either
  while the git server is away.

That also holds for an instance that was made the builder and is started without `--follow`. Its repo is `system.git` in the
folder `follow` of its state folder. When its whole state folder is from a copy, it asks twice: first for
`reef instance confirm`, then for `catch-up`. **With `--follow` it isn't seen when that repo alone was put back**, and its units start: put
the whole state folder back instead, then it asks.

Stop `serve` as a service, so that it isn't started again and again, and run on that machine:

```sh
reef builder catch-up --repo ~/system.git --state ~/state \
  --remote https://github.com/you/system.git --remote-token-file ~/keys/remote.token --signing-key ~/keys/plc-1.key.pub
```

Give each other builder's public key too, with `--builder-key`. The command shows the number of the last go-ahead here and on
the git server, the two versions of `main`, and the requests whose cards the copy lacks. Once you have typed the instance's
name, which says that no other machine runs as it, it takes the go-ahead and `main` over. It never signs, and never sends
anything to the git server. If it is cut off, run it again. Then start `serve`.

It refuses when the git server is behind, when its `main` is a version that no go-ahead names (a push stopped halfway, or
somebody moved it by hand), and when `main` here has a change that the git server's hasn't. Nothing is changed then, and nothing
here puts that right by itself: find out first which of the two is right, and keep what you still need of the other. If the
`main` here is right, the first line puts it on the server. `ID-OF-THE-SERVER` is what the server has now. If the server's is
right, the second line takes it here, and the change that only `main` here had is dropped: move the file of its request away too,
`mv ~/state/requests/ID-OF-THE-REQUEST.json ~/state/`, or `serve` goes on trying to send it. Then run `catch-up` again:

```sh
git --git-dir ~/system.git push --force-with-lease=refs/heads/main:ID-OF-THE-SERVER https://github.com/you/system.git refs/heads/main:refs/heads/main
git --git-dir ~/system.git fetch https://github.com/you/system.git +refs/heads/main:refs/heads/main
```

It also refuses while a request here is halfway whose change `main` has, with newer ones after it: going on with it would bring the
units here back to an older version. The refusal names the file to move away, and only its card is lost.

The same while a change here is on its way from one instance to the next, also when it has stopped there, and when `main` has
nothing newer: nobody knows how far it got since the copy was made, and `serve` would go on with it. With its card the rest of its
way is lost, also when only the repo was from a copy: an instance that didn't get the change gets it with the next one that you
approve.

A card that came back as still in review can be approved once more. When `main` has its change with newer ones after it, it ends
at once, says so, and nothing is applied.

And it refuses when a request here has the id of one that was merged after the copy was made, and isn't that one, or went on
here since: it would count as merged, and its own change would be lost. The refusal names the file and where to move it. Do
that, run `catch-up` again, start `serve`, and file the request anew. Its text is in the file that you moved.

- **Another instance was made the builder since:** nothing is taken over, and your word alone is saved. Better,
  [have this one follow it](#make-it-the-builder-when-the-builder-is-lost).
- **A change was halfway:** the units here start on `main`, also if it wasn't their turn yet.
- **This builder never had a `--signing-key`**: `reef builder catch-up --repo ~/system.git --state ~/state --name plc-1`. When
  nothing here says whether it had one, it asks for one word more.
- **The git server is gone for good:** see below.
- **Instances that join later** are asked once whether another machine runs under their name, each of them: the copy doesn't know
  who got a join file since.

**If the git server is gone for good**, run the same command with `--server-gone`. It asks the git server first, and refuses when
that answers, also when it only refuses the token: what the server has decides then. Nobody answering, no repository there, or
an empty one counts as gone. Many git servers, GitHub too, also say "not found" to a token that may not read a repo that is
there: look at the repo in a browser first. And when nobody answers, the fault can be in this machine's own network: check that
it reaches another address. Try this before you put a new git server in its place, or while the new one is still empty.

The command shows the version that the copy has, its date, and the units of this instance. What was approved after the copy was
made is lost, and a unit can have moved to another instance since. Look at every instance that there is, then type the name of
each unit under "runs nowhere else". **All of them or none:** if you are in doubt about one unit, stop there, and none starts.
Nothing is signed or sent. What you typed holds for this copy only, and when the git server is heard again with something newer
from this builder, `serve` starts no unit, as above. If the server is only away for a time, wait for it instead.

**The other instances refuse what this builder signs from then on**, when they knew a newer go-ahead than the copy has. Each runs
on with what it has. They refuse until the builder's number is higher than their own, and after that too, until they join again:
make a new join file, and join. Before you do, compare the two versions: **such a join can take the instance back to an older
version**, the one that the builder has now. While the builder's number isn't higher yet, a join changes nothing, and the
instance keeps its own version.

What `serve` sees of a copy is in the table above: a disk image, a snapshot and hard links moved into place are **not** seen, and
then only the git server can tell. Nor is a plain `git clone` beside an empty state folder, or a repo from before the first start
with this version of Reef and more than one instance.

**A state folder that was lost counts as a copy too**, when the repo is still there and had such a start: `serve` starts no unit
until you have run `catch-up`. So does an empty state folder beside a repo that was copied with `cp`, `tar` or `rsync`.

Put a folder back into an empty place, never over the one that is there. A state folder that was put back over the one that is
there isn't seen when `serve` wasn't started since the copy was made and no change reached `main` here. An approval alone doesn't
show: until the checks of the git server are through, its change isn't on `main`. With one instance alone no marker is kept, and
with `--follow` an instance that was made the builder doesn't renew this marker at a change, so there it isn't seen either. What you did
in between is lost then without a word: an approval, or that you stopped a change, which goes on.

`catch-up` keeps the version of `main` that the git server has, and after it no start goes below that version, also without the git
server. A change that only `main` here has doesn't count: the command says so, and the git server never got it. With `--name`
it is `main` here, when another instance was made the builder it is the newest version that both are known to have, and with `--server-gone` the version that the command shows. A later `catch-up` lowers it only when `main` here
doesn't have it any more.

When `main` here doesn't have that version, no unit starts, and `catch-up` has to be run again. If the git server is gone for good,
run it with `--server-gone`.

### Put a machine back from a disk image or a snapshot

Reef can't see that this happened. It starts the units by itself, also when it can't reach the git server, and then on the
older version that the image had. So keep the outputs apart until you know what runs:

1. Switch the old machine off, or unplug it from the outputs, and make sure that it stays so. Two machines with one name would
   both drive them.
2. Unplug the new machine from the outputs, or switch their power off. Do it before the first start: `reef serve` may start
   with the machine.
3. Put the image back and start the machine, with its network to the git server.
4. Open its front page and sign in with the instance's token. Wait until the page says that the git server was heard after this
   start. If it says **Started without the git server**, the version can be too old: get the network right first.
5. On the builder, print the newest go-ahead, and compare its `number` with the one on the page:

```sh
git --git-dir ~/system.git show refs/reef/go:go.json
```

6. Look at the units' pages. What they had saved, such as setpoints and counters, is from the day of the image too. Put right
   what is old.
7. Connect the outputs.

If the git server is gone for longer, compare the version on the page with what the builder has approved last. Connect the
outputs only if that older version may run the plant.

### What was tried

Two built Reefs were run end to end with a `file://` git server. On GitHub, over https with git 2.43, these were tried in a
private repository: the push of `main` together with the go-ahead, the same push while somebody else moved one of the two (neither
of them landed), and an instance's look at the go-ahead and fetch of all of it. Not tried there: a `main` with branch
protection, and a token that can only read.
