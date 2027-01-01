# A runner on another machine

`cuttle runner` can work on another Linux machine than Cuttle. It calls Cuttle over https, takes a
request, runs the agent in its own sandbox, and sends the changed files back. Cuttle never calls the runner.

Cuttle has no https of its own: a proxy on the Cuttle host does that part. This page has two ways,
[Tailscale](#1a-with-tailscale) and [Caddy with its own CA](#1b-without-tailscale-caddy), which needs no internet.

## Read this first

- **What crosses the link:** the text and attachments of a request, live values of the plant, and the
  units' files; back come the agent's output and the changed files. So the runner takes only https with a
  valid certificate, TLS 1.3 or later. No option turns that off. Plain http works only to the runner's own machine.
- **Whoever holds a runner's token** can, from anywhere that reaches the address: take the requests that this
  runner may take and read their files, send back changes of their own under this runner's name, and hold up or
  use up requests. Cuttle checks those changes in its sandbox like any other, and a person still approves each one.
- **They can't** approve, reject, answer, comment or revert, sign in, or use the API for agents (MCP).
- **A runner token doesn't expire.** It works until you [revoke it](#stop-a-runner). Make one for each machine.

## 1. Give the runners an address (on the Cuttle host)

Start `cuttle serve` with two more options:

```sh
cuttle serve ... --addr 127.0.0.1:8080 --runner-addr 127.0.0.1:8081 --runner-origin https://<name>:8443
```

- `--runner-addr` opens a second address on this machine that serves runners, and the
  [reports of other instances](Git-server.md#let-the-builder-show-what-it-runs), and nothing else: no sign-in page, no
  plant screens, no API for agents. The proxy passes on to this one. The front page's address then no longer takes
  runners, so a runner on the Cuttle host itself uses `http://127.0.0.1:8081` from now on.
- `--runner-origin` is the address that runners on other machines use, exactly as they will type it.

**With any proxy in front of the front page, set `--runner-addr`**, also if you have no remote runner. Without it
the front page's address takes runners too, meant for this machine only. A proxy that hides that it is one, as nginx
does unless told otherwise, looks like this machine, and then only the token guards the runners' part.

Serve's log says where runners connect, in a line that starts with `runners: --server`.

### 1a. With Tailscale

Turn on https certificates for your tailnet in Tailscale's admin console. `<name>` is the host's full name there, such as
`cuttle.example.ts.net`; note that it then stands in the public logs of certificates.

```sh
tailscale serve --bg --https=8443 8081
tailscale serve status
```

Allow port 8443 of this host only to the runners' machines, in your tailnet's access rules.

### 1b. Without Tailscale: Caddy

Ubuntu has it: `sudo apt install caddy`. `<name>` is the host's IP address or name in the plant's network, such as `10.0.0.5`. This is the whole
`/etc/caddy/Caddyfile`, if Caddy does nothing else here:

```
{
	skip_install_trust
	auto_https disable_redirects
}
https://10.0.0.5:8443 {
	bind 10.0.0.5
	tls internal
	reverse_proxy 127.0.0.1:8081
}
```

`tls internal` makes Caddy its own certificate authority (CA). `disable_redirects` keeps port 80 closed. `bind` takes
the host's own IP address in the plant's network, also if `<name>` is a name: Caddy then listens on that one only. Load it, and
copy out the CA's certificate, which the runners will need:

```sh
sudo systemctl reload caddy
sudo cat /var/lib/caddy/.local/share/caddy/pki/authorities/local/root.crt > ~/root.crt
```

Take `root.crt` only. The file `root.key` beside it can make certificates that your runners trust: it stays where it is.

Let the host's firewall open port 8443 to the runners' machines only. With `ufw`, first look whether it is on:

```sh
sudo ufw status
```

It must say `active`. Ubuntu comes with `ufw` off, and then a rule does nothing: the port is open to the whole network. If it
says `inactive`, allow ssh first, or you lock yourself out, and then turn it on. `ufw` then refuses every connection from outside
that no rule allows, so also allow whatever else others reach on this host:

```sh
sudo ufw allow OpenSSH     # or your own ssh port: sudo ufw allow <port>/tcp
sudo ufw enable
```

Then, for each runner's machine:

```sh
sudo ufw allow from <runner's IP address> to any port 8443 proto tcp
```

**If your plant has a CA already,** give the proxy a certificate from it and use that CA's certificate as `root.crt`.

**Another proxy** must pass on the name it was called by (`Host`), speak TLS 1.3, let an answer take 40 seconds, and take
uploads of 320 MiB. nginx refuses more than 1 MiB unless told otherwise. Don't use a service that ends https on a
machine that isn't yours: it reads the token and the files.

## 2. Make a token (on the Cuttle host)

As the user that runs `cuttle serve`, with that serve's state directory:

```sh
cuttle runner-token add --state <serve's state directory> --name shop-pc --out shop-pc.token
```

This makes a token for a runner with an Anthropic API key. For a runner on your own Claude subscription, add
`--auth subscription`; it then takes only its owner's requests. Step 4 has a command for each. The
token is only in that file and is printed nowhere.

## 3. Set up the runner's machine

It needs what the Cuttle host needs: Linux, tested on Ubuntu 24.04, with the
[sandbox set up](Ubuntu-setup.md); not a container.

**WSL is not supported.** An agent that breaks out of the sandbox there can reach your Windows files and programs.
Don't use Cuttle in WSL on a PC that can reach a plant.

Put on the runner's machine:

- `cuttle` and `naut`, built as in the [README](../README.md). **`naut` must be the very version that Cuttle runs**;
- the `claude` program of the version that the README names;
- the token, and with Caddy its `root.crt`. Copy both with `scp`, not through a chat:

```sh
mkdir -p ~/.config/cuttle
scp <user>@<cuttle host>:<path>/shop-pc.token ~/.config/cuttle/runner-token
scp <user>@<cuttle host>:root.crt ~/.config/cuttle/root.crt
chmod 600 ~/.config/cuttle/runner-token
chmod 644 ~/.config/cuttle/root.crt
```

`root.crt` is no secret, but it must arrive unchanged: whoever can swap it can pose as your Cuttle. Keep it in a folder
that only you can write. Compare what `sha256sum` says on both machines. Then delete the token's file on the Cuttle host.

## 4. Start it

With an Anthropic API key, for a token made as in step 2:

```sh
cuttle runner --server https://<name>:8443 --server-ca ~/.config/cuttle/root.crt --token-file ~/.config/cuttle/runner-token \
  --naut <naut> --claude <claude> --claude-version <its version> --anthropic-key-file <file>
```

On your own Claude subscription, for a token made with `--auth subscription`:

```sh
cuttle runner --server https://<name>:8443 --server-ca ~/.config/cuttle/root.crt --token-file ~/.config/cuttle/runner-token \
  --naut <naut> --claude <claude> --claude-token-file <file>
```

With Tailscale leave `--server-ca` out. With it, only that CA counts for this address, and none of the CAs that
the machine trusts otherwise. The file with the key or the Claude token must be yours, with mode 0600;
the README's step 6 makes the Claude token. The log should say
`taking from https://<name>:8443`, and no line with `retrying` after it.

If a supervisor such as systemd starts it, let it start again after an end, but not after exit code 3 (another `naut`
version) or 4 (the runner stopped taking requests: the agent can't start, or Cuttle doesn't take the token, which is revoked or
wrong): these want a person. After exit code 5 (a check
of [its virtual machine](#in-a-virtual-machine-on-a-mac) failed, and no request was taken) let it start again, once a minute.

## In a virtual machine on a Mac

`cuttle runner` needs Linux. On a Mac that is a virtual machine, which can also keep the agent away
from your own files, if none of them are in it. [A script makes one](#make-the-virtual-machine-on-a-mac).

**Not ready yet: no runner has worked on a real Mac, so in this version none starts in a virtual machine on Apple's virtualization,** with `--guest=lima` or without. A Linux machine that isn't on a Mac is
the way until then. What follows is what is there so far. We looked at such machines on one Mac (Apple's processor, macOS 27.0.1, Lima 2.3.2), each right after its
first start: at what is mounted in them, and at the runner's account. The checks below pass for what we saw in the one made as this page says, and refuse one with the Mac's home or one folder in it.
Nobody has tried the script, a runner or a request there, a second start, sleep, a Mac with an Intel processor, or a machine made with `--plain`, which this page asks for now.

- **On a Mac, with [Lima](https://lima-vm.io)** (2.3 or later, `vz`): the runner's option is `--guest=lima`, which refuses every machine for now. The checks behind it, before each request:
  that no folder of the Mac is mounted, that Lima's agent isn't there (see `--plain` [below](#make-the-virtual-machine-on-a-mac)), that its files are on the machine's own disk, and that its account has no way to root:
  a group of its own and no other, no capabilities, no Docker, and `NoNewPrivileges=yes` in its systemd unit. At the start and then about once an
  hour it also asks `sudo` and the user database: no rule of `sudo` may work without a password, not even for one command. If a
  check fails or can't be made, it says why and ends with exit code 5. While a request is worked on nothing is checked. It can't
  see the Mac's settings, such as Lima's `hostLoopback` or a port that somebody forwards there. The account needs a systemd user manager (`loginctl enable-linger <account>`):
  the runner asks `sudo` by way of it, and that takes systemd 254 or later (Ubuntu 24.04 has 255).
  The script below makes the account and the unit so. By hand, make the account with `useradd -m`: Ubuntu's `adduser` also puts it
  into the group `users`, and an account in a second group is refused.
  In a system unit with `User=`, also set `XDG_RUNTIME_DIR=/run/user/<uid>`: such a unit doesn't have it, and without it the
  runner can't reach the user manager, `enable-linger` or not.
- **A kind of mount that a fresh machine doesn't have is refused,** also if it isn't the Mac's, and so is all that is new under `/mnt`: a further disk of Lima's, Rosetta's folder, or the first snap that is installed.
  The line in the log names it. Lima's own small disk at `/mnt/lima-cidata`, which has your user name and Lima's settings on it, may stay if it is mounted so that only root can read it, as Lima does.
  **Not seen:** a further disk that somebody mounts by hand outside `/mnt`, with a filesystem that the machine has anyway, such as ext4.
- **Any virtual machine on Apple's virtualization, also without Lima,** is refused without `--guest=lima` too, so that none runs unchecked by mistake.
  The checks are the same for all of them, and a container in one is refused too. **One that Lima runs on QEMU doesn't look like a Mac's:** `--guest=lima` refuses it, but without `--guest` a runner works in it
  and checks nothing. Don't use one for a runner.
- **Upgrade Cuttle first, then the runner.** A runner with `--guest` tells Cuttle its kernel's version, and a Cuttle from
  before that refuses it.

### Make the virtual machine on a Mac

**It isn't ready yet** (see above). CI runs the script, and the runner's checks, in a virtual machine on x86-64 Linux that has the names
of a Mac's. On a real Mac only `limactl create` and `limactl start` below were tried, with other sizes and without `--plain`.

Do steps 1 and 2 first. Then, on the Mac, make a machine that shares no folder with it and has no program for containers:

```sh
brew install lima
limactl create --name=cuttle --vm-type=vz --plain --mount-none --containerd=none '--set=.networkOpts.hostLoopback = false' \
  --cpus=4 --memory=8 --disk=60 template:ubuntu-24.04
limactl start cuttle
```

`hostLoopback = false` (Lima 2.3 or later) keeps the machine away from programs that listen only on the Mac itself. The runner
can't check that. What the Mac offers to its whole network the machine still reaches, like any other computer there.

**`--plain` closes the other direction.** Without it Lima forwards the machine's ports to the Mac: when any program in the machine listens on a TCP or UDP port, on `127.0.0.1`, `::1` or all
addresses, Lima opens the same port on the Mac's own `127.0.0.1` and passes connections in. A program that got out of the sandbox could so pose as a local service that your browser or
your tools trust at `localhost`. With `--plain` there is no agent of Lima's in the machine, and the Mac's side doesn't look for ports. All this is by the source of Lima 2.3.2; we haven't tried it.

- **The runner refuses a machine that has Lima's agent.** `--plain` counts only when a machine is made, so make that one anew.
- **Add no `portForwards` with `static: true`.** Lima sets those up with `--plain` too, and the runner can't see them.
- **A rule with `ignore: true` is no way around `--plain`.** As one would write it, it doesn't cover programs that listen on all addresses, and those are still forwarded.
- Lima no longer sets the machine's clock. Ubuntu does that itself, over the network. After the Mac slept, the clock can be behind for a while.

Put Cuttle's archive for `linux_arm64` (`linux_amd64` on an Intel Mac) into it. Check it first, as the README says:

```sh
limactl copy cuttle_<version>_linux_arm64.tar.gz cuttle:
limactl shell --workdir=/ cuttle
```

You are now in the machine. Print the setup, read it, and run it:

```sh
cd
tar -xzf cuttle_*.tar.gz
./cuttle guest-setup | cat > ~/guest-setup.sh
less ~/guest-setup.sh                 # read it: the next line runs it as root
sudo sh ~/guest-setup.sh lima https://<name>:8443 subscription own-ca
```

- `subscription` is for your own Claude plan; `api-key` is for an Anthropic API key, with a token made for that.
- `own-ca` goes with Caddy and its `root.crt`. Leave it out with Tailscale.

It takes some minutes: it downloads `claude` (300 MB) and builds `naut`. At the end it prints how to put the token and the
key in, and how to start the runner. That is for later: put no token and no key into the machine while the runner refuses to work there.

- **It is only for a fresh machine that does nothing else.** Before it changes anything it refuses one that isn't a virtual machine
  on Apple's virtualization with Ubuntu 24.04, or that has a program for containers, another person's account, another folder in
  `/home`, or files in your home there that it doesn't know. It looks nowhere else: not at hidden files in your home, nor at work
  in `/srv` or `/var`. Once it has begun, a later run no longer looks at accounts and homes.
- **It can run again:** after a run that stopped half-way, or to install a newer Cuttle. Unpack that one and print its own script.
  If the runner is running then, **the update takes effect only after a restart of the runner, and the restart is needed**: until
  then the old runner works with new programs that it hasn't checked. The script doesn't restart it, since that ends a request that is
  worked on; it says so at its end, with the command.
- **The machine updates itself,** and restarts at 04:00 when an update needs it. A request that is worked on then is
  cut off, and Cuttle gives it to a runner again.
- **When the runner ends** it is started again after a minute, but not after exit code 3 or 4, which want a person.
- **To take it all away,** delete the machine: `limactl delete --force cuttle`. Then [revoke its token](#stop-a-runner).

## In a virtual machine on Windows

**Not ready yet:** `hyperv/cuttle-hyperv.ps1` makes the virtual machine, starts it when Windows is restarted and watches it. A real agent has worked on six small requests in it, with a Claude subscription, on a PC that was a virtual machine itself: four came to review, two came back with questions. Nobody has run it on a real PC or with an API key. Don't rely on it before these lines are gone.
Nobody has tried it with **fast startup, sleep or hibernation** either. With fast startup, which is usual, "Shut down" in Windows's menu isn't a full one: when the PC is turned on again, the runner's machine may stay off, or run on without the look at every setting that `-Start` takes first. "Restart" is a full one.

### Make the machine

You need Windows 11 with Hyper-V on an Intel or AMD PC. So far `-Install`, `-Verify`, `-Start`, `-Watch`, `-Update` and `-Remove` were tried, on Windows 11 Pro in a PC that was a virtual machine itself. One case of `-Install` wasn't: that it turns the machine off when that one reaches the PC from inside. Home has no Hyper-V, and a PC with an Arm processor can't be used. It takes 6 GB of
memory for as long as the machine is on, and 40 GB of disk, later up to 64. The script refuses a PC where it can't close every way that it knows of: with Windows Firewall
off or taken over by another product, with a VPN on that takes most of the internet, or with a NAT there already, as Docker can make one. Nothing in it leaves a part out.

1. On Cuttle's machine make a token, as for every runner. Put it in a file, and your Anthropic API key in another, each alone and as plain text. For your own Claude subscription make the token with `--auth subscription`, and put what `claude setup-token` prints into the other file.
2. Get `ubuntu-24.04.5-live-server-amd64.iso` from <https://releases.ubuntu.com/24.04/>, and from Cuttle's release the `linux_amd64` archive and `SHA256SUMS`. The script downloads nothing.
3. Put `cuttle-hyperv.ps1` and `autoinstall.yaml` in one folder, and read the script. Then open Windows PowerShell as administrator, **in a window on the PC itself, not over ssh**, where Windows's own ssh hangs with big files:

```powershell
powershell -ExecutionPolicy Bypass -File .\cuttle-hyperv.ps1 -Install -Server https://cuttle.example.com:8443 -CuttleAddress 192.0.2.7 -Resolver 192.0.2.1 `
  -Iso ubuntu-24.04.5-live-server-amd64.iso -Archive cuttle_<version>_linux_amd64.tar.gz -Sums SHA256SUMS -TokenFile token.txt -KeyFile key.txt
```

   With a subscription add `-Mode subscription`.

4. When the machine's window asks `Continue with autoinstall?`, type `yes` there. The rest needs nobody.
5. Delete these two files, `token.txt` and `key.txt`.

- **`-Resolver`** is the one DNS server that the machine asks. A public one keeps it off your network. With the PC's own, that server is one machine of your network that it can talk to.
- **`-Deny 203.0.113.0/24`** closes a network to the machine. Private ones are closed anyway, and so is all that the PC has a route to at that time. **A plant that uses public addresses behind its
  router needs this**, since from the PC they look like the internet.
- **A company's proxy** is no way out for it: it needs ports 80 and 443 directly.
- **It has Cuttle's address built in,** and the DNS server's. When one changes, take the machine away and make it again: `-Remove`, then `-Install`.

### While it is there

Run these as administrator. Windows keeps a copy of the script where only administrators can change it:

```powershell
powershell -ExecutionPolicy Bypass -File C:\ProgramData\Cuttle\cuttle-hyperv.ps1 -Verify
```

- **`-Verify`** compares every setting on the PC with what it must be, and changes nothing.
- **`-Start`** does the same, and starts the machine if all are right. The task `Cuttle-Start` does it when Windows is restarted. **Always start the machine this way, never in Hyper-V Manager:** that looks at nothing, and only the next round of the watch would find what is wrong.
- **The task `Cuttle-Watch` looks every 10 minutes while the machine is on.** If a setting is wrong or can't be read, it turns the machine off at once, without a shutdown: a machine that was taken over needn't obey one. A request that
  is worked on then goes to a runner again. The usual reasons are a program that you installed, which put itself on the machine's network, and a VPN with public addresses. While `-Update` or another run of the script is
  at work, a round can come up to 5 minutes later.
- **If the event log names something `bound to that adapter`,** a program put itself on the machine's network, and no mode of the script takes it off. Do it yourself, then run `-Start`:
  `Disable-NetAdapterBinding -Name 'vEthernet (CuttleNAT)' -AllBindings -ComponentID <the name in the log>`
- **A machine that was taken down stays off** until Windows is restarted or you run `-Start`, and both look at everything first. Why it went is in the event log: Event Viewer, Windows Logs, Application, source `Cuttle`.
  One that you stopped yourself with `Stop-VM cuttle` stays off in the same way. If you asked it to shut down and it doesn't, restart Windows: until then Windows can't turn it off either.
- **`-Update -Archive <new archive> -Sums <its SHA256SUMS>`** brings another release of Cuttle into the machine, which it starts if it is off, and restarts the runner, which ends a request that it works on. Use the script of that release for it: it takes the
  old one's place. Ubuntu's own updates come by themselves, with a restart at 04:00 when one needs it.
- **Never export, checkpoint or copy the machine.** Its disk holds the runner's token and the API key or Claude token, and an export of a machine that is on holds its memory too. If a copy got away, [revoke the runner's token](#stop-a-runner), and at Anthropic delete the key or revoke the Claude token.
- **Never delete `C:\ProgramData\Cuttle` by hand.** The two tasks would stay, and then any account on the PC could make that folder again, with a script in it that Windows runs with all rights. Use `-Remove`.
- **Only administrators may write to the folders in the system's `PSModulePath`.** That is so unless a program changed it. Windows runs the two tasks with all rights, and they load PowerShell's modules from there.
- **`-Remove`** takes away all that `-Install` made, after it has shown the list and asked. The disk is deleted, not overwritten, so what was on it can stay on the PC's drive. Only this ends its use: [revoke the runner's token](#stop-a-runner), and at Anthropic delete the API key or revoke the Claude token.
  After it the PC may answer slowly for some minutes. We saw that with any big delete on our test PC, and don't know the cause.
- **If you think that something got out of the sandbox,** do that at once, and put no new token or key into the old machine.

### What the runner checks


`--guest=hyperv` is for a virtual machine of its own on Hyper-V (Windows 11 Pro or Enterprise), with Ubuntu Server 24.04. WSL is
none: the runner refuses it with `--guest`, and warns without. Beside [the checks of every kind](#in-a-virtual-machine-on-a-mac), the runner refuses unless

- it started by UEFI with Secure Boot on;
- the integration services Key-Value Pair Exchange, VSS and Guest Service Interface are off, and their programs don't run;
- no program in it can open a Hyper-V socket (`AF_VSOCK`) to the Windows host;
- no program in it can open a socket of the families `AF_SMC`, `AF_RXRPC`, `AF_RDS` and `AF_PPPOX`. The guest's own firewall can't tell whose the packets
  of the first three are, and never sees those of the last. The setup's script blocks them, and some rare ones that a guest has no use for (AppleTalk, ATM, CAN, Bluetooth, NFC, QRTR); if the runner finds one, run the script again and then restart the guest;
- its own process has no filter of system calls (`RestrictAddressFamilies=`, `SystemCallFilter=` and the like in its unit), which could answer
  in the kernel's place and hide what other programs of the account can reach;
- its account has one user number only: no line in `/etc/subuid` and `/etc/subgid`, and no `newuidmap`;
- the guest's own firewall stops the account from reaching anything but Cuttle, `api.anthropic.com` and names. The runner tries that at its
  first take and then every 10 minutes, with connects to itself, to ports 22, 135 and 445 of the Windows host, and to each `--egress-probe ADDRESS:PORT` that you give.
  At the first take Cuttle and `api.anthropic.com` must answer too, or the runner exits with code 5 and its unit starts it again.
  Later it only logs when one of them stops answering or an address outside the guest has no route, and when that is over;
- that firewall also has the rules for what comes in, which the runner tries with the others. It refuses a guest with the rules of an older script: run the new one there.

`cuttle guest-setup` prints the script that makes such a machine ready, from the inside. In a fresh Ubuntu Server 24.04, as its one login:

```sh
./cuttle guest-setup | cat > ~/guest-setup.sh
less ~/guest-setup.sh
sudo sh ~/guest-setup.sh hyperv https://cuttle.example.com:8443 api-key 192.0.2.7 192.0.2.1
```

The two addresses are Cuttle's and that of the DNS server that the guest shall ask; both go into the guest's settings, so run the script again when one changes.
**From outside only the Windows PC comes in, by ssh on port 22.** The guest's default gateway must be that PC, as `hyperv/cuttle-hyperv.ps1` makes it, since
the script takes the gateway for the PC: where it is a router, the router may come in by ssh and the PC may not. Run the script again when the gateway changes;
until then only the machine's own window lets you in. ssh never lets in the runner's account, whatever keys it has. Nothing else in the guest answers another computer, a ping neither.
Add `own-ca` at the end for a certificate from a CA of your own. The script may end with exit code 3 and ask for a restart of the guest: then run the same line again after it.
It refuses a guest with snapd, PackageKit, udisks2 and some more, and names them. It writes the guest's firewall, and without its rules nothing that systemd starts runs as the runner's account, also after a restart. `cron` and `at` take no jobs from that account.

**Without `--guest=hyperv` nothing is checked and nothing is said**, since a cloud machine looks the same. And the runner can't see the
settings on Windows: the rules on the virtual switch, checkpoints, or who can copy the disk.

## If it doesn't work

| What the runner says | What to do |
|---|---|
| "from a CA that isn't trusted here" | Give `--server-ca` with the CA of the proxy. If you did, `root.crt` is not this proxy's. |
| "the certificate is not for ..." | Use the name or address that the proxy's certificate has. |
| "has expired or is not yet valid" | Look at the clock of the runner's machine first, then the host's. Caddy's own certificates live only 12 hours, so a clock that is behind fails right after each renewal. |
| "doesn't speak TLS 1.3" | The proxy is too old, or set to an older version. |
| "doesn't speak https on this port" | The port is wrong: it should be the proxy's. |
| "plain http is only for this machine" | Use https, for a tailnet address too. |
| "must be yours or root's, and no other user may write to it" | Run `chmod 644` on `root.crt`. |
| "holds something else than certificates" | You may have copied a key. Take the certificate only, and if it was the CA's key, make a new CA. |
| "the runners' address doesn't go by this name" | `--runner-origin` is not what the runner has as `--server`, or the proxy doesn't pass on the name. |
| "the runner API isn't on this address" | The proxy passes on to the front page's address, not to `--runner-addr`. |
| "unauthenticated", exit code 4 | The token was revoked, or is another Cuttle's. |
| `runner.auth "subscription" is not the token's "api-key"`, or the other way round | The token and the Claude option don't fit together. Make a token of the other kind (step 2), or use the other command of step 4. |
| exit code 5, or a line with `--guest` | A check of the virtual machine failed; the line says which, and what to change. In a Mac's virtual machine none starts yet. |
| "runner.kernel" or "unknown field" | Cuttle is older than this runner: upgrade Cuttle first. |
| exit code 3 | Cuttle runs another version of `naut`. Install that one here. |

## What to expect

- **An upgrade of Cuttle's `naut` stops every remote runner** at its next call, until someone installs that version there.
- **A runner with another version of `cuttle` works, with less:** its agent isn't told that it may run `cuttle check`
  before it hands in, since the rules of another version may not be the ones that Cuttle goes by, nor `cuttle links`, which makes the files
  that let a unit [read tags of another one](Tag-links.md) (any agent is told of that one only where links work), nor `cuttle remove`, which takes away a file
  that the agent made in the same round, or a whole unit: without it an agent can't do what a request to take a unit away asks. Cuttle's log says so once.
  What comes back is checked as always. The same goes for a `cuttle` built from changed files or outside a clone.
- **The `cuttle` program may not lie just anywhere,** since the agent's sandbox gets it for that command: not under `/run`, not under
  `~/.claude`, not in a folder named `.git` or below one, and not in `/opt/cuttle/libexec`. From there the runner doesn't start, and says that the program has to be moved.
- **A link that is down for more than 60 seconds ends the round.** Cuttle gives the request to a runner again, and the
  agent's work so far is lost. After three rounds cut like this the request fails. Shorter gaps cost nothing, and
  an upload that breaks is sent again.
- **What a proxy answers on its own counts.** If it refuses (a redirect, 401, 403, 404) when the runner asks for work, the
  runner exits; when it fetches a request's files, the round goes back unstarted; and a part of the agent's output
  that it refuses is missing on the card. If it refuses the finished files for 2 minutes, or once because of their size (413), the
  runner stops, and that work is lost.
- **On a very slow link behind something that takes in megabytes at once,** such as an ssh tunnel, the end of an upload can
  look like a dead link. The runner sends it again until Cuttle says that it has it.
- **The clocks may differ,** as far as the certificate allows: the runner keeps a round's deadline by Cuttle's clock, which it
  reads from the answers. A proxy that puts its own time in them must have the right time, or it can shorten a round.

## Stop a runner

```sh
cuttle runner-token list --state <serve's state directory>
cuttle runner-token revoke --state <serve's state directory> --name shop-pc
```

It works at once: the next call is refused, a round under way ends within seconds, and nothing more is taken from it. **Do it
as soon as a machine or a token file is lost.** If someone else may have used the token, look at the requests that this
runner worked on. When two programs use one token, serve's log says so, and that can also be a runner that was started again.

To renew a token, revoke it, make a new one, and start the runner with the new file.

## What was tested

Two virtual machines with Ubuntu 24.04.5, Cuttle behind Ubuntu's Caddy 2.6.2 on one, as in 1b, and `cuttle runner` on the other, with a
script in place of Claude: without `--server-ca` the runner was refused; and an upload of 42 MB over a slow link that was cut for
12 seconds was sent again and accepted, and its request got to its review. The `bind` line was tried afterwards, with the same Caddy but without
a runner. Not tested: `tailscale serve`, a plant's own CA, nginx, and `ufw` in use. A runner with Claude on another machine was tried only [in a virtual machine on Windows](#in-a-virtual-machine-on-windows).
