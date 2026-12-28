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
