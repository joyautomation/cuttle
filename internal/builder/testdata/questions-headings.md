# Questions — request r-20261227-0001, round 1

Request: "The backup well comes on too late. Start it earlier, and show its
start level on the screen next to the well." (dev-1, unit `scada`, page `/`)

## What I found

- `units/scada/overview.fbd` calls the backup well (`Well2Called`) when
  `TankLevelPct <= TankLowSP`. `TankLowSP` is a setpoint, currently **30 %**
  (init 30.0 in `nautilus.yaml`, live value 30).
- The same `TankLowSP` also drives the **low-tank alarm**:
  `units/scada/fleet.st` sets `TankLowAlm := TankLevelPct < TankLowSP`, and
  the `TankLow` alarm (high priority, 10 s on-delay) is raised from it.
- So "start the backup well earlier" can't be done by changing a number
  without first choosing whether the low-tank alarm moves too.

## Q1. Should the low-tank alarm move with the backup well's start level?

- **A (recommended).** Give the backup well its own setpoint, e.g.
  `Well2StartSP` (role `setpoint`, `%`, retained, operator-writable), and
  have `overview.fbd` call Well 2 below it. `TankLowSP` stays at 30 % and
  keeps driving only the low-tank alarm. The alarm behaviour is unchanged.
- **B.** Raise `TankLowSP`. It's one change, but the low-tank alarm then
  fires at the new, higher level too, which is earlier and noisier.

## Q2. What level should the backup well start at?

It's 30 % now, and the lead well (`TankHighSP`) starts at 70 %. Please give a
number, for example 40 % or 50 %. It must stay below `TankHighSP` (70 %) so
Well 1 is still the lead.

## Q3. (Minor) How should the start level appear on the screen?

My plan: add a label to `fleet.mimic.json` next to WELL-2, under its
Online/Offline label at about x 210, y 355, reading
`START BELOW <value> %` and bound to the start setpoint. It would show the
value only and not be editable from the mimic. Is that OK, or do you want the
operator to be able to change it from that screen?

## Note

All of this is inside `scada`, the unit the request named. `well-2` and
`sim.st` don't need to change.

Stopping here until Q1 and Q2 are answered.
