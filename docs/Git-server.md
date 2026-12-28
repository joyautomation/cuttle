# The git server

`cuttle serve --remote <url> --remote-token-file <file>` pushes every approved change to a git server of yours, before
it goes onto the plant. The URL is `https://...` or `file:///...`; the token file has mode 0600. Then say what the
server checks: name each check of its CI with `--remote-ci-check`, or give `--remote-no-ci`. With neither, `serve`
doesn't start.

## A git server without CI

`--remote-no-ci` is for a plain git server: one that runs nothing on a pushed commit, such as a bare repository on
another disk. Cuttle pushes the branch `cuttle/<id>`, puts the change on `main` and pushes `main`, with no wait in
between. It goes with no `--remote-ci-*` setting.

Cuttle's own checks are unchanged, and you still approve each change. What you give up is the second opinion: nothing
outside this machine checks a commit before it goes onto the plant. If your git server has CI, name its checks.

A server that refuses the push of the branch sends the request back to review, and one that refuses the push of `main`
leaves it not applied, as with CI. A revert waits instead, and is tried again. A token file is needed for a `file://`
remote too, and over `https://` the user name sent with the token is always `x-access-token`.

A request that was waiting for CI when you restarted `serve` with `--remote-no-ci` goes on without that check. So does
a revert whose check had FAILED, and a request whose check failed while `serve` was down. Your approval and Cuttle's
own checks stand. The request's activity says once that it goes on without the check, and what was last heard of it.
The card and the MCP tools keep the same line as the flag `no-server-check`. A request that was approved but not yet
on its way to the git server gets no such line: it never waited for a check there.

## A revert before the server has it

With `cuttle serve --remote`, an approved change is pushed to your git server first and goes onto the plant after it. A
revert doesn't have to wait for that: while its push isn't through, its card on the front page offers **Apply now, push
later**. The second step says why it waits and which other changes go along. One revert goes at a time: until the git
server has it, no other is offered.

The commit on `main` names who did it and why the revert was waiting **when they clicked**
(`Cuttle-Sent-Before-Push: ana (at the click: remote down)`). The git server can be back by the time the commit is made.

A unit that can't run the revert is put back to what it ran. The card then offers **Try again**, which puts the same
revert on the plant once more: before its push is through, and after it until a newer change has been on its way there.
A restart of Cuttle doesn't try it again on such a unit, which goes on with the change that you took out. The front page
says so.

Whatever keeps a revert from the git server, its approval stays and it waits: no answer, a refused token, a protected
`main`, checks there that failed or never ran. When its push of `main` is refused, or somebody changed `main` there by
hand, the card shows one line of git commands that lets the revert through, for somebody who may change `main`. They
paste it as it is into a clone whose `origin` is this git server. The line needs the branch `cuttle/<id>`, which Cuttle
puts there. If the server refuses that branch, there is no line, and the card says so.

A revert that is approved, and whose branch the git server refuses or whose checks there aren't green, holds back every
other approval, for as long as that lasts. Get the checks green, apply it now, or stop or withdraw it.

Until the push is through:

- The plant runs a commit that the git server doesn't have. The front page says so in red.
- Cuttle changes nothing else on the plant. It tries the push again by itself.
- **Don't go back to an older version of Cuttle.** That one starts the plant on the git server's commit, which still
  has the change that you took out.
- **Don't move `main` of the system repository back.** `cuttle serve` doesn't start when `main` lacks such a revert. Put
  `main` on a commit that has it again. The error names the revert and its commit; so does `merge` in the revert's file
  under `requests` in the state folder.

## Signed go-aheads, for several instances

A system can have more instances than the one that builds. They need to know which version a person approved, and the git
server alone can't tell them: whoever can push to it could name any. So the builder signs. With `--signing-key`, every
push of `main` takes a **go-ahead** along: a small signed record at `refs/cuttle/go` that names, for each instance, the
commit that it may run and a hash of that commit's files. `main` and the go-ahead land together or not at all.

`cuttle serve` doesn't follow another instance's go-aheads yet. This is the builder's half. A system that never had a
`--signing-key` works as before.

### Make the keys

On the builder, once, as the user that runs `cuttle serve`:

