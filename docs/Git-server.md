# A revert before the git server has it

With `cuttle serve --remote`, an approved change is pushed to your git server first and goes onto the plant after it. A
revert doesn't have to wait for that: while its push isn't through, its card on the front page offers **Apply now, push
later**. The second step says why it waits and which other changes go along.

Until the push is through:

- The plant runs a commit that the git server doesn't have. The front page says so in red.
- Cuttle changes nothing else on the plant. It tries the push again by itself.
- **Don't go back to an older version of Cuttle.** That one starts the plant on the git server's commit, which still
  has the change that you took out.
- **Don't move `main` of the system repository back.** `cuttle serve` doesn't start when `main` lacks such a revert. Put
  `main` on a commit that has it again: its card has the id, and so does `merge` in its file under `requests` in the
  state folder.
