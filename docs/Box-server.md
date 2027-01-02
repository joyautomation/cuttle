# One address for the other boxes

`reef box-serve` runs beside the builder, on the same machine. It is the one address that the other machines of a site reach,
and it does two things: it hands out a copy of the system repository, to read only, and it passes on to `reef serve` what the
instances report. So a small site, or a place to try things, needs no git server and no proxy of its own.

**The builder's machine is then also the git server.** If its disk is lost, both are lost: the builder and the copy that every other
machine follows. The units run on. Never take this as the default for a real plant: give that a git server on
[another machine](Git-server.md).

- **It can't be written to.** It starts `git upload-pack` itself, which only reads, and has no route for a push. It runs as a
  user of its own, who can only read the copy, its settings and the list of tokens. It refuses to start if it can
  write the copy or the folder of the tokens.
- **It shows `main` and the go-ahead**, and the go-aheads from before Reef had its name. Other branches and commits can't be
  fetched, by their id neither. Still put nothing secret into the repository: git doesn't promise to hide what is in the same one.
- **Each box has a git token of its own**, for its own address `https://<address>:8444/git/<instance>`. A call without it starts nothing.
- **Of `reef serve` it passes on one call**, the report of an instance. Everything else has the answer "not found".
- **Boxes know it by its key**, not by a CA. It speaks TLS 1.3 only. See [Know a server by its key](Git-server.md#know-a-server-by-its-key).
- **The builder keeps the address that a report came from**, as box-serve saw it. Another user of the machine can't state one:
  the two share a secret. What runs as `reef`, a unit too, or as root, can. The address tells who held the token, and doesn't
  prove which machine it was. The page doesn't show it yet.
- It writes no path, token or header of a call to its log.

Instances can't file requests over it, and runners can't use it.

## Set it up once

The commands are for Ubuntu 24.04, with the builder and box-serve as services. They take these names, so put your own in their place:

| | |
|---|---|
| `192.0.2.5` | the address of this machine in the site's network, and `192.0.2.0/24` that network |
| `reef` | the user that runs `reef serve`, with the home `/var/lib/reef` |
| `/var/lib/reef/system.git`, `/var/lib/reef/state` | the system repository and serve's state folder |
| `/var/lib/reef/keys/plc-1.key` | the builder's [signing key](Git-server.md#make-the-keys), and `plc-1` its instance |
| `/usr/local/bin/reef`, `/usr/local/bin/naut` | the programs, owned by root |

**1. A user for box-serve.** It can't sign in, and is in no group but its own. Don't put `reef` in that group either: whoever is in
it can read the TLS key.

```sh
sudo useradd --system --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin reef-box
```

**2. The key.** The command makes it and prints its pin, which is not secret. Keep the line: it goes into the settings.

```sh
sudo install -d -o root -g root -m 0755 /etc/reef-box
sudo reef box-serve key --out /etc/reef-box/tls.key
sudo chown root:reef-box /etc/reef-box/tls.key
sudo chmod 0640 /etc/reef-box/tls.key
```

`sudo reef box-serve pin --key /etc/reef-box/tls.key` prints the pin again.

**3. The secret that the two services share.** The user `reef` owns it, and box-serve reads it through its group.

```sh
head -c 32 /dev/urandom | base64 | sudo install -o reef -g reef-box -m 0440 /dev/stdin /etc/reef-box/secret
```

**4. The bare copy** that the builder pushes to. `--shared=0644` keeps what is pushed later readable for box-serve, whatever
the builder's umask is. The last line brings `main` there, by hand this once.

```sh
sudo install -d -o reef -g reef -m 0755 /srv/reef
cd /
sudo -u reef git init --bare -b main --shared=0644 /srv/reef/plant.git
sudo -u reef git --git-dir /var/lib/reef/system.git push file:///srv/reef/plant.git refs/heads/main:refs/heads/main
```

**5. The folder for the git tokens.** Only `reef` writes there. The file in it has hashes, and no token.

```sh
sudo install -d -o reef -g reef-box -m 0750 /var/lib/reef-box
```

**6. The settings.** Root owns them, and box-serve refuses a file, or a folder above it, that anybody else could change. Put the pin of
step 2 in the place of `PIN`.

```sh
sudo tee /etc/reef-box/settings.json >/dev/null <<'EOF'
{
  "listen": "192.0.2.5:8444",
  "pin": "PIN",
  "key": "/etc/reef-box/tls.key",
  "repo": "/srv/reef/plant.git",
  "git_tokens": "/var/lib/reef-box",
  "runner_addr": "127.0.0.1:8081",
  "secret": "/etc/reef-box/secret"
}
EOF
sudo chmod 0644 /etc/reef-box/settings.json
```

**7. The builder's service.** Without one yet, this is a whole one. If you have one, add the last six options to it. The file with the sign-in token
has two lines, `REEF_INSTANCE=plc-1` and `REEF_TOKEN=...`, mode 0600. `--remote-token-file` is asked for with a `file://` address too: any
word in a file of `reef`'s own, mode 0600, will do.

```sh
sudo tee /etc/systemd/system/reef.service >/dev/null <<'EOF'
[Unit]
Description=Reef
After=network-online.target
Wants=network-online.target

[Service]
User=reef
EnvironmentFile=/var/lib/reef/keys/serve.env
ExecStart=/usr/local/bin/reef serve --repo /var/lib/reef/system.git --state /var/lib/reef/state \
  --naut /usr/local/bin/naut --addr 127.0.0.1:8080 \
  --signing-key /var/lib/reef/keys/plc-1.key --remote file:///srv/reef/plant.git \
  --remote-token-file /var/lib/reef/keys/remote.token --remote-no-ci \
  --runner-addr 127.0.0.1:8081 --box-serve /etc/reef-box/settings.json
Restart=on-failure
RestartPreventExitStatus=2

[Install]
WantedBy=multi-user.target
EOF
```

**8. box-serve's service.**

```sh
sudo tee /etc/systemd/system/reef-box.service >/dev/null <<'EOF'
[Unit]
Description=Reef's address for other boxes
After=network-online.target
Wants=network-online.target

[Service]
User=reef-box
Group=reef-box
ExecStart=/usr/local/bin/reef box-serve --settings /etc/reef-box/settings.json
Restart=on-failure
RestartSec=5
RestartPreventExitStatus=2
UMask=0077
NoNewPrivileges=yes
CapabilityBoundingSet=
ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
PrivateDevices=yes
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectControlGroups=yes
RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX
RestrictNamespaces=yes
RestrictSUIDSGID=yes
LockPersonality=yes
MemoryMax=3G
TasksMax=256

[Install]
WantedBy=multi-user.target
EOF
```

**9. The firewall.** Only port 8444 is open, and only to the site's network. **If you are signed in over ssh, let ssh in first**, or the
last command shuts you out: `sudo ufw allow OpenSSH`.

```sh
sudo ufw default deny incoming
sudo ufw allow from 192.0.2.0/24 to 192.0.2.5 port 8444 proto tcp
sudo ufw enable
```

**10. Start both, and look.** box-serve's log says `listening on https://192.0.2.5:8444` and the pin.

```sh
sudo systemctl daemon-reload
sudo systemctl enable --now reef reef-box
systemctl status reef reef-box
```

Then, on another machine of the site, with your pin. It prints `not found`, which is the right answer: the way is open, and the key is the right one.

```sh
curl -sk --tlsv1.3 --pinnedpubkey 'sha256//<44 characters>' https://192.0.2.5:8444/
```

## Let a box follow

On the builder's machine, make the instance's join file and its two tokens. [Set one up](Git-server.md#set-one-up) says what comes before
the join file, and what it is good for. Each token goes to a new file, and is never printed:

```sh
cd /
sudo -u reef reef instance add plc-2 --repo /var/lib/reef/system.git --signing-key /var/lib/reef/keys/plc-1.key --out /var/lib/reef/plc-2.join
sudo -u reef reef git-token add --box-serve /etc/reef-box/settings.json --name plc-2 --out /var/lib/reef/plc-2.git-token
sudo -u reef reef instance-token add --state /var/lib/reef/state --name plc-2 --out /var/lib/reef/plc-2.report-token
```

Carry the join file and both tokens to the box, and remove the tokens here. **The tokens are secret.** On the box, both files have mode 0600.

There, join first. It prints the instance's own sign-in token, once:

```sh
reef instance join plc-2.join --state ~/state
```

Then start it with that token in `REEF_TOKEN`, and with one address and one pin for both:

```sh
reef serve --state ~/state \
  --follow https://192.0.2.5:8444/git/plc-2 --follow-pin 'sha256//<44 characters>' --follow-token-file ~/plc-2.git-token \
  --report https://192.0.2.5:8444 --report-pin 'sha256//<44 characters>' --report-token-file ~/plc-2.report-token
```

- **Take a box's tokens away:** `sudo -u reef reef git-token revoke --box-serve /etc/reef-box/settings.json --name plc-2`, and
  `sudo -u reef reef instance-token revoke --state /var/lib/reef/state --name plc-2` for its reports.
  Both count from the next call on, without a restart. The units on the box run on.
- **See them:** `sudo -u reef reef git-token list --box-serve /etc/reef-box/settings.json`.

## When something changes

- **The key was stolen, or you make a new one:** whoever has it can pass for this machine, read each token that is sent, and hold back
  what is new. Remove the old one (`sudo rm /etc/reef-box/tls.key`), make a new key as in step 2, put its pin into the settings, and restart
  both services. Then change the pins on **each box by hand**, revoke its two tokens, and make new ones with
  the last two commands for the builder's machine under [Let a box follow](#let-a-box-follow). Nothing can be made to run on a box with that
  key alone: every box checks the builder's signature.
- **This machine gets another address:** change `listen` and the firewall, restart both services, and change the address on each box by hand.
- **`reef serve` is stopped:** boxes still read the copy. Their reports have no answer until it is back, and their pages say so.
- **box-serve is stopped:** the units everywhere run on. Nothing new reaches the boxes, and no report reaches the builder.

## If it doesn't start

box-serve ends with a sentence that says what is wrong, and systemd doesn't try again: `journalctl -u reef-box`. When it can't listen
on its address, because the address isn't this machine's or the port is taken, systemd does try again, every 5 seconds.

| It says | What to do |
|---|---|
| a folder "can be changed by another user", or a file "nobody else can write" | `sudo chown root:root` and `sudo chmod go-w` for the one that it names |
| "can write to ..." | its user owns the copy, or is in a group that may write there. Look at `id reef-box` and at step 4 |
| "the settings have another one" | the pin in the settings isn't that of the key: `reef box-serve pin` prints the right one |
| git "can't hand out" the copy, or "must be a bare repository that box-serve's user can read" | its user can't read all of it, often since it was made without `--shared=0644`. See below |
| it runs, and at a box's call for git it asks "Can box-serve's user read all of" the copy? The box says "not our ref" | the same, for files that came later. See below |

For a copy without `--shared=0644`:

```sh
sudo -u reef git --git-dir /srv/reef/plant.git config core.sharedRepository 0644
sudo chmod -R a+rX /srv/reef/plant.git
```

## Limits

A call for git may take 10 minutes, the list of refs 1 minute, and 4 calls run at once, at most 3 of one box. A report may have 64 KB. One address has at most
32 connections. What is over a limit is refused, and a box tries again by itself.
