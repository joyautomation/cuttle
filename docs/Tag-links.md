# Tag links: a unit that reads tags of another one

A unit can read tags of another unit of the same instance, over an MQTT broker on the same machine. It can only
read: nothing goes back to the owner.

> **Links need naut 0.25.0 or newer.** An older one doesn't connect to a broker that comes up after it, and starts
> 30 s late when the broker hangs. A naut that you build yourself goes by the time of its commit: build it from one that has
> `a5527c0c` in its history, or it passes for one that fits and isn't. With an older one Cuttle checks links and shows them on the card, and runs every unit with its
> links cut off, whatever `--link-broker` says. The log and the front page say so.

## What a link is good for, and what it isn't

- **A link's values aren't proven.** Any program on the machine can publish as `well-1`. Logic that protects people or
  equipment doesn't belong on a link. Keep it in the unit that has the sensor.
- **Look at `<prefix>__Online`.** It is TRUE while the owner answers, and FALSE from the first scan until the owner is
  first heard. It is always FALSE when links are cut off. Logic that uses a linked value has to say what holds then.
  `cuttle check` warns, and the card says so, when nothing in the reader looks at it.
- **A hang shows late.** When the owner ends, `__Online` falls at once. When the owner hangs, its values are marked as stale after
  about 19 s, and `__Online` falls after about 45 s. The values stand still until then. When the broker hangs, `__Online` falls after about 17 s. So logic can work with a value that
  is up to 45 s old.
- **Nothing is kept.** After a restart of the reader, a linked tag starts at zero until the owner is heard.
- **A scan never waits for a link.** Owner and reader scan on time with a broker that is gone or hangs. Only a reader's
  first scan waits: when the broker hangs, a reader starts 2 s later than it would.

## The broker

Give `cuttle serve` a broker on this machine that wants no password:

```sh
cuttle serve ... --link-broker tcp://127.0.0.1:1883
```

**With this flag, every unit publishes all its tags to that broker, not only those that another unit reads.** Every
program on the machine that can reach the broker can read them, and can publish as any unit. Let the broker listen on
127.0.0.1 only.

Without the flag, no unit publishes, and one with links starts with its links cut off. An instance that follows a
builder takes the flag too: a link never leaves the machine.

**Give each `cuttle serve` a broker of its own.** Two of them on one broker with units of the same name would read each
other's tags, and the units would push each other off the broker.

A unit whose `nautilus.yaml` has a `sparkplug:` section of its own keeps that one. No other unit can read it over a link.

## Write a link

An agent does this when a request asks for it. Agents are told of links only when `cuttle serve` runs with a broker and a
naut that fit. When a change brings a link without them, the card says before the approval that no value will come, and why.

By hand, write `units/<reader>/links.yaml`:

```yaml
reads:
  - from: well-1          # the unit that has the tags
    prefix: W1            # here they are W1_Level and W1_Pump1
    tags:
      - { tag: Level, type: LREAL, unit: m, desc: "Level of well 1" }
      - { tag: Pump1, type: Pump }
types:                    # only for a structure: the fields that are read
  - name: Pump
    fields: [{ name: Run, type: BOOL }, { name: SpeedHz, type: LREAL }]
```

A type is BOOL, one of the integers from SINT to ULINT, REAL, LREAL, STRING, or a structure under `types:`. It is exactly the one that the tag has
at its owner.

Then, from the root of the tree, with naut on `PATH`:

1. Run `cuttle links`. It makes `links_manifest.yaml`, `links_types.st` and `tags/links.yaml` in the reader's folder. Commit
   them, and don't edit them: the checks make them again and compare.
2. List `tags/links.yaml` under `tag-files` in the reader's `nautilus.yaml`.

To take the last link away, write `reads: []`, take `tags/links.yaml` out of `tag-files`, and run `cuttle links`: it
removes `links.yaml` and the files made from it.

## Two requests, not one

The units of a request restart one after another, and one of them can be rolled back alone. So both ends of a link never
change in one request:

- **A new tag, or one with a new type:** first a request that changes the owner. Once it is applied, another one that reads the tag.
- **A tag that another unit reads:** first a request that takes it out of the reader's `links.yaml`. Once it is applied,
  another one that removes the tag or changes its type.

