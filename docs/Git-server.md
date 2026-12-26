# A revert before the git server has it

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
