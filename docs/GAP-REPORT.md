# The gap report

The gap report answers one question: **what in the design is not in place yet?** The answer is the work list.

Only `reef gap` is in this repository so far. This text also speaks of collectors, `reef apply`,
`reef import`, `reef-lab` and a page (`reef ui`), and of their packages; they are not here yet.
A section that is wholly about one of those says so at its top.

Cuttle is what Reef was called before. The key `plc.cuttle`, and the folder `cuttle/` of an
`argonaut: 1` design, still have that name.

A design is in one of two formats, and the format line in its `site.yaml` says which: `argonaut: 1` or
`reef: 1`. What this text says holds for both, unless it names one. Section 2a has what only
`reef: 1` has.

## 1. The contract

```
reef gap <design-dir> --captures <dir> --results <dir> [--at <time>] [--json]
```

- **A pure function.** Its inputs are files: the design folder, the captures folder, the
  results folder, and the time `--at`. The gap package opens no socket, reads no credential,
  environment variable or clock, and runs no subprocess. A test enforces this. The same inputs
  give byte-identical output, and golden tests rely on that. What the CLI adds is the id of a
  unit's committed tree, for which it asks `git` (section 3a).
- **The folders may be a stranger's.** `reef gap` writes nothing, runs no program that a folder
  names, follows no link below the three folders (the three themselves may be links), opens
  regular files only, and bounds what it reads and makes (section 2, "Limits"). No control
  character, and none that turns or hides text, is printed as it is: in the report, its JSON and its
  errors it is an escape (`\x1b`, `\u202e`) or, in some texts of a device, a space. A hard link can't be told from a file, so
  one is read. For links `git` is the exception: it reads what its own folder, the design's `.git`, points at,
  also outside the design, and only the id of a tree comes out.
- **`--at` is an input, not the clock.** When `--at` is left out, the CLI (not the gap package)
  uses the current time, and prints it in the output so the run can be repeated exactly. It does
  not default to the newest capture's time: if collectors stopped, "now" would freeze and nothing
  would ever go stale.
- **Observing is someone else's job.** Collectors (providers, and the virtual site's
  stand-ins until then) write captures. The gap report only reads them, so a capture taken on
  site can be checked anywhere, and a reviewer can rerun the exact report a person acted on.
- **Not in scope:** collecting, applying, approving, scheduling, deciding who closes a gap.
- **Where data lives.** Captures, results and reports of a real site live in that site's own
  repo or machine, never in the reef repo. Raw captures can hold config secrets and serials. The
  reef repo holds only synthetic fixtures.

## 2. Inputs

### Design folder

- **`site.yaml`**: the site manifest, loaded and checked by `internal/manifest`. It has exactly one of
  the format lines `argonaut: 1` and `reef: 1`; both, neither or another number is an error.
  Loading is strict: an unknown key is an error, and so is a key or an address of `reef: 1` in an
  `argonaut: 1` design, also an empty one. "Declared, never
  discovered": an entity exists because the design says so. `expect` is optional.
- **reef's additions** go only where a check needs them. In v0 that is BMC expectations
  (address, serial, firmware versions, BIOS baseline settings), switch intent (VLANs, port modes,
  rendered config blocks) and maximum capture ages per site. Every name a check compares on (a BIOS setting, a config block, a port) is a
  design-side name, because those names become part of gap IDs (§4).

  **The settled keys** (`internal/manifest/reef.go`; loaded strictly, checked at load, exit 2 on any error):

  ```yaml
  site:
    max-age: { redfish-inventory: 7d, running-config: 24h, naut-check: 24h, logix-diff: 24h, reef.instance: 24h, incus-inventory: 24h, kube-inventory: 24h, port-look: 7d, results: 7d }  # d/h/m/s; unknown kinds rejected
  devices:
    node1:                         # kind: server only
      bmc:
        addr: 10.99.99.11          # IP the collector reaches; required
        serial: SIM-N1-0001        # required
        firmware: { bios: "1.9a", bmc: "01.06.07" }   # component -> version; key = firmware component
        bios: { SecureBoot: Enabled }                  # attribute -> value; key = the attribute
        power-restore: AlwaysOn    # AlwaysOn | AlwaysOff | LastState; its own check, not a BIOS key; read from Systems-1.json PowerRestorePolicy (the Redfish ComputerSystem property), else a BIOS attribute of that name
        ntp: [10.99.10.1]          # compared as a set
        tls: { pin: "sha256:..." } # or { ca: trust/site-ca.pem }; no check reads it: reef apply's trust in the BMC
    sw1:                           # kind: switch only
      switch:
        os: fsos                   # required; picks running-config/<os>/v1
        mgmt: 10.99.10.2
        firmware: "2.2.0F"
        vlans: { 10: mgmt, 20: data }               # every VLAN a port names is declared here
        ports: { "GigaEthernet0/1": { mode: access, vlan: 20 }, "Port-aggregator1": { mode: trunk, vlans: [10, 20] } }
        config: switches/sw1.conf.tmpl              # hand-written template, inside the design folder, must exist
  ```

  Rules beyond the format's own: sibling names (firmware components, BIOS attributes, ports) and
  entity IDs must not escape to the same ID segment; a link end naming a port of a switch that
  declares ports must name one of them (a link marked `unverified` may leave the port out only on an end that is a switch declaring ports; a port it names must still be declared); `covers` in `tests.yaml` must name declared entity IDs
  (case-insensitive). The package accepts every block of the format (sources, Prometheus, process,
  screens, ...) so a `site.yaml` that has them loads, but requires none of them.
- **`tests.yaml`**: the machine-readable baseline. Each test has `id`, `title`, `covers` (the
  entity IDs it proves) and `mode` (`auto` or `manual`). `TEST-PLAN.md` stays as prose for
  people. The gap report reads only `tests.yaml`.
- **`unverified`** entries are listed in the report, never failed.
- The report's `design` field is a content hash of the design's files, so a report
  states exactly which design it judged. What is in it goes by the format.
