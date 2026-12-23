---
{
  "id": "r-20261209-0001",
  "title": "Raise the trip",
  "by": "ana",
  "at": "2026-12-09T18:00:00Z",
  "where": {
    "instance": "dev-1",
    "unit": "lift",
    "page": "/"
  },
  "attachments": [],
  "base": "b1",
  "rounds": [
    {
      "n": 1,
      "kind": "first",
      "runner": "box",
      "agent": "fake",
      "model": "m",
      "cost_usd": 0.5,
      "minutes": 0,
      "commit": "c1",
      "gate": [
        {
          "unit": "lift",
          "step": "check",
          "ok": true,
          "req_ids": [],
          "diagnostics": []
        }
      ],
      "final": {
        "summary": "Raised.",
        "assumptions": [],
        "overrides": [],
        "units_changed": [
          "lift"
        ]
      }
    }
  ],
  "decision": {
    "kind": "approve",
    "by": "ben",
    "at": "2026-12-09T18:00:00Z",
    "round": 1,
    "commit": "c1",
    "tree": "t1"
  }
}
---

# Raise the trip

Raise the trip.
Two lines.

## Questions, round 1

- Which trip?

## Answers

- Q: Which trip?
  A: The high one.

## Comments

- ben (round 1): Fine.
