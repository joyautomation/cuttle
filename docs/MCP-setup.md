# Connect your agent to Cuttle

Your own agent (Claude Code, Claude Desktop, Codex) can read this Cuttle's requests
and units, file a request, answer its questions and comment. It does so as you,
and the card says "via agent" with your token's name. It can't approve, reject, stop or revert a
request, write a tag or acknowledge an alarm: that stays with a person.

Cuttle itself needs one setup step on Ubuntu 24.04: [Ubuntu-setup.md](Ubuntu-setup.md).

## Read this first

- **Your token is you.** Whoever holds it can read every request, tag, alarm and
  program here, and file in your name. Keep it out of chats, repositories and
  screenshots. It expires (90 days unless you say otherwise) and can be revoked.
- **What your agent reads goes to its model's provider:** plant values and program
  source too.
- **Text written by others can try to steer your agent.** Cuttle marks it as data and
  hides what looks like a key. It can't stop an agent from obeying it, from using its
  other tools on your machine, or from sending on what it read.
- **What your agent writes stays.** Requests, answers and comments go into the repository
  for good. Cuttle refuses an agent's text that holds a key of a shape it knows, also split
  over lines: Anthropic, AWS (the key's id), GitHub, Slack and OpenAI keys, Cuttle's own
  tokens, a bearer, a signed JWT and a private key. Any other key or password it doesn't
  catch. It also takes out characters that show nothing, and makes blank lines in a row one.
- **The question before a call is your client's courtesy, not a wall.** An agent with a
  shell can read the token file and call Cuttle without it. The walls are that a
  person approves every change on the card, and Cuttle's limits: 10 writing calls a
  minute, 10 open requests, 20 filed a day, and 3 rounds in a row before a person must answer.

## 1. Make the address reachable (once, by the admin)

`cuttle serve` gives agents an address only when it listens on this machine itself or on
a tailnet IP address. On any other network the token would travel unencrypted, so the address
answers 404 and serve's log says why.

Best is https, through Tailscale, on the Cuttle host. With serve on `127.0.0.1:8080`:

```sh
tailscale serve --bg 8080
tailscale serve status      # shows the https address
```

This needs https certificates turned on for your tailnet, in Tailscale's admin console.
It puts all of Cuttle's front page on the tailnet, not only the address for agents: whoever
can reach this host there gets the sign-in page.

Below, that address is `https://cuttle.example.ts.net`. If serve listens on a tailnet IP
address instead, use that, such as `http://100.101.102.103:8080`.

## 2. Make a token (on the Cuttle host)

One for each machine, named after it, since the name is what the card shows. Run it as the
user that runs `cuttle serve`: from another user, serve trusts no token at all.

```sh
cuttle pat add --state <serve's state directory> --name laptop --out laptop.pat
```

The agent acts as `admin`, the user that Cuttle has today, unless you name another with
`--owner`.

The token is only in that file and is printed nowhere. Copy the file with `scp`, not
through a chat, to where only you can read it. On your own machine (Mac or Linux):

```sh
mkdir -p ~/.config/cuttle
scp <user>@<cuttle host>:<path>/laptop.pat ~/.config/cuttle/pat
chmod 600 ~/.config/cuttle/pat
```

`scp` must log in as the user that made the file, since no other can read it. If serve runs
as a service account without a login, don't open the file to others. On the host, with a
login of your own that may use `sudo`, put `sudo -u <serve's user>` before `cuttle pat add`, and
then make a copy that only you can read:

```sh
(umask 077; sudo cat <path>/laptop.pat > ~/laptop.pat)
```

Copy that one with `scp`, as yourself. Then delete `laptop.pat` on the host, both if you
made two. `cuttle-mcp` refuses a file that others can read;
Claude Code with the setup of 3a doesn't look. On Windows, put it in your user folder, such
as `C:\Users\you\cuttle.pat`: there `cuttle-mcp` can't check who else may read it.

## 3a. Claude Code

On Mac and Linux. The command is one line:

```sh
claude mcp add-json --scope user cuttle '{"type":"http","url":"https://cuttle.example.ts.net/_cuttle/mcp","headersHelper":"printf \"{\\\"Authorization\\\":\\\"Bearer %s\\\"}\" \"$(cat ~/.config/cuttle/pat)\""}'
claude mcp list
```

`claude mcp list` should say that cuttle is connected. The token stays in its file: Claude
Code runs the `headersHelper` each time it connects. Use the `user` scope, not `project`, which writes a
file that is shared with the repository. On Windows, use `cuttle-mcp` (3b):
`claude mcp add --scope user cuttle -- <cuttle-mcp> --url <address> --token-file <file>`.

Claude Code asks you before each call that files, answers or comments, whatever its
mode. With nobody there to ask (`claude -p`), it refuses those calls.

## 3b. Claude Desktop

Claude Desktop's own connectors are for servers on the internet. For Cuttle it starts a small
program on your machine, `cuttle-mcp`, which passes messages on and holds no right of
its own. From the first release on it can be downloaded from the
[releases page](https://github.com/joyautomation/cuttle/releases) (check it against `SHA256SUMS` there).
Or build it with Go 1.25 or later in a clone of this repository,
on any machine, with the line for the one it will run on. Then put it in a folder of yours,
such as `~/bin`.

```sh
GOOS=linux GOARCH=amd64 go build -o cuttle-mcp ./cmd/cuttle-mcp         # Linux
GOOS=darwin GOARCH=arm64 go build -o cuttle-mcp ./cmd/cuttle-mcp        # Mac with Apple silicon
GOOS=darwin GOARCH=amd64 go build -o cuttle-mcp ./cmd/cuttle-mcp        # Mac with Intel
GOOS=windows GOARCH=amd64 go build -o cuttle-mcp.exe ./cmd/cuttle-mcp   # Windows
```

In Claude Desktop, open Settings, Developer, Edit Config, and add `cuttle` (full
paths, no `~`):

```json
{
  "mcpServers": {
    "cuttle": {
      "command": "/Users/you/bin/cuttle-mcp",
      "args": ["--url", "https://cuttle.example.ts.net", "--token-file", "/Users/you/.config/cuttle/pat"]
    }
  }
}
```

On Linux the paths start with `/home/you`. On Windows, write each `\` twice:
`"C:\\Users\\you\\cuttle-mcp.exe"` and `"C:\\Users\\you\\cuttle.pat"`. Then quit Claude
Desktop completely and start it again.

## 3c. Codex

Codex can start the same `cuttle-mcp` (3b says how to build it). In `~/.codex/config.toml`:

```toml
[mcp_servers.cuttle]
command = "/home/you/bin/cuttle-mcp"
args = ["--url", "https://cuttle.example.ts.net", "--token-file", "/home/you/.config/cuttle/pat"]
default_tools_approval_mode = "writes"
```

`writes` makes Codex ask before each tool that isn't marked read-only, so before each call that files,
answers or comments.

## 4. Try it

Ask your agent: "What is the state of the Cuttle system?" It should call `get_system` and
name the units. Serve's log then has a line with your name, the token's name and the tool.

## If it doesn't work

| What you see | Why |
|---|---|
| "Cuttle refused the token", or 401 | It expired, was revoked, or is another Cuttle's. Make a new one (step 2). If no token works, `cuttle pat` was run as another user than serve. |
| "no MCP server at this address", or 404 | The address is wrong, or serve listens where it gives agents none: see its log. |
| "others can read" the token file | Run `chmod 600` on it. |
| "plain http is only for this machine or a tailnet IP address" | Use https, or the tailnet IP address instead of a name. |
| `claude mcp list` says "Not checked (folder not trusted)" | Run `claude` once in that folder and say that you trust it, or list from a folder where you did. |
| "an option holds a token" | An option got the token itself, not the path of its file. It now stands in your config file: take it out, and revoke the token. If it is only a file's name with `cuttle_pat_` in it, rename the file. |
| "holds no personal access token", or "is not plain text" | The file holds something else, or was saved by an editor in another form. Copy the file that `cuttle pat add` wrote, don't paste the token. |
| "leads away from this machine" | `localhost` in `--url` goes to another machine here. Use `127.0.0.1`, or https. |
| "Cuttle can't be reached" | Nothing was sent. The rest of the message says why: the name, the certificate, http or https, or nothing listens there. |
| "look whether it did before you try again" | The call may have gone through. Look at the front page. Filing the same text again within 10 minutes is safe while the first is open: you get its id, with `already_filed`. |
| "shaped like a key or token" | Your agent's text held one, so none of it was taken. Let it say where the key is kept, not what it is. If there was no key, let it say it in other words. |
| "agents started the last 3 rounds" | Answer or comment on the card yourself. |

Claude Desktop keeps what `cuttle-mcp` reports in `mcp-server-cuttle.log`: on a Mac in
`~/Library/Logs/Claude`, on Windows in `%APPDATA%\Claude\logs`, on Linux in
`~/.config/Claude/logs`.

## Renew or stop

- **Renew:** revoke the old token, make a new one with the same name, and copy its file over the
  old one, as in step 2. Don't paste the token into an editor. `cuttle-mcp` reads it for each message, and Claude Code when it connects.
- **Stop:** `cuttle pat revoke --state <dir> --name laptop` on the host. It works at
  once. Then `claude mcp remove cuttle`, or take `cuttle` out of the config file.

## What was tested

Claude Code 2.1.348 on Linux, connecting in both ways above; `cuttle-mcp` against a real
`cuttle serve` on Linux. Not tested: `tailscale serve`, `scp` and `sudo` as written here, Claude Desktop, Codex, and `cuttle-mcp` on Mac and
Windows, where it is only known to build. Their settings here are from their documentation
(code.claude.com/docs/en/mcp, modelcontextprotocol.io, learn.chatgpt.com/docs/extend/mcp).