- **The hash of an `argonaut: 1` design.** Out of it, and never opened, are git's own folder or file
  (`.git`, at any depth) and, only at the root of the folder, what is no part of a design: `.reef/`
  (Reef's own folder, with the results), `runner-labels.yaml`, `AGENTS.md` and every other `*.md`. The
  `.reef/` directly in `cuttle/`, where Reef's records lie in a copy of the system repo, is out too. Nothing else of `cuttle/` is, but for git's own `.git`. So
  a new result, record or log there doesn't change the hash, and a link there is nobody's business. Every other
  file is in it, whether the checks read it or not, and so is each file that the design names,
  wherever it lies and also when it is an `.md`. One that is in and cannot be read (a link, a
  pipe, a file past the limit) is a design error.
- **The hash of a `reef: 1` design** covers exactly `site.yaml`, `tests.yaml`, `approvers.yaml` and
  `system.yaml`, and every file in `site/` and `units/`, as far as they are there. Nothing else in the
  folder is opened. One of those four that is a folder, or `site` or `units` that is a file, is a design error, and so is
  what can't be read.
- The hash of an `argonaut: 1` design covered the files named above too until this version, so that the same design can have another
  hash now. What was signed for the old one, such as a plan, has to be made again.
- **Nothing of `site.yaml` and `tests.yaml` is left out in silence.** YAML allows some things that the decoder drops, or takes for
  another value, without an error. Each of these is an error here, in both formats:
  - an entry whose key is null (`~`, `null`, nothing), and an empty entry in a list;
  - a key that is there twice in two ways of writing: through an alias, or as `10` and `0xA` where the keys
    are numbers or the value is free-form;
  - a key that is no text, such as `10`, that a map has and what it merges (`<<`) has too, spelled the same, also
    when that is merged there in turn (not in `vlans`, whose keys are numbers);
  - a number with a fraction where a whole one belongs, also as a key;
  - a key that the format doesn't have, also in a screen's panel, in a panel's row, in a table's cell and in a fault;
  - a merge in `faults` or `companions`.

  The first three are errors in a free-form value such as `bindings` too, also where nothing would be dropped. Section 2a has
  what `reef: 1` refuses besides. An `argonaut: 1` design with one of these could load until this version.
- A YAML file of the design (`site.yaml`, `tests.yaml`, `system.yaml`) is one document. A
  second one (after a line `---`) is an error, since only the first would be read.

### Limits

Each is far above what a real site has. In the design, going past one is an error (exit 2); in a
capture or a run, the evidence is `unreadable`, but for a VLAN list (last row). How many files a
folder holds has no limit, nor has what `git` reads in the design's `.git`.

| What | At most |
|---|---|
| any file of the three folders | 32 MiB |
| a YAML file of the design | 4 MiB, and what its aliases repeat is counted |
| a switch's config template | 256 KiB |
| what a template makes | 4 MiB, and 16 KiB in one `print`, `printf`, `html` or the like |
| the time that `git` gets for all units together | 30 seconds; a unit without an answer by then has no design tree |
| what a template does | 1,000,000 steps, so templates and ranges within each other end |
| what the VLAN lists of one config expand to | 262,016 lines (4094 VLANs, 64 times); a list past it is not expanded and never counts as membership |

### Captures folder

```
captures/<kind>/<target>/<taken-at>/   # e.g. captures/redfish-inventory/v1/node3/2026-12-12T081000Z/
    capture.json   # {kind, version, collector, target, source, taken_at, outcome, error, files[]}
    ...            # the raw evidence, exactly as the device gave it
```

- **The path:** `<kind>` is the kind exactly as written, so a kind with `/` makes nested folders.
  `<taken-at>` is `YYYY-MM-DDTHHMMSSZ` (UTC, no colons, so it is a valid name on every
  filesystem).
- **`kind`** names the format, such as `redfish-inventory/v1` or `running-config/fsos/v1`.
  Checks bind to a kind, never to a collector. A stand-in collector on the virtual site and the
  real provider write the same kind, and `collector` only records which one did.
- **`target`** is the design entity ID (`node3`, `sw1`), never an address.
- **`source`** is the address the collector actually reached (a BMC or switch management
  address). Checks compare it with the design's address, so a capture taken from the wrong
  device is `differs` on `present`, never `ok`.
- **`error`** is for people reading the capture. Its free text never goes into a report, because
  it can carry URLs or credentials; the report gives the `outcome` only.
- **`outcome`** is `ok`, `unreachable`, `partial` or `error`. **Collectors always write a
  capture, including when they fail.** For each (kind, target) pair the report uses the newest
  capture taken at or before `--at`, whatever its outcome. It never falls back to an older `ok`
  capture, because a node that has stopped answering must not keep passing on last week's data.
- **`taken_at`** is RFC 3339 UTC to the second. `capture.json` is the authority; the folder
  name is a sortable copy. If they disagree, the capture is `unreadable`.
- **`port-look/lantronix-webstax/v1`** (`reef collect switch --ports`) holds
  what a switch says about its ports: `interface-status.txt`, `lldp-neighbors.txt` and three
  address table reads, `mac-address-table-1.txt` to `-3.txt`, 45 seconds apart. The `link` layer
  reads it (section 3c); a report without one has no `link` findings.
- Raw files are kept exactly as received, and parsing happens in the check, so a fixed parser
  can re-read old captures. Captures are never overwritten.
- **A collector writes under a temporary name and renames at the end.** The names that start with
  a dot are temporary: `reef gap` passes them over at every level of the captures and the results
  folder. So a collector makes `<target>/.<taken-at>.part/`, writes the files and `capture.json`,
  and then renames the folder to `<taken-at>`; whoever writes a run does the same with its folder.
- **Every other entry below a target counts as a capture.** The newest one counts whatever it
  holds: a time folder with no `capture.json` (a collector stopped half way), with one that cannot
  be read, or that is a link, is `unreadable`, and never makes room for an older capture. So is a
  target whose folder is a link, and a `capture.json` that lies in the target's folder itself. An
  entry whose name is not a time is taken as the newest, as nothing tells when it was made. A link
  in the place of a kind hides any number of targets, so it ends the report (exit 2). Other
  regular files (a note, a `.gitkeep`) are no evidence and are passed over.
- **A kind ends with its version** (`v1`), and that is how its folder is told from a target's.
  This version of `reef gap` reads only the kinds named in section 3, each in that one version. A
  capture of a declared target in **another version of such a kind** (`v2`, also `V1`, another
  spelling of the kind, or no version) is evidence like any other, but `unreadable`: when it is the newest, the
  checks that read the kind are open, whatever an older `v1` says; when a newer `v1` is there, that
  one counts (a capture of an instance is stricter: section 3a). For a target that the design does not declare, one is listed only for a switch or an
  instance.
- **A capture later than `--at` is left out as a whole**, whatever it holds. Without `--at` that is
  the present by this machine's clock, so the captures of a collector whose clock runs fast are
  not seen until that time has come, and the one before them counts. Keep the clocks in step.

### Results folder

```
results/<run-at>/results.json   # {run, site, results:[{id, status, at, by, detail, evidence[], definition}]}
```

- Only runs at or before `--at` count. For each test ID the newest result counts.
- `results` is required, and is a list. An empty list is a run that tested nothing; a file without
  the list, or with `null` there, is an unreadable run.
- **Bad evidence never lets older evidence win.** A test whose newest readable result is older
  than any unreadable run (at or before `--at`), or comes from an older run, is `unreadable`, since
  that run may hold a newer result for it. A run is unreadable when its folder is a link or a file,
  has a name that is not a time (it then counts as newer than all), or has no `results.json` that
  can be read. Names that start with a dot are temporary, as in the captures folder. A result entry
  with a bad time or status, or with an `at` later than `--at` in a run that counts, counts as the
  newest for its test, as `unreadable`. One whose time is bad, or that its run has twice, makes room only for a result of a later
  run that is itself dated after the bad one's run; one with a late `at` for none. The same test twice in one
  run is `unreadable`. The same holds for captures: an unreadable capture is still the newest of
  its (kind, target).
- A manual test is signed off by a result entry with `by` set to a person. That is a record in
  the results, not someone's word in a chat. For physical work, the system still checks
  the result itself, through the entity's own captures.
- **`definition`: which test it was (`reef: 1` only).** A result counts only if its `definition` is the hash of the test as
  `tests.yaml` defines it now. With another one, or none, it is no result, whether it was a pass or a fail: the finding is
  `unobserved` (`manual` for a manual test), freshness `none`, open, and says why. The newest result is picked first, so an older
  one that has the right hash doesn't stand in for it. In `argonaut: 1` the field is not read.

  The hash is over the values of the test and not over its YAML text, so comments, quotes and the order of keys don't count. It is
  `sha256:` and the lower-case hex SHA-256 of these strings, each written as its length in bytes (decimal), a colon,
  its bytes (UTF-8) and a comma: `reef.test/v1`, `id`, `title`, `mode`, how many `covers` there are (decimal), and then each of
  `covers` in the order written. All are as in the file, capitals too. For
  `{id: T-1, title: The pump starts, mode: auto, covers: [P101, P102]}` that is

  ```
  12:reef.test/v1,3:T-1,15:The pump starts,4:auto,1:2,4:P101,4:P102,
  sha256:694483eedf65685271f0700a2522c411a449dd99bf41a0522c2bcaa5a3bc7e16
  ```

## 2a. What only `reef: 1` has

### The folder

| At the root | What |
|---|---|
| `site.yaml` | the site manifest |
| `tests.yaml` | the tests. Without it there are no tests, which is an open finding (`baseline/plan/tests`) and no error |
| `approvers.yaml` | who may approve a change of the design. Not read by this report |
| `site/` | every file that `site.yaml` names, and nothing else |
| `system.yaml` | the instances, and which unit is assigned to which. Needed only when a `plc.cuttle` names one |
| `units/<unit>/` | one controller program each |

Each file that `site.yaml` names (`switch.config`, `profile`, `bmc.tls.ca`, `auth.ldap.ca`, `auth.local.accounts`,
`manifest` of a source, `symbols`, `mimic` and `scene`) is written as a clean path that begins with `site/`, and
has to be there. A file in `site/` that nothing names is an error. There is no `cuttle/` folder: where
this text says `cuttle/system.yaml` and `cuttle/units/`, a `reef: 1` design has `system.yaml` and `units/`.

### How it is written

`site.yaml` and `tests.yaml` say each thing in one plain way, so that a person, a checker and the decoder read the same. These are
errors: a tag (`!!str 10`, `!!binary`), a merge (`<<`), an alias or an empty text as a key, a key with no value
(leave it out, or write `{}` for an item with nothing to say), and, where the format wants a number, one in another way than with plain decimal digits
(`010`, `0xA`, `1e1`). A value may be an alias, but no tweak can move that one.

### Who says what

A place, device, link, network, instance, unit, piece of equipment or flow may have:

- **`status`**: `planned` (to be built) or `existing` (somebody says that it is there; the default). Nothing else:
  that something is confirmed comes from evidence, and is never written.
- **`unverified: "why"`**: the whole item is assumed. The why can't be empty.
- **`about: {<path>: {from, ref, by, assumed, others}}`**: where a value comes from. The path goes from the item down,
  keys with a dot between them and `[n]` for a place in a list, counted from 0 (`addr.control`, `hwaddr[0].mac`). It
  has to lead to one value, or a list of plain values, and to one only. `.` is the whole item.
  - `from` is `talk`, `document`, `import`, `network`, `standard` or `agent`. `ref` is the request's id for `talk`,
    the capture's id for `network`, for `document` the file's name, its SHA-256 (64 lower-case hex digits) and the
    page or cell, and for `standard` the word `project`, `customer` or `joy` (Joy Automation's own) and then the
    rule. These four need it. Of a `document`'s, only the SHA-256 is looked for.
  - `assumed: "why"` marks a value as assumed. `from: agent` needs it. `.` can't have it, nor `others`; an item
    with `.` from the agent is `unverified`.
  - `others: [{value, from, ref}]` are sources that say another value. The agent is none.

The file can't prove what a person said. This report checks the form of these words, and no status
or freshness goes by them, but for `unverified`.

### Sections

```yaml
reef: 1
site: { id: example-water, name: "Small water system" }
places:
  well-1-site: { kind: site, name: "Well 1" }
  booster-site: { kind: site, name: "Tank and booster station" }
networks:
  control: { cidr: 10.20.0.0/24, gateway: "@control+1" }
devices:
  box1: { kind: host, in: booster-site, addr: { control: "@control+10" } }
instances:
  box-1: { on: box1 }
units:
  well-1: { title: "Well 1", role: control, in: well-1-site, on: box-1, redundancy: none, may-stop-for: 30m }
  booster-1: { role: control, in: booster-site, on: box-1, redundancy: none }
equipment:
  P101: { type: Pump, class: CentrifugalPump, in: well-1-site, unit: well-1, label: "Well 1 pump" }
  TK301: { type: Tank, in: booster-site, unit: booster-1 }
flows:
  - { from: P101, to: TK301, medium: water }
tweaks:
  - { id: well-1-stop, label: "Well 1 may stop for", group: Site, set: units.well-1.may-stop-for, value: duration,
      min: 1m, max: 24h, step: 1m, affects: "whether Well 1 needs a standby", by: agent }
```

| Section | Keys (**required**) | Ids |
|---|---|---|
| `networks` | **`cidr`** with nothing set past its length, `gateway` inside it, `vlan` that is in `vlans` when that exists | letters, digits, `-`, `_` |
| `instances` | `on`: a device | as in `system.yaml`: lower-case letters, digits, `-` |
| `units` | **`role`** (`control`, `scada`), **`in`** (a place), **`redundancy`** (`none`, `standby`), `title`, `on` (one of `instances`), `may-stop-for` (`30m`) | the folder in `units/`: lower-case letters, digits, `-` |
| `equipment` | **`type`**, **`in`** (a place), `class`, `unit` (one of `units`), `label` | as in the unit's `plant.yaml`: letters, digits, `_`, a letter first |
| `flows` | **`from`** and **`to`** (two different pieces of equipment; each from-to pair once, and the way back is another flow), `medium` | none |

- An id of a network, instance, unit or piece of equipment has at most 63 characters. Each id is there once in all sections
  together (devices, rings, clusters, guests, services and these), where capitals make no difference. Places have their own.
- **What is still missing is no error**: a unit on no instance, an instance on no machine or not in
  `system.yaml`, a unit without a folder, `standby`, sources that disagree. This version doesn't list those either.
- **Addresses.** `"@control+11"` is address 11 of the network `control`, counted from its first address; plain digits, no zero in
  front. It may stand wherever an address may, for IPv4 and IPv6. Loading the design puts the address in its
  place, so the report shows that one; the file is never written. For all addresses, plain ones too:
  - under `addr`, and for `bmc.addr`, `switch.mgmt`, `plc.addr`, a `vip` and a `gateway`, it is an IP address;
  - one under `addr.<network>` lies in that network;
  - none is the first or last address of an IPv4 network of the design (one of two addresses or fewer has neither);
  - two items can't have the same, nor one item twice under `addr`. A `gateway`, an `ntp` server and a service's `addr` only point at an
    address, and may be that of an item.

### Tweaks

A tweak is a value of the design that a person may move. This version checks the list and moves nothing.

- **`id`** (once in the list), **`label`**, **`group`** and **`affects`** are words for the person. **`by`** is `agent` or
  `person`; at most 6 of one group are the agent's.
- **`set`** is the path of the value from the top of `site.yaml`, written as in `about`. It is there, is one value, and is no
  other tweak's. It can't be in `tweaks`, or be the format line, `status`, `unverified`, `evidence`, `note` or in `about`, nor
  have a YAML anchor or come from an alias, since moving it would move more.
- **`value`** is its type: `number`, `duration`, `choice` (one of `choices`, two or more), `text` or `network`. What is there now
  is of that type. `min`, `max` and `step` are for a number or a duration, and what is there now lies between
  them; `unit` is for a number.

### What the report says of them

**No check of this version proves a network, an instance, a unit of `units`, a piece of equipment or a flow.** So that
none passes in silence, each has one finding of the layer `site`, with freshness `none`. It is `unobserved` and open, and its words
say so; one marked `unverified` has that status, and is listed and not open, like every `unverified` entry (section 5).

| ID | For |
|---|---|
| `site/<id>/network`, `/instance`, `/unit`, `/equipment` | the item of that name |
| `site/<from>/flow/<to>` | the flow |

So a `reef: 1` site that declares any of these, other than as `unverified`, can't exit 0 yet. A test result that covers
an item doesn't change its finding. The checks of sections 3 to 3c go on as they are. A capture of a declared instance or unit
(`reef.instance/v1`, `naut-check/v1`, `logix-diff/v1`) is not `unexpected`. Where no check reads it, nothing is said about it: that of a unit that no `plc.cuttle` names, and a
`logix-diff/v1` of one whose PLC has no `logix`.

## 3. Checks

A check is a pure function: (design entity, newest capture of its kind) → findings. Checks are
grouped by layer.

| Layer | v0 checks | Capture kind |
|---|---|---|
| `bmc` | node present at its declared BMC; serial; firmware per component; each BIOS setting in the baseline; power-restore policy; NTP | `redfish-inventory/v1` |
| `switch` | switch present; firmware; each rendered config block present in the running config, compared as a set of lines; running blocks the design lacks | `running-config/<os>/v1` |
| `incus` | the capture is of the declared project; each declared member is in the cluster and online; each declared guest is present, in its `expect` state and of the type its kind says (`vm` or `container`), and, only where the design declares them, has the `incus.autostart` and `incus.memory` it says; no other member or instance; a standalone host (no cluster) has the same checks without members and spread; guests a spread rule keeps apart sit on different members | `incus-inventory/v1` |
| `link` | one finding per link with an end on a `lantronix-webstax` switch: does the switch confirm where that cable goes (section 3c); a live port with no link in the design | `port-look/lantronix-webstax/v1` (with `running-config/lantronix-webstax/v1` and `incus-inventory/v1` for addresses) |
| `kube` | the capture is of the declared API address; each declared node is present and Ready; no other node; the server version, if the design names one | `kube-inventory/v1` |
| `plc` | the unit passes `naut check` (one finding per error diagnostic); the instance applied the unit at the design's tree; with `plc.logix`, the round trip passes `naut logix diff` | `naut-check/v1`, `logix-diff/v1`, `reef.instance/v1` |
| `baseline` | each test in `tests.yaml` has a result; its newest result passes; the result is fresh; no result exists for an ID the plan lacks | results |
| `site` | nothing is compared: one finding for each network, instance, unit, piece of equipment and flow of a `reef: 1` design (section 2a) | none |

**Switch details (v0).** The desired side is the design's `switch.config` template rendered with
the switch's intent (`internal/swconf`, the same renderer the lab uses). Both sides are parsed
into blocks: a top-level line is the block name, the lines under it are a set; `!` comments
and `end` are dropped, and the value after a secret word (`password`, `secret`, `community`,
`key`, ...) is replaced by `<redacted>` on both sides, so a changed secret is never reported.
A token counts as a secret word when it contains `password`, `secret`, `community`, `key`, `psk`
or `token`, or ends in `-hash`; `k=v` tokens are redacted in place; `snmp-server host` and the
`auth`/`priv` parts of `snmp-server user` are redacted whole; `key chain NAME` keeps its name.
A running block the design lacks is `differs` with `expected` absent (empty), unless the switch
has `scope: declared` (below). The block's ID key is its header line,
escaped (`interface GigaEthernet0/3` is `interface_20gigaethernet0_2f3`). `present` compares the
capture's `source` with `switch.mgmt`; `firmware` reads `version.txt`. A top-level `Building configuration...` line (WebStaX prints it before the config) is not a block. For `os: lantronix-webstax`, `show version` lists a bootloader and two images, each with a `Version`: `firmware` is the active image's (`(Active)` on its `Image` line), not the first `Version` word. A template that does not
render is a design error (exit 2).

**VLAN list lines (`os: lantronix-webstax` only).** WebStaX writes VLANs as one list or range
line, `vlan 1,20,30` or `vlan 1-3,10`. On both sides (rendered template and running config)
such a line is expanded into one `vlan N` block per id, merged with any `vlan N` block of its own
whatever the order, so a list in the template matches the same list or separate blocks on the
switch. Lines indented under a list line apply to every VLAN in it. A VLAN known only through a
list with no lines under it has no name: if the design declares a name for it the finding is
`differs`, its `observed` naming the list line as the reason, never `ok`; if the design declares
no name it is `ok`. Ids are plain ASCII digits with no sign and no leading zero (`+5`, `007` are
refused), 1-4094, ranges ascending. A list that does not parse never counts as membership: on
the running side it stays one literal block (`differs`/`unexpected`); in the rendered template it
is a design error (exit 2) naming the switch and the line. Members the design lacks are reported
per VLAN as any undeclared block (`differs`, or `unexpected` under `scope: declared`). Other OSes
are unchanged: the line is one literal block.

**Switch scope.** `switch.scope` is `full` (the default) or `declared`. A real switch config
carries dozens of blocks the design never declares; under `scope: declared` a running block the
rendered template does not produce is `unexpected` (listed, not open, no exit effect), so
nothing hides but nothing opens. Everything else is the same in both scopes: a declared block
the running config lacks is `missing`, a declared block that differs is `differs`, and an absent,
unreachable, unreadable or stale capture gives the same findings as under `full` (scope never
turns missing or stale evidence into a pass).

## 3a. PLC layer (through `naut`)

The contract is nautilus' machine output (`naut check --json`, `naut logix diff --json`, schema 1).
reef reads only its contract fields (`schema`, `diagnostics[].file/line/severity/id`, `ok`,
`complete`, `items[].kind/name/verdict`) and the exit code, never `message`, `details`, `fix` or
`cause`, and ignores fields it does not know.

- **Design.** `devices.<id>.plc: {addr, cuttle: {instance, unit}, logix}`. Names match
  `^[a-z0-9][a-z0-9-]*$`, at most 63 characters. The design check refuses an instance that is
  not in `cuttle/system.yaml` `instances[].name`, a unit that is not in `assign[].unit` or has no
  folder `cuttle/units/<unit>/`, two PLCs on one unit, and `logix` without `cuttle`. reef reads
  only those two lists of `system.yaml`, never writes the folder (an exact copy of cuttle's
  system repo), and the PLC's project, tags and tests come only from
  the unit folder. `plc.project` and `plc.tags` no longer exist (a design that has them is
  refused). A PLC with no `cuttle` is held to nothing here.
- **Captures, keyed by unit.** `naut-check/v1` (`check.json`) and `logix-diff/v1` (`diff.json`),
  each beside `exit-code.txt`, target = the **unit**; `reef.instance/v1` (`instance.json`),
  target = the **instance**. The naut JSON is naut's stdout byte for byte; `instance.json` is
  what `reef status --json` printed (schema `reef.instance/v1`: `{instance, units: [{unit, commit, tree,
  applied_at, apply_result, health}], requests: [{id, state, refs, merge_commit}]}`; `requests[]` also
  feeds the findings' `request` field (section 4); the
  parsing is in `internal/gap/cuttle.go` only). Exit 1 (check) and 1 or 3 (diff) are answers, so
  the capture outcome stays `ok`; a run that did not happen or exited 2 is outcome `error`. For
  the naut kinds `source` must be the design's `plc.addr`.
- **Only `reef.instance/v1` is read.** The kind and its schema had the name `cuttle-instance/v1` and
  `cuttle.instance/v1` before; no version reads those any more. An `instance.json` that names any
  schema but `reef.instance/v1`, or none, is `unreadable`. So is the `applied` finding of every unit
  on an instance that has a capture (not later than `--at`) under the old name in any version
  (`cuttle-instance`, `cuttle.instance`), or under the present one in any other version, in
  other capitals or with `-` for the dot (`reef.instance/v2`, `reef.instance/V1`, `reef-instance/v1`, no version), whatever its other
  captures say, older or newer. Take such a capture out of the folder, and collect again. None is
  ever `ok`.
- **What an instance says after a restart.** `apply_result` is `none` until the first apply after the
  instance started, and `applied_at` is then `null`. Only `ok` counts, so such a unit is `differs`.
- **Applied tree (`plc/<id>/applied`).** The instance's capture lists the unit, `apply_result`
  and `health` are both `ok` (anything else is `differs`), and the unit's `tree` equals the tree
  id of the design's `cuttle/units/<unit>`. Trees, not commits. The design's tree id is a gap
  input the CLI supplies (`gap.WithUnitTrees`): the id of the committed tree, and only when the
  files that lie in the unit's folder are that tree, byte for byte and mode for mode. The CLI
  works out the files' id itself and asks `git` for nothing but the committed one (`git rev-parse
  HEAD:./cuttle/units/<unit>` in the design folder), with none of the user's git settings and with
  hooks, monitors, filters and fetching off. There is no design tree, and the finding is
  `unobserved` (never a pass), when
  - the unit has a changed, new or missing file, or one with another mode;
  - a file is there that git does not track, **also one that `.gitignore` names**: take build
    output out of the unit's folder, or commit it;
  - git converts the files, so that they differ from the commit: `core.autocrlf`, or an `eol`,
    `ident` or filter (LFS) attribute;
  - the unit holds a link, a pipe or a repository of its own (a submodule);
  - git cannot answer: there is no repository or no commit, the folder belongs to another user of
    the machine, or the repository names its objects by SHA-256.

  Unit not listed: `missing`. Tree differs, or empty (the unit is stopped): `differs`.
- **Stand-in captures.** A capture whose envelope has `"stand_in": true` (absent means real) counts
  only on the virtual lab site, **in every layer** (BMC, switch, cable, Incus, Kubernetes and PLC). On any
  other site each finding that reads it is `unobserved` and open, whatever the capture shows, a
  failure too (`unreachable` or `unreadable` when that is what the capture is). The virtual lab site is told by `manifest.IsLabSite`, the marks of the `reef apply`
  guards: every BMC address inside 10.99.0.0/16 with a lab serial, every switch mgmt address inside it
  with the lab's host key for that switch, every PLC address inside it, and at least one BMC or
  switch, so a PLC-only design is never the lab.
- **A unit listed twice** in `instance.json` is `differs`: ambiguous evidence is never a pass.
- **Design (kinds).** `naut check` always, when `plc.cuttle` is set. `plc.logix: true`: also held
  to `naut logix diff` (no capture is `unobserved`). A capture of a unit or instance the design
  does not hold to that kind is `unexpected`, never a pass (in `reef: 1` not for what its own sections declare: section 2a): its ID is `plc/<target>/check`,
  `/logix` or `/instance` (a stray instance capture; `/cuttle-instance` and the like for a kind this version
  cannot read), so it cannot collide with a declared one. Max ages: `naut-check`, `logix-diff`
  and `reef.instance`, 24h each.
- **IDs.** `plc/<unit>/check`, `plc/<unit>/applied` and `plc/<unit>/logix` (entity = the unit, as
  written in the design; `tests` still link through the PLC device) are project-level and always present, so a fixed
  gap stays visible as `ok`. Per-item findings add a key built from naut's own names (the second
  exception to "design-side names only", with `unexpected`): `check/<file>:<line>:<rule id>`
  per error diagnostic (repeats merged), `logix/<kind>:<name>` per non-passing item. Keys are
  escaped and folded by `gap.BuildID`; names that collide once escaped are merged (worst status).
- **check.** Exit 0 and no error diagnostic: `ok`. An error diagnostic: project-level `differs`
  and one `differs` per diagnostic. Warnings and infos never open anything; the project-level
  `observed` counts them ("0 errors, 2 warnings").
- **logix diff.** Exit 0 with `ok`, `complete` and every item SAME or EQUIVALENT-TEXT: `ok`.
  CHANGED: `differs`. REFUSED, NOT-CARRIED, or `complete: false` (exit 3): `unobserved`, open,
  at project level and per item, because the comparison did not judge everything. Items that
  pass get no finding of their own.
- **Unreadable.** A schema other than 1, an unknown severity or verdict, an exit code outside the
  contract (check 0/1, diff 0/1/3), `ok` not equal to "exit 0", or items that contradict the exit
  code or `complete` (errors with exit 0; exit 1 with no error; exit 0 with an item that is
  not SAME; exit 3 with `complete: true`).
- Stale, missing, `unreachable` and `unverified` follow section 5 like every other layer.

## 3b. Incus and Kubernetes layers

reef reads what is declared and configured (members, instances and their state, location and
type, nodes and their conditions, the server version), never metrics: live telemetry is
nautilus'. Both layers are observe and compare only for now: there is no
plan or apply for them.

**Capture kinds** (raw files exactly as the tool printed them; `capture.json` only indexes them).
The target is the cluster's design ID.

| Kind | Raw files | Source |
|---|---|---|
| `incus-inventory/v1` | `cluster.json` (`incus cluster list`), `instances.json` (`incus list`), `profiles.json` (`incus profile list`), each `--format json` of the cluster's project. A standalone host's capture is `instances.json` only: it is not asked for `cluster list`, which a host that is not clustered answers with an error | the Incus project |
| `kube-inventory/v1` | `nodes.json`, `namespaces.json`, `deployments.json` (`kubectl get ... -o json`, deployments over all namespaces), `version.json` (`kubectl get --raw /version`) | the API server's `host:port` from the kubeconfig |

A later nautilus IncusCluster/KubeCluster UDT can be fed from these files. `namespaces.json`,
`deployments.json` and `profiles.json` are collected but **no check reads them yet**. Instance
config in `instances.json` can hold secrets, which is why raw captures of a real site live in
that site's own repo (section 1).

**Design keys** (`internal/manifest/reef.go`; a cluster without its block is declared only and
is not checked):

```yaml
site: { max-age: { incus-inventory: 24h, kube-inventory: 24h } }   # defaults 24h
clusters:
  hv:
    kind: incus-cluster
    members: [node1, node2, node3]     # Incus member names are these IDs
    incus: { project: reef-lab }       # required; the capture's source must be it
    guest-placement: { ..., guest-label: vm }
  k8s:
    kind: kubernetes
    nodes: { control: [kc1], worker: [kw1] }   # Kubernetes node names are these IDs
    api: { vip: 10.99.40.10, port: 6443 }      # required; port defaults to 6443; the capture's source must be it
    kube: { context: reef-lab-k8s, version: "v1.31" }   # both optional
guests:
  historian: { kind: vm, in: hv, match: { vm: historian }, expect: running }   # the instance name is the match value for guest-label
expectations:
  - { members: [historian, gateway], spread: hosts }
```

A **standalone Incus host** (a host that is not in a cluster) is a device with an `incus` block.
Its guests say `in: <device>` and name the instance with `match.instance`. The capture's target
is the device ID, so a device and a checked incus cluster never share an ID.

```yaml
devices:
  host1: { kind: server, incus: { project: default } }
guests:
  web:    { kind: container, in: host1, match: { instance: web },    expect: running }
  logger: { kind: vm,        in: host1, match: { instance: logger } }   # no expect: held to running
```

reef holds per guest its name, kind, host and that it is running, and, only where the guest has
an `incus` block, its autostart and memory limit (below). A guest of a standalone
host is held to `running` unless it says `stopped` or `any`. `prefer` is refused (there is no
member). A guest of a cluster or a host has kind `vm` (type `virtual-machine`) or `container`
(type `container`).

**Guest settings.** A guest of a checked incus cluster or a standalone host may carry
`incus: { autostart: "true" | "false" | unset, memory: <size> | unset }`. Both keys are optional
and independent; a key left out is not checked, so a design without the block gives the same
findings as before. `unset` says the setting must **not** be set on the instance (neither on the
instance nor in a profile it uses): that is different from `"false"` and from leaving the key
out. An unquoted YAML `true` or `false` is read as the word. `memory` takes what Incus's
`limits.memory` takes: an integer with an Incus byte suffix (`kB`, `MB`, `GB`, ... `KiB`, `MiB`,
`GiB`, ..., or none) or a whole percentage such as `50%`. Anything else, any other autostart
value, an unknown key, and an `incus` block on a guest that is not in a checked incus cluster or
on a standalone host are design errors. Nothing else of an instance's config is checked (not
`limits.cpu`, priority, devices or the profiles themselves).

**Host scope.** `incus.scope` of a standalone host is `full` (the default) or `declared`; any
other value is a design error, and a cluster's `incus` block has no such key. An instance the
design lacks is `differs` (open) under `full`. Under `scope: declared` it is `unexpected`
(listed, not open, no exit effect, never filed as a request), for a host that runs instances the
design does not declare. Everything else is the same in both scopes: a declared guest keeps
`missing` and `differs` (including `on <other host>`), finding IDs are unchanged, and an absent,
unreachable, unreadable or stale capture gives the same findings (scope never turns missing or
stale evidence into a pass).
Under `scope: declared`, an instance declared on another host is `unexpected` on this host,
while the guest's own finding on its declared host still `differs` and stays open.

A guest of a checked incus cluster has `expect` of `running`, `stopped` or `any` (or none, which
is `any`); instance names are unique. `kube.version` is held as a prefix: `v1.31` matches
`v1.31.4` and `v1.31.4+k3s1`, never `v1.310.1`.

**Findings** (layer `incus` or `kube`, entity the cluster ID). IDs use design-side names;
an instance, member or node the design does not declare gets its observed name, escaped.

| ID | Judged | ok when |
|---|---|---|
| `incus/<c>/present` | source against `incus.project` | equal (a capture of another project is `differs`) |
| `incus/<c>/member/<name>` | the member's `status` | `online` (offline, evacuated, ... `differs`; not listed `missing`) |
| `incus/<c>/state/<guest>` | the instance `status` against `expect` | equal, lower-cased (`frozen` or `error` against `running` is `differs`; no instance `missing`; no status `unreadable`) |
| `incus/<c>/type/<guest>` | the instance `type` | the kind's type: `virtual-machine` for `vm`, `container` for `container` (another type is `differs`) |
| `incus/<c>/autostart/<guest>` (only where `incus.autostart` is declared) | `boot.autostart` in the instance's `expanded_config` (profiles included) | the same Incus boolean (`true`, `false`, `1`, `0`, `yes`, `no`, `on`, `off`, any case); `unset` holds when the key is absent. Observed is the value as written, or `unset` (the key is absent from a readable `expanded_config`, `{}` included). Another value is `differs`; no instance `missing` (or `differs`, `on <host>`, as `type`); `expanded_config` missing, `null` or not an object, or a value that is not an Incus boolean, is `unreadable`, never `unset` |
| `incus/<c>/memory/<guest>` (only where `incus.memory` is declared) | `limits.memory` in the instance's `expanded_config` | the same byte count (`1536MiB` equals `1610612736`) or the same percentage (a percentage never equals a byte count); `unset` as for autostart. Values show as written. A value that is not an Incus size is `unreadable`, not `differs` |
| `incus/<c>/spread/<g1>+<g2>` (sorted guest IDs, escaped) | each guest's `location` | every guest on a different member |
| `incus/<c>/member/<name>`, `incus/<c>/instance/<name>` for extras | | never: a member or instance the design lacks is `differs`, `expected` empty (section 5) |
| `kube/<c>/present` | source against `api` | equal host:port |
| `kube/<c>/node/<name>` | the `Ready` condition | `True` (`False` is `NotReady`, `Unknown`, or no Ready condition: `differs`; no node `missing`; two Ready conditions or any other value `unreadable`) |
| `kube/<c>/node/<name>` for extras | | never: `differs` |
| `kube/<c>/version` | `gitVersion` | equals `kube.version` or starts with it and `.` or `+` |

**Standalone host findings** (layer `incus`, entity the device ID, `<h>` in the ID): `incus/<h>/present`
(source against `incus.project`), `incus/<h>/state/<guest>`, `incus/<h>/type/<guest>` and, where declared,
`incus/<h>/autostart/<guest>` and `incus/<h>/memory/<guest>` as
above (design path `guests.<id>.incus.autostart` or `.memory`; closer `agent`, as for `state`), and `incus/<h>/instance/<name>` for an instance the design lacks (`differs`). There are no
`member` or `spread` findings. A guest its own host does not list is `missing`, unless another
declared host's fresh, readable capture lists it: then it is `differs`, observed `on <host>`
(the wrong host), and that host also gets the `instance` extra. A stale, partial, unreadable or
stand-in-off-the-lab capture of the other host proves nothing, so the guest stays `missing`.
**Placement is which host's capture lists the instance**: a host that is not clustered reports
no `location`, so nothing else says where an instance runs. Nothing proves a capture came from
the host it is filed under except the operator's choice of remote (see below): reef checks the
project, not the machine.

**Reading a standalone host** (not here yet). `reef-lab collect incus-inventory <device> --real [--remote R]`
runs only `incus --project P list R: --format json` (`R` defaults to `local`; a name with a
colon, slash or leading dash is refused). `R` is a remote the operator already set up with
`incus remote add`: reef adds no remote and no trust. `--remote` takes one host; two targets
would be one machine under two names. `--real` still reads only the lab's project (`reef-lab`).

A **spread** expectation is read only when every member is a guest of one checked incus
cluster; the key is built from the guest IDs, never the list position, and the same set twice
is one finding. A guest that is absent, or has no `location` (empty, `none`, or missing: a host
that is not clustered), cannot be placed, so the spread is `unobserved`, never `ok`. A stopped
guest still has a location and counts.

`observed` holds only names, states, locations, types and versions, never instance config.
A guest's own `unverified` mark makes its `state` and `type` findings `unverified`. Findings
of these layers belong to the cluster, so their `tests` are the tests that cover the cluster,
not the ones that cover a guest. A member listed twice in `members` is one member.
Missing, stale, `unreachable`/`partial`/`error`, and unreadable evidence follow section 5; a
host that is not clustered answers `incus cluster list` with an error, so its capture is
`partial` and every finding is `unreachable`. A raw file that does not parse, or lists a name
twice, is `unreadable` for the findings that read it. An instance name that escapes like a
declared one gets a `~` marker, so two findings never share an ID.

**Stand-ins** (`reef-lab` and `internal/collect` are not here yet). The virtual site has no
clustered Incus and no Kubernetes. `reef-lab collect
incus-inventory hv` and `kube-inventory k8s` render the design's state plus the lab's injected
faults in the same raw shapes, with `"stand_in": true` and collector `lab-stand-in`. Such a
capture counts only on the virtual lab site, as in every layer (section 3a). The real readers (`internal/collect`, `reef-lab
collect ... --real`) write `reef-incus` or `reef-kubectl` captures without the mark.

**Not yet checked:** CPU limits, storage pools and ARC of a host or guest, profiles, namespaces, workload specs, instance config or devices,
storage, networks, per-member resources, a spread on anything but guests of one cluster,
`prefer` (a soft preference, not a rule), certificates, node taints and versions per node.

## 3c. Cable checks (the `link` layer)

A cable is `ok` when a switch confirms where it goes (and its line on the page, not here yet, turns
green). The check reads a
`port-look/lantronix-webstax/v1` capture (section 2); no other switch make has one yet.

**Design.** A device lists its hardware addresses, each with where it was read:

```yaml
devices:
  host1:
    hwaddr:
      - { mac: "02:00:5e:10:00:03", source: "label on the unit, 2026-01-02" }
      - { mac: "02:00:5e:10:00:08", port: enp2s0, source: "ip link on the host" }
links:
  - { a: sw1/GigabitEthernet 1/3, b: host1/enp2s0, kind: wire }
```

`mac` takes colons or dashes in any case. `source` is required and not blank. `port` is optional and
names the device's own port; when a link end names a port (`host1/enp2s0`, which needs no other
field), only addresses with that port, or with none, count for that end. A malformed, multicast,
broadcast or all-zero address is a design error, and so is one address on two devices. **The address
must come from another source than the switch port it is meant to prove**: copying it from the port
proves nothing. `site.max-age.port-look` (default 7d) is how old a port look may be.

**Which links get a finding.** A link with at least one end on a device whose `switch.os` is
`lantronix-webstax` gets exactly one finding; every other link gets none. `unverified` on the link
wins: status `unverified`, never open, and `observed` still says what was seen.

**ID.** `link/<switch>/<port>/cable/<far device>`, built with `gap.BuildID` from design names only, the
same whether or not the link has an `id`. With a webstax switch at both ends, the end with a port
comes first, then the smaller name, whichever way round the link is written. A link with no port uses `id:<link id>` for the switch and port, or `noport:<switch>` when it has
no id either (it loads; its finding says the link names no port). Two links that end up with one ID
are a design error: give one a port or an id (spacing and case of a port name do not tell ports
apart). The entity is the link's switch port, never a device, so a link finding cannot change a device's
colour or "checked" state; it shows at the site level. The closer is `person`: reef never files these
to cuttle.

**What counts**, judged on the link's own switch only (a read of the three address tables is one
set of sightings; the same address under two VLANs on one port is one sighting):

| Status | When | observed |
|---|---|---|
| `differs` | the port's link is down, and the link does not say `expect: down` | `no link on this port` |
| `differs` | `expect: down` and the port is up | `link is up on a port the design expects down` |
| `differs` | LLDP on the port names another device of the design | `<device> is here instead` |
| `differs` | an address of the far device is on another port of this switch and on none of the declared one (e) | `seen on <port> instead` (not when LLDP proves the declared port, on a `ring` link, or when the address has no `port` and the other port is also linked to this device: those are below) |
| `ok` | `expect: down` and the port is down | `link is down, as the design expects` |
| `ok` | LLDP on the port names the far device: its Port ID is one of the device's `addr` values, or its Chassis ID or Port ID is one of its hardware addresses | `neighbour confirms it` (and `also seen on <port>` if its address is elsewhere too) |
| `ok` | an address of the far device is on the declared port in at least one of the three reads | `seen on this port` |
| `unobserved` | everything else on a good capture | `not seen in this read: ...` |

An LLDP match never uses the system name or description. An entry that matches nothing in the
design is not a contradiction; it is named in `observed`. A far device's addresses are its
`hwaddr`; its own address from line 1 of `version.txt` of its `running-config/lantronix-webstax/v1`
capture, when it is a webstax switch; and the guests of a far Incus host (the host's
`incus-inventory/v1` capture: running instances whose `expanded_devices` hold a `macvlan` nic with
`parent` equal to the host port the link end names; the address is `volatile.<nic>.hwaddr`; a
nic of another type, or a stopped guest, gives nothing).

Order and the rules around e:

- Port down (c) and LLDP naming another device (d) beat everything. An LLDP proof beats e.
- A contradiction beats an address proof. An address seen on both the declared port and another one,
  with no LLDP proof, is `unobserved`, and names both ports.
- e does not apply on a `ring` link (a blocked ring port makes the neighbour's address appear round
  the other way): without proof it is `unobserved`.
- An address without `port` is no contradiction when the design also links the far device to another
  device than this switch (a host teamed over two switches; any link kind but `tunnel`), or links it
  on another port of this switch: `unobserved`, `is on <port>, not on this port`. A device linked
  only to this switch still goes red. An address with `port` is exact: seen on the port declared
  for the device's other cable it is `differs` (two cables swapped).
- **Not seen is never red and never ok** (how long the switch keeps an address depends on its configured ageing time). It says
  `not seen in this read: nothing on this port`, `N addresses on this port, none declared for <device>`,
  or `no hardware address is known for <device>`. `unobserved` with `no capture` is a different word
  and means no port look at all. A far end outside the model (`plant`, `oob`, `site`) has no address:
  only a down port is judged.
- No capture, unreadable (a row or block that cannot be parsed, or a `source` that is not the
  switch's `mgmt`, as for the `present` check), partial or unreachable: as every other check
  (section 5). A partial port look proves nothing.
- Stale: as every layer. When the proof joins two captures (port look plus the Incus capture or
  `version.txt`), the finding is stale if either is, and `evidence` names both. An address the design
  itself holds needs no second capture.
- An `addr` value held by two devices of the design (an HA pair's virtual address) proves nothing
  and contradicts nothing. LLDP Chassis ID proves the host, not which of its ports; a guest's address
  counts as tied to its port, like a `hwaddr` with `port`. One address of the device on the declared
  port and another elsewhere is `ok` (a host with several NICs).
- An LLDP file where a block repeats Local Interface, Chassis ID or Port ID, or a `Local Interface`
  line does not follow a blank line, is `unreadable`: a neighbour's own text could forge it.
- A webstax switch at both ends: each end is judged; a contradiction from either fresh end wins,
  else a proof from either fresh end is enough. An unread or stale end is named in `observed` and is
  neither proof nor contradiction while the other end is fresh.

**Live ports with no link.** For a switch with a good port look, each port whose link is not Down and
that no link of the design names is one `unexpected` finding (`link/<switch>/<port>/port`), never open.

**Limits.** "Seen on this port" means the address was reached through that port: another switch could
sit in between. If a switch printed raw line breaks from a neighbour's text, a forged LLDP block could not be told from a real one (not seen on real hardware). The port look is three reads 45 seconds apart; a device that sends nothing in that time
is not seen, and that is `unobserved`, not a fault.

## 4. The finding record

`--json` carries **every finding, including `ok`.** That lets a later `reef gap diff` tell a
gap that was closed from a check that was removed, and lets cuttle cite the capture that showed
a fix worked. The text output hides `ok` by default.

```json
{
  "id": "bmc/node3/firmware/bios",
  "layer": "bmc",
  "entity": "node3",
  "check": "firmware",
  "key": "bios",
  "status": "differs",
  "freshness": "fresh",
  "open": true,
  "expected": "1.9a",
  "observed": "1.7",
  "design": {"file": "site.yaml", "path": "devices.node3.bmc.firmware.bios"},
  "evidence": [{"file": "redfish-inventory/v1/node3/2026-12-12T081000Z/Systems-1.json",
                "taken_at": "2026-12-12T08:10:00Z"}],
  "tests": ["hw-03"],
  "closer": "tool"
}
```

- **IDs are `layer/entity/check[/key]`**, built from design-side names only. `key` separates the
  pieces of one check (each firmware component, each BIOS setting, each config block), so each
  can be closed on its own. For the baseline layer the entity is the test ID:
  `baseline/hw-03/result`. The one exception is `unexpected` findings, which have no design
  entry: their ID uses the observed name, escaped. Captures of one undeclared switch under several
  kinds are a finding each, `switch/<target>/present/<kind>`; so is one of a declared switch under
  the kind of another OS than its own. Such a capture is listed and never open, and the switch is
  judged by those of its own OS.
- **`entity`** is the name as written in the design (`HW-03`); only the `id` is escaped.
- **IDs always fit.** If an ID would pass 200 characters, its last segment is cut and ends with
  `-` and the first 12 hex digits of the SHA-256 of the full segment, so it stays unique and
  stable.
- **Evidence paths** are relative to their input root (captures or results), so the output does
  not depend on where the folders sit.
- **`by`** (optional) on an evidence entry of a `baseline` finding is the `by` of the test result
  it came from, i.e. who signed it. It is there only when the result has one and left out
  otherwise (an automatic test has no signer). It is additive: the schema stays `reef.gap/v1`, and
  it changes no status and nothing that is open.
- **`tests`** links a finding to the baseline: the tests whose `covers` include the entity.
- **IDs use only `[a-z0-9._/-]`**, at most 200 characters, never `..` (the rule cuttle applies to
  refs). Design-side names that do not fit are escaped by the loader.
  `unexpected` IDs built from observed text are escaped the same way. Escaping lowercases
  letters and writes any other byte as `_xx` (hex). Names in the design (test IDs, entity IDs)
  may be mixed case; they are matched case-insensitively. Two design names that escape to the
  same ID make the design invalid (exit 2).
- **`request`** (optional, PLC layer) is the newest cuttle request of the service for this
  finding's ID, read from the `requests[]` of the unit's instance capture (no extra capture kind):
  `{id, state, recurred?, held?}`. It appears on an open, agent-closed finding with a request
  behind it, and the same words are appended to `observed` (and the instance file to `evidence`),
  so text and JSON both show what came of it (this version files nothing itself). `held` is set when a person has to look:
  the request was **rejected** ("cuttle request r-1 rejected by a person; not refiled"), or
  three requests ended without closing the gap; the finding stays open and its `closer` becomes
  `person`. An **applied** request is dated by the first capture that lists it as applied
  (cuttle gives requests no apply time); the gap is `recurred` when it is open in a capture taken
  *after* that one (the finding's own evidence capture, which for a `naut-check` finding is not the
  instance capture), never at or before it. `held` and `recurred` need a fresh instance capture. Request ids and states are shown only if
  they are `[a-z0-9-]`, since they come from outside.
- **`closer`** is the check's static default: `tool`, `agent` or `person`. The report does not
  decide how a gap gets closed. Providers and cuttle do that.
- **Secrets are redacted** in `observed` and in config-line keys (password hashes, SNMP
  communities, keys) by the check that parses them.

## 5. Status and freshness

Every finding has two fields. **`status`** says what the comparison found. **`freshness`** says
how old the evidence is. A finding is **open** unless its status is `ok` and its freshness is
`fresh`.

| Status | Meaning | Open | Exit effect |
|---|---|---|---|
| `ok` | observed matches design | only if not fresh | none |
| `differs` | observed, and not what the design says | yes | 1 |
| `missing` | declared, and the capture shows it absent | yes | 1 |
| `failed` | the newest test result is FAIL | yes | 1 |
| `unobserved` | no capture or result to judge from (including a SKIPPED test) | yes | 1 |
| `unreachable` | the newest capture's outcome is `unreachable`, `partial` or `error` | yes | 1 |
| `unreadable` | a capture exists but cannot be parsed (the error is given) | yes | 1 |
| `manual` | a manual test with no signed result | yes | 1 |
| `blocked` | the newest result is BLOCKED, waiting on a named party | yes | 1 |
| `unexpected` | an entity or test the design never declares (brownfield, a stray result) | no | none |
| `unverified` | the design entry is marked unverified | no | none |

| Freshness | Meaning |
|---|---|
| `fresh` | the evidence is younger than its maximum age at `--at` |
| `stale` | the evidence is older; the comparison is still shown, from the old evidence |
| `none` | there is no evidence |

- **On a declared entity, anything extra is `differs`, not `unexpected`.** A switch config block
  the design expects but the running config lacks is `missing`; a block present with different
  lines, or a block the design does not have on a switch the design declares, is `differs`
  (key: the block name). Drift on a declared thing is always an open gap. The one exception is
  a switch with `scope: declared`, whose undeclared running blocks are `unexpected`
  (section 3, "Switch scope"), and a standalone Incus host with `incus.scope: declared`, whose
  undeclared instances are `unexpected` (section 3b, "Host scope"). Declared blocks and guests
  keep `missing` and `differs`. Only these two exceptions exist for what a capture holds;
  a cluster's extras stay `differs`. (A whole capture of a declared switch under another OS is `unexpected`
  too, section 4.)
- Keeping the two apart means a stale finding still shows the last expected and observed values,
  and a gap that goes from fresh to stale does not look like a new problem.
- Maximum ages have defaults per capture kind (Redfish inventory 7 days, running config 24 hours,
  naut check and logix diff 24 hours, Incus and Kubernetes inventories 24 hours, test results 7 days), and the design can set them per site. Before handover a site can tighten
  them; after handover the same report runs every day.
- `bench` (correct on the bench, changes at shipment) is cut from v0. A site in the bench phase
  can carry bench values in its design and change them at shipment, and that design change is
  recorded like any other.
- **Known limit:** a PASS from before a change still counts until it goes stale. Later, a result
  could count as stale when a covered entity's capture has changed since the test ran. That
  needs a definition of "changed" per capture kind, so it waits.

### The colour of a switch on the page

*Not in this repository yet, up to the end of section 5: `reef ui` and `internal/uimodel`.*

The page (`reef ui`, `internal/uimodel` `Tags`) draws a device green only when its tag says
`Proven`. For a switch the rule is: **green when everything in the design is
confirmed by fresh evidence and every test that covers it has passed.** A running line the design
does not mention does not keep it from green. Plainly:

- A finding is set aside (`uimodel.SetAside`, emitted as `notInDesign`) only when its layer is
  `switch`, **the entity's design kind is `switch`**, its status is `unexpected`, it is `fresh`, and
  it is not open. Nothing else is set aside: a stray switch capture filed under a server or host
  stays `unexpected` and blocks green, so every non-switch entity keeps the plain rule.
- Every other finding of the device must be `ok` and `fresh`: `differs`, `missing`, `unverified`,
  `manual`, `unobserved`, a stale capture, a stale extra line, or a covering test with no result,
  failed or stale all stop it being green. `unexpected` in any other layer (an undeclared guest on
  a host) still stops it too.
- An entity of kind `switch` also always needs at least one switch-layer finding that is `ok` and
  `fresh`; `present` is enough when no lines are set aside. A passed test alone is never green: the
  panel says "nothing read from this switch confirms the design" (Go emits it as `Reason`).
- When a switch has set-aside lines, that finding must be something other than `present` (a config
  block or firmware): `present` is `ok` for every switch that was read, so it proves only the
  address. The panel then says "it answered, but the design has no config line or firmware to confirm". Each reason shows only
  when it is the one thing keeping the switch from green.
- The set-aside lines show as "N lines not in the design" in the device panel, in neutral colour
  (also when the device is red or amber); tapping it lists them. They are not alarms and are not
  in the open count. Missing or old evidence never shows green. Other devices keep the plain rule
  (every finding `ok` and `fresh`).

### The colour of a line (a cable)

*Not in this repository yet.*

Go decides it (`internal/uimodel/cable.go`, `Model.lines`, one entry per drawn link in the order of the
page's link list); the page only draws it and never reads a finding's status or text. A cable finding
is matched to its link by its design path (`links[<i>]`, or `links.<id>`); a path that matches no link,
or two findings for one link, makes `reef ui` stop with an error. First rule that fits:

| Colour | When |
|---|---|
| red | `differs`, fresh or stale (stale adds "old read") |
| amber | `unverified` |
| amber | any other stale finding ("old read") |
| green | `ok` and fresh |
| amber | no capture ("not read yet"); a link that names no port says so |
| amber | partial, unreachable or unreadable ("the read failed") |
| amber | any other finding, and any status or freshness word not known ("not seen in this read") |
| grey | no finding: "no cable check for this switch" (a switch at an end) or "no switch can see this" |

Only `ok` and fresh is green. A link with no finding is never amber or green. A link left down on
purpose (`expect: down`) that is as designed is green and drawn faint. Red and amber lines carry a mark
at the middle (× and ○), so colour is not the only sign. A line never changes a device's colour, its
alerts, the where page's areas or a folded branch's ring. Tapping a line (a wide invisible hit area, under
the devices) shows both ends, the words, what the design says and the evidence with its time; "seen on this
port" adds that another switch could sit in between. A device's panel lists its cables; a switch's lists
the live ports with no cable in the design (`unexpected`, check `port`) as a count, never an alarm. The page
with the tree counts the cables once (green, red, amber, and grey as one number with its two reasons). The
where page lists open cable gaps under their own heading, "Cables"; they still count in the total. The
rack room draws the same colours and list, not the hmi library's own live check.

### The ring round a folded branch

*Not in this repository yet.*

In the tree and the 3D view, a folded branch is ringed by the worst state of every device hidden in it (worst first: red, amber, signed only, nothing read, nothing checked, green). It is green only when **every** hidden device is confirmed green; one never-checked or signed-only device keeps it off green, and an empty branch is never green.

### Signed only: the colour of a device reef has not read

*Not in this repository yet.*

Green always means reef read the device itself. For a device that is **not a switch** (guests,
services and clusters keep today's result, and a switch keeps the guards above), when every finding
is `ok` and `fresh` but **none of them is outside the `baseline` layer**, only passed tests cover it. The page
draws it with its own look (neutral blue-grey with a dashed outline; `Tags` emits `SignedOnly`,
and `Proven`, `Warning` and `Fault` are all false). Its panel says "signed only: <name>, <date>"
(the evidence entry's `by` and the result's own time), or "test only: passed <date>" for a result
with no `by`, and "reef has not read this device". A finding that is wrong, unproven or stale wins:
red and amber stay as they are, so one failed, stale or unsigned covering test among passed ones is
not signed only. A fresh, ok finding of the device's own (a capture reef read) makes it green again.

### Where are we (the `where` tab)

*Not in this repository yet.*

All counting is in Go (`internal/uimodel/where.go`, `since.go`); the page only draws it.

- An **area** is the outermost place a device is in (follow `in`, and a rack's site, upward).
  Devices in no place are the row "no area"; none is dropped. Only devices are counted, not guests.
- Per area, and as a total: **designed** (devices the design puts there), **checked** (of those, at
  least one fresh finding outside `baseline` that cites a capture; a stale capture, no capture, or a
  passed test alone is not checked), **confirmed** (drawn green), **signed only**, **wrong**,
  **unproven**, **nothing checked**, and **open gaps**. Each device is in exactly one of the five
  states, which are the states the views draw (`Tags` member `State`; `telemetry: none` is nothing
  checked), so the five add up to designed. There is no percentage and no score.
- A test that covers devices in several areas is one open gap: it counts in each of those areas
  and once in the total, so the rows can add up to more than the total. Open gaps that belong to
  no device (a service, a cluster, a test covering only guests) have their own row. The total is
  the report's own open count.
- Order: areas with something wrong, then most open gaps, then natural name. Areas where nothing is
  checked and nothing is open fold into one row with a count.
- **What changed** (`reef ui --since <older gap.json>`), compared by finding ID: *new* (open now,
  not open or not there before), *evidence went stale* (open now only because the evidence got old,
  with the same ok status), *closed* (open before, in this report, not open now), *another status*
  (still open, from one status to another), and *no longer in the report* (open before, not in this
  report at all; never counted as closed). If the design hash differs the page says only that
  files in the site folder changed. `reef ui` exits 2
  for a wrong schema, an unreadable file, or a `--since` report newer than `--gap` (the same time is
  allowed). Without `--since` the page says no earlier report was given and names the flag.

## 6. Output and exit codes

- **Text** (default): the time used, the design hash, counts by status and freshness, then open
  findings grouped by layer and then entity, one line each: ID, status, expected against
  observed, freshness, closer.
- **`--json`**: `{"schema": "reef.gap/v1", "at", "design", "summary", "findings": [...]}`.
  Findings are sorted by ID with keys in a fixed order, so the output is byte-stable.
- **Exit codes:** `0` when no finding is open, `1` when any is, `2` when the design cannot be
  loaded or is invalid, or the usage is wrong (including a captures or results folder that does
  not exist, or whose kind folders are links; a site with nothing recorded yet passes an empty folder). A bad capture is a finding (`unreadable`), not an
  exit-2 error, so one broken file does not hide the rest.
- **Done** means exit 0, with at least one test in `tests.yaml`, every baseline finding `ok` and
  `fresh`, and no `unverified` entity covered by a test. An empty plan is never done.

## 7a. Importing existing evidence

*Not in this repository yet: `reef import` and `internal/ingest`.*

Evidence that earlier tooling left behind can be turned into the folders of section 2 with
`reef import` (package `internal/ingest`, pure; the CLI opens the files and writes the output,
and refuses to overwrite). It never guesses a time:

- `reef import redfish --in dump.json --out <captures> --target <id> --taken-at <RFC3339>`:
  the input is one JSON object, URL path -> response body, for one BMC. The bodies the checks
  read are copied byte for byte into a `redfish-inventory/v1` capture; the rest are counted and
  left out. A dump missing some of them is `partial`; one with none is refused.
- `reef import switch --running cfg.txt [--version v.txt] [--vlan l.txt] --os <os> --out <captures> --target <id> --taken-at <RFC3339>`:
  wraps saved text as a `running-config/<os>/v1` capture. A file time is never used.
- `reef import results --in results.json --out <results> --site <name> --stamp-layout <layout> --tz <zone> [--map IN=PASS,...]`:
  the input is `{run, results:[{id, status, detail, by}]}`. The run stamp is read in the stated
  zone and becomes the run folder and every entry's `at`. A status word that is not mapped to
  PASS, FAIL, BLOCKED or SKIPPED is an error naming it.

- `--source` is required for the two capture importers. It is the caller's claim of the address
  the evidence came from, and the checks trust it (they compare it with the design's address).
  `--target` and `--os` must match `[A-Za-z0-9._-]+`.
- A BMC dump body that is not a JSON object (null, a string, an array) counts as missing, so the
  capture is `partial`. A repeated key in the dump is refused.
- Results: `--tz` must name an IANA zone (`Local` is refused, so a run never depends on the
  machine). The layout must carry year, month and day, and a stamp must round-trip through it,
  so a time inside a clock-change gap is refused. A stamp in the repeated hour at a clock change
  is ambiguous and is read as the first of the two; state `--tz UTC` or use a stamp that
  carries an offset where that matters.
- Files are created exclusively (never replaced), `capture.json` and `results.json` last, and a
  failed import removes what it wrote.

Site-specific mapping (names, test IDs, design files) stays outside the repo.

## 8. Follow-on

- **`reef gap diff <old.json> <new.json>`**: gaps opened, gaps closed, checks added or removed.
  It is the drift view that cuttle and the build interface will watch. The v1 schema already
  carries what it needs (`ok` findings, stable IDs), so it needs no schema change.
