# Cuttle on Ubuntu 24.04

Do this once on every Ubuntu machine that runs `cuttle serve` or `cuttle runner`. It takes
someone with sudo. Without it neither starts, and its message names this setup.

Tested on 24.04.5. On a later Ubuntu start Cuttle first: if it needs this setup, it says so.

## Why

Cuttle runs agents, checks and twins in a sandbox built with bubblewrap. Ubuntu 24.04
lets a program make such a sandbox only if an AppArmor profile says so, and has none turned on
for its own bubblewrap. Cuttle doesn't run an agent or a check without its sandbox instead.

## First: an account of its own

The setup lifts Ubuntu's limit for a group of accounts: for every program they run, not only for
Cuttle. So give Cuttle an account that does nothing else. `sudo adduser cuttle` makes one, with a
group of the same name that holds only that account.

If Cuttle has to run as an account that does other things too, such as your own login, at least
make a group for it. Then every program of that account gets the exemption, but no other
account does:

```sh
sudo groupadd cuttle
sudo usermod -aG cuttle <account>
```

Do the same **if serve and a runner run as two accounts** on one machine: one group with both in it.
After `usermod`, sign the account in again (its services too) before you start Cuttle.

**Don't name a group that others share**, such as `users` or `domain users`. `getent group <name>`
doesn't settle that: it leaves out every account that has the group as its primary group.

## Set it up

As the person with sudo. Put Cuttle's account in place of `<account>`, the full path of its `cuttle`
in place of `<cuttle>`, and the group in place of `<group>`:

```sh
sudo apt install bubblewrap
sudo -u <account> <cuttle> sandbox-setup | cat > ~/cuttle-sandbox-setup.sh
less ~/cuttle-sandbox-setup.sh                   # read it: the next line runs it as root
sudo sh ~/cuttle-sandbox-setup.sh <group>
```

Then start Cuttle again.

Keep to this form. Cuttle's account can usually change its own `cuttle`, so never run that program
as root or as yourself, and never send what it prints straight to a root shell. Here it runs with
its own account's rights, `cat` writes the file as you, and root runs the file that you read. Take
the commands from this page, not from Cuttle's log, which its account writes too.

It installs two files, and prints which group it opened:

- `/opt/cuttle/libexec/cuttle-bwrap`: a copy of Ubuntu's `/usr/bin/bwrap`, owned by root, that
  only the group you named can run.
- `/etc/apparmor.d/cuttle-bwrap`: a profile that lifts the limit for that copy.

Ubuntu's own bubblewrap and the limit itself stay as they are. Cuttle uses the copy whenever it
is there, and refuses to start if someone other than root owns it or could have changed it.

### If it refuses

**"/opt/cuttle must be a directory that only root can write to"** (or `/opt`, or
`/opt/cuttle/libexec`): whoever can write there could swap the copy. Look at it with
`ls -ld /opt /opt/cuttle /opt/cuttle/libexec`. A link or a file of that name has to be moved away.
For a directory, give it to root, then run the setup again:

```sh
sudo chown root: /opt/cuttle
sudo chmod 0755 /opt/cuttle
```

What is inside keeps its owner, so a Cuttle installed in `/opt/cuttle/bin` still runs. But its
account can then no longer add or rename things directly in `/opt/cuttle`.

**In a container** (Docker, LXC) the setup doesn't help: the limit and AppArmor belong to the
machine outside, and the container has limits of its own. Run Cuttle on the machine itself or in
a virtual machine.

## After an update of bubblewrap

The copy doesn't get Ubuntu's updates. When it differs from `/usr/bin/bwrap`, serve and the
runner log a warning at their start and go on. To refresh it, do the commands of "Set it up" again,
with the same group; `stat -c %G /opt/cuttle/libexec/cuttle-bwrap` prints it.

They look only when they start. If yours run for months, do it whenever Ubuntu updates bubblewrap.

## Take it away

Write and read the file as in "Set it up", then:

```sh
sudo sh ~/cuttle-sandbox-setup.sh --undo
```

Cuttle then doesn't start on this machine until you set it up again. If `/opt/cuttle` holds other
files, they and the directory stay. If it can't take everything away, it says what is left.

## What it opens

Ubuntu's limit is there because user namespaces have helped attackers reach bugs in the kernel.
**Everyone in the group you name can make them through the copy, with any program, as on a Linux
without the limit.** That includes every account that has the group as its primary group. This is
why Cuttle should have an account, or at least a group, of its own.

**It also holds for everything that runs inside Cuttle's sandbox, the agent's code included:** a
program started through the copy keeps its exemption. In there Ubuntu's limit is no longer a
second wall. What stops those programs from making user namespaces is the sandbox itself:
bubblewrap turns them off inside, and the copy isn't visible there. Cuttle's tests check this on
an Ubuntu with the limit on.