The checks refuse a request that does both, and say which half comes first. An owner's structure may get more fields
under its readers.

**A revert is never held up by a link.** When it breaks one, by leaving a reader with a tag that is gone or has another type, the card
names reader, tag and owner in red, and approving takes a second step that accepts it. No value comes over that link
until another request mends it. Until then later requests get a warning for that link, and still fail the checks
for a new one. A later revert shows it too, and asks again only for a link that it breaks itself, or worse than it was.

## When an owner doesn't have what is read

naut takes a tag that the owner doesn't have, or has as another type, without a word: the reader sees zero, or the last value,
and `__Online` is TRUE. So Cuttle compares both each time that a reader starts, and **cuts the link** to an owner that
doesn't fit. Its tags are marked as not connected, and `__Online` is FALSE. The reader's other links go on.

- **A reader that runs is never restarted for it.** When its owner changes under it, the front page says so in red and names the tags.
- **A revert that breaks a link restarts the reader first**, with the link cut. Then the owner follows. The card
  says which links those are before the approval. If the owner doesn't take the revert and goes back, the reader starts once more, linked again.
- **A revert that takes a tag away from both sides** restarts the reader first, without the read, and then the owner. If the
  reader doesn't take the revert and goes back to its old version, the owner follows all the same. For the seconds until the
  reader starts once more with the link cut, it works with a tag that the owner no longer has, and `__Online` is TRUE.
- **A change that mends a link** and restarts only the owner leaves the link cut until the reader starts again (see [below](#start-one-unit-again)). The
  front page says that it fits again.
- **An owner that runs and doesn't answer within 5 s** counts as one that doesn't fit: the link is cut. One that doesn't run
  doesn't count: its link stays on. Once it runs, it is compared for the front page.
- **The names of a structure's fields count to the letter.** In a program `Hz` and `hz` are one field. A link takes them for two, and
  the reader would see zero. So Cuttle compares the names that the owner says, and the checks do too. When the
  owner doesn't say them, the link is cut.
- For the types of the fields, Cuttle asks naut, with one `naut check` on a copy of the owner's files for all that is read of it.
  When that takes longer than the reader's start may wait, the link is cut, and the answer is there for the next start. It
  is kept for each version of the owner and its naut in `links/` in the state folder. On the builder this runs in the checks' sandbox. **An instance that follows has no
  sandbox:** there it runs as the units do, the same naut on the same signed version, with an empty home and nothing else in
  its environment than `PATH`. It isn't given the saved values or the state folder, and it is ended when its time is over.

## When a value doesn't come

The front page says why, for each unit that reads another one:

| It says | What to do |
|---|---|
| no broker is set | Start Cuttle with `--link-broker` |
| naut is too old for links | Start Cuttle with the naut that the line names |
| the broker isn't there | Start the broker. The units connect again by themselves |
| the broker takes connections and doesn't answer | Restart the broker |
| the owner doesn't run here | Start the owner, or see why it ended |
| the owner doesn't publish | Look at the owner's log |
| Cuttle cut the link, and some tags | The owner doesn't have them, or has another type there. File a request that mends one of the two |
| the link was cut, and what runs now fits again | [Start the reader again](#start-one-unit-again) |
| Cuttle cut the link, and the tags couldn't be compared | Look at the owner's log. Once it runs well, [start the reader again](#start-one-unit-again) |
| the reader shows wrong values | The owner changed while the reader ran, and the link isn't cut. File a request that mends one of the two. To have the link cut until then, [start the reader again](#start-one-unit-again) |
| `links_manifest.yaml` can't be read | Run `cuttle links` and commit what it makes |
| they run different versions | Apply again. One of the two units stayed on an older version |

To find out why a value doesn't come, Cuttle itself connects to the broker, about every 5 s for as long as a unit
that reads another one runs. It publishes and subscribes to nothing.

### Start one unit again

Cuttle has no button for it. File a request that adds a comment to `units/<reader>/links.yaml`: once it is approved, the reader
restarts. A change to programs, tests or `.md` files alone may not restart it. Restarting
`cuttle serve` does it too, and restarts every unit on that machine.