```sh
cuttle builder-key new --name plc-1 --out ~/keys/plc-1.key
```

`plc-1` is the builder's name in `system.yaml` and in `CUTTLE_INSTANCE`. The command writes the private key (mode 0600)
and `plc-1.key.pub`. It never prints the private key, and neither does anything else in Cuttle.

A second machine that may become the builder gets a key **of its own**, made there. It must be for the same system, so
give it the first one's public file:

```sh
cuttle builder-key new --name plc-2 --out ~/keys/plc-2.key --system-from plc-1.key.pub
```

Then start the builder with its private key and the other one's public key:

```sh
cuttle serve ... --signing-key ~/keys/plc-1.key --builder-key ~/keys/plc-2.key.pub
```

Keep the key files out of the system repo, the state folder, `/usr` and the other folders that a sandbox can read. `serve`
refuses a key there. Keys never come from the repo or from `system.yaml`, since a request can change those.

### Keep a copy offline

If the builder's disk is lost and no copy of its key exists, every other instance has to be given a new one by hand.

1. Copy the private key to a USB stick: `cp ~/keys/plc-1.key /media/stick/`.
2. Check the copy: `cuttle builder-key show /media/stick/plc-1.key`. It must say `a private key, whole`, and the key id must
   be the one that `cuttle builder-key show ~/keys/plc-1.key` prints.
3. Unplug the stick and lock it away. Whoever has the key and may push to the git server decides what the plant runs.

### Set up the git server

- Only the builders may push `main` and `refs/cuttle/*`, and nobody else may delete or force them. On a plain git server, give
  only the builders' account write access to the repository. Rules for branches often don't cover `refs/cuttle/*`: check that yours do.
- The server must take an atomic push (`git push --atomic`) and a ref outside `refs/heads`.

This was tried with git 2.43 and a `file://` repository. Hosted git servers haven't been tried yet.

A server that takes no go-aheads is no use for several instances: `serve` says so and doesn't start. With one instance,
`main` goes there as it does without a key, and the log warns. If the server took go-aheads before and stops, `serve` starts
and the units run, but with several instances no change goes out.

Before the first go-ahead, the server's `main` and Cuttle's must be the same commit. If they aren't, a system of one instance
sorts that out with its next change. With several, push Cuttle's `main` there by hand once.

### What can't be signed

A version with a symlink, a submodule, one path twice, or a file name that Cuttle refuses isn't signed, and a change that has
one goes back to review. If such a file is on `main` already, take it out in the system repo by hand. With one instance, or
before the first go-ahead, you can also start `serve` once without `--signing-key` to let the change through that removes it.

### Starting without the key again

Once a go-ahead has landed, leaving out `--signing-key` doesn't free `main`. The units start in every case.

| What this Cuttle knows | What happens to `main` |
|---|---|
| another instance is the builder now | nothing is pushed, with the key or without it |
| it signed before, several instances | nothing is pushed until `serve` has the key again |
| it signed before, one instance | it is pushed without a go-ahead, and the log warns |

Cuttle reads this from its own system repo. It doesn't stop a machine whose system repo was lost or restored from an old
copy, or a person who may push. Only the git server's own rules do.

### When the go-ahead on the server isn't Cuttle's last one

Cuttle never writes over a go-ahead that it doesn't expect. It says so on the card, and the log has the whole text with the
git command to use. The units keep running.

| What Cuttle says | What it can be | What to do |
|---|---|---|
| the go-ahead is gone | somebody deleted the ref, or the server was restored | First make sure that no other builder has taken over. Then put it back with the command in the log. With one instance Cuttle does it by itself |
| it is an older one | the server was restored from a copy | the same |
| no key held here signed it | somebody else wrote there | Find out who can push. Then the same |
| it has this Cuttle's own key, and this Cuttle didn't make it | this machine or its system repo was restored from a copy | Take the server's over with the command in the log |
| the same | **somebody has a copy of the key** | See below |
| another instance is the builder now | it has taken over, with its own key | This Cuttle pushes nothing any more |

### A key was stolen

A thief needs the key **and** the right to push. Take the right away first, since that works at once:

1. Withdraw the builders' push access at the git server, and give a new token only to the builder that you trust.
2. Make new keys, and give every instance the new public ones.
