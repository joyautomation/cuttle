# AGENTS.md (system root)

This is a Cuttle system repo: units live under units/<name>/ and each is its own Nautilus project.

- When a decision is needed, write QUESTIONS.md at the root of the repo and stop.
- `units/scada/sim.st` is the simulated plant and moves the values on the screen.
  A new scada test says `suspend: [sim]`, or the plant overwrites what it sets.
- A request never edits `sim.st` unless it is about the simulation.
- Before changing a unit the request didn't name, say so.
- List the existing behaviours a change overrides.
- For a screen from a drawing, follow the drawing and list each deviation.
- On a screen, equipment that carries flow is connected by pipes at its ports.
- Look at the drawn screen when the job allows it: a pipe can go round a pump
  and every check but `cuttle check` stays quiet.
- End with a final message in this shape: `## Summary`, `## Assumptions`, `## Overrides`, `## Units changed`, `## What moves`.
