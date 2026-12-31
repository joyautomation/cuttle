#!/bin/sh
# The stand-in agent of TestSevenRequestsFromNothing. It knows the seven sentences, and makes for each
# the change that the sentence asks for, on what the ones before it left.
brief=$(cat)
asked() { case "$brief" in *"$1"*) return 0 ;; esac; return 1; }
echo '@cost 0.01'
u=units/tank
tag() { sed -i "s|^# more tags|  - { $1 }\n&|" $u/nautilus.yaml; }

if asked 'The town draws from it. Show me the level.'; then
  if ! asked '20 m3'; then
    printf '1. How much water does a metre of the tank hold? Proposal: 50 m3\n2. How much does the town draw? Proposal: 30 L/s\n' > QUESTIONS.md
    exit
  fi
  mkdir -p $u
  cat > $u/nautilus.yaml <<'X'
name: tank
server: { addr: "localhost:8080" }
retain: {}
tasks:
  - { program: control.st, scan: 100ms }
  - { name: sim, program: sim.st, scan: 100ms }
driver: { type: memory }
# more keys
tags:
  - { name: Level, role: state, type: REAL, init: 3.5, unit: "m", desc: "Level of the tank" }
  - { name: Draw, role: setpoint, type: REAL, init: 30.0, unit: "L/s", desc: "Simulation: what the town draws" }
  - { name: SimLevel, role: state, type: REAL, init: 3.5, unit: "m", desc: "Simulation: the water in the tank" }
# more tags
X
  cat > $u/control.st <<'X'
PROGRAM Control
Level := LIMIT(0.0, SimLevel, 5.0);
END_PROGRAM
X
  # 20 m3 a metre, in steps of 0.1 s.
  cat > $u/sim.st <<'X'
PROGRAM Sim
VAR In : REAL; END_VAR
In := 0.0;
SimLevel := LIMIT(0.0, SimLevel + (In - Draw) / 1000.0 / 20.0 * 0.1, 5.0);
END_PROGRAM
X
  cat > $u/level_test.yaml <<'X'
tests:
  - name: the town's draw lowers the level
    given: { SimLevel: 3.5, Draw: 20.0 }
    steps:
      - advance: 100s
        expect: [ABS(Level - 3.4) < 0.005]
X
  sed -i '/^assign:/d' system.yaml
  printf 'assign:\n  - { unit: tank, on: dev-1 }\n' >> system.yaml

elif asked 'Two pumps fill it'; then
  for p in 1 2; do
    tag "name: P${p}_Hand, role: setpoint, type: BOOL, init: false, desc: \"Pump $p started by hand\""
    tag "name: P${p}_Run, role: output, type: BOOL, init: false, desc: \"Pump $p is told to run\""
  done
  sed -i 's/^END_PROGRAM/P1_Run := P1_Hand;\nP2_Run := P2_Hand;\n&/' $u/control.st
  sed -i 's/^In := 0.0;/&\nIF P1_Run THEN In := In + 40.0; END_IF;\nIF P2_Run THEN In := In + 40.0; END_IF;/' $u/sim.st
  cat > $u/pumps_test.yaml <<'X'
tests:
  - name: each pump gives 40 L/s
    given: { SimLevel: 2.0, Draw: 0.0, P1_Hand: true }
    steps:
      - advance: 100s
        expect: [P1_Run, NOT P2_Run, ABS(Level - 2.2) < 0.005]
      - given: { P2_Hand: true }
        advance: 100s
        expect: [P2_Run, ABS(Level - 2.6) < 0.005]
X

elif asked 'Draw it.'; then
  tag 'name: LevelPct, role: state, type: REAL, init: 70.0, unit: "%", desc: "Level of the tank, of its 5 m"'
  sed -i 's/^END_PROGRAM/LevelPct := Level * 20.0;\n&/' $u/control.st
  cat > $u/tank.mimic.json <<'X'
{
  "title": "Tank",
  "canvas": { "width": 1200, "height": 700 },
  "equipment": [
    { "id": "TK1", "component": "Tank", "x": 500, "y": 120, "width": 240, "height": 400, "bind": { "levelPct": "LevelPct" },
      "panel": { "title": "Tank", "readings": [{ "tag": "Level", "label": "Level", "unit": "m", "decimals": 2 }] } }
  ],
  "labels": [
    { "text": "Level", "x": 800, "y": 160, "as": "row", "width": 320, "bind": "Level", "unit": "m", "decimals": 2, "min": 0, "max": 5 }
  ]
}
X

elif asked 'Keep it between 3 and 4 metres'; then
  tag 'name: Auto, role: setpoint, type: BOOL, init: true, desc: "The level starts and stops the pumps"'
  tag 'name: StartLevel, role: setpoint, type: REAL, init: 3.0, unit: "m", desc: "Under this a pump starts"'
  tag 'name: StopLevel, role: setpoint, type: REAL, init: 4.0, unit: "m", desc: "Over this it stops"'
  tag 'name: Lead, role: state, type: INT, init: 1, retain: true, desc: "The pump whose turn it is"'
  tag 'name: Call, role: state, type: BOOL, init: false, desc: "The level asks for a pump"'
  cat > $u/auto.st <<'X'
PROGRAM AutoLevel
IF Level <= StartLevel THEN
  Call := TRUE;
ELSIF Level >= StopLevel AND Call THEN
  Call := FALSE;
  Lead := 3 - Lead;
END_IF;
END_PROGRAM
X
  sed -i 's/^  - { name: sim,/  - { name: auto, program: auto.st, scan: 100ms }\n&/' $u/nautilus.yaml
  sed -i 's/^P\([12]\)_Run := .*/P\1_Run := SEL(Auto, P\1_Hand, Call AND Lead = \1);/' $u/control.st
  sed -i 's/P1_Hand: true }/P1_Hand: true, Auto: false }/' $u/pumps_test.yaml
  cat > $u/auto_test.yaml <<'X'
tests:
  - name: one pump fills from 3 m to 4 m, and the other one next
    given: { SimLevel: 3.001, Draw: 10.0 }
    steps:
      - advance: 10s
        expect: [P1_Run, NOT P2_Run]
      - advance: 700s
        expect: [NOT P1_Run, NOT P2_Run, Level > 3.9]
      - given: { SimLevel: 2.9 }
        advance: 1s
        expect: [P2_Run, NOT P1_Run]
X

elif asked "If a pump doesn't start, use the other."; then
  for p in 1 2; do
    tag "name: P${p}_Running, role: state, type: BOOL, init: false, desc: \"Pump $p runs\""
    tag "name: P${p}_Failed, role: state, type: BOOL, init: false, retain: true, desc: \"Pump $p didn't start\""
    tag "name: SimP${p}_Stuck, role: setpoint, type: BOOL, init: false, desc: \"Simulation: pump $p doesn't start\""
    sed -i "s/^In := 0.0;/P${p}_Running := P${p}_Run AND NOT SimP${p}_Stuck;\n&/; s/^IF P${p}_Run THEN/IF P${p}_Running THEN/" $u/sim.st
    sed -i "s/^END_PROGRAM/Wait$p(IN := P${p}_Run AND NOT P${p}_Running, PT := T#5s);\nIF Wait$p.Q THEN P${p}_Failed := TRUE; END_IF;\nIF Reset THEN P${p}_Failed := FALSE; END_IF;\n&/" $u/control.st
  done
  tag 'name: Reset, role: setpoint, type: BOOL, init: false, desc: "Clears the pumps that did not start"'
  sed -i 's/^PROGRAM Control/&\nVAR Wait1, Wait2 : TON; Use : INT; END_VAR\nUse := Lead;\nIF Use = 1 AND P1_Failed THEN Use := 2; ELSIF Use = 2 AND P2_Failed THEN Use := 1; END_IF;/' $u/control.st
  sed -i 's/^P\([12]\)_Run := .*/P\1_Run := NOT P\1_Failed AND SEL(Auto, P\1_Hand, Call AND Use = \1);/' $u/control.st
  cat > $u/start_test.yaml <<'X'
tests:
  - name: the other pump runs after 5 s
    given: { SimLevel: 2.9, SimP1_Stuck: true }
    steps:
      - advance: 4s
        expect: [P1_Run, NOT P1_Failed]
      - advance: 2s
        expect: [P1_Failed, NOT P1_Run, P2_Run, P2_Running]
      - given: { SimP1_Stuck: false, Reset: true }
        advance: 1s
        expect: [NOT P1_Failed, P1_Running]
X

elif asked 'Warn me when it is too low or too high.'; then
  tag 'name: TooLow, role: state, type: BOOL, init: false, desc: "The level is under 1.5 m"'
  tag 'name: TooHigh, role: state, type: BOOL, init: false, desc: "The level is over 4.5 m"'
  sed -i 's/^END_PROGRAM/TooLow := Level < 1.5;\nTooHigh := Level > 4.5;\n&/' $u/control.st
  cat > $u/alarms.txt <<'X'
alarms:
  defs:
    - { id: TANK_LOW, tag: TooLow, name: Tank too low, priority: high, on-delay: 2s }
    - { id: TANK_HIGH, tag: TooHigh, name: Tank too high, priority: high, on-delay: 2s }
X
  sed -i "/^# more keys/{
r $u/alarms.txt
}" $u/nautilus.yaml
  rm $u/alarms.txt
  cat > $u/alarms_test.yaml <<'X'
tests:
  - name: low and high
    given: { SimLevel: 1.4 }
    steps:
      - advance: 1s
        expect: [TooLow, NOT TooHigh]
      - given: { SimLevel: 4.7 }
        advance: 1s
        expect: [TooHigh, NOT TooLow]
X

elif asked 'It must never overflow'; then
  tag 'name: LevelBad, role: state, type: BOOL, init: false, desc: "The level sensor gives no value"'
  tag 'name: SimLevelDead, role: setpoint, type: BOOL, init: false, desc: "Simulation: the level sensor gives no value"'
  tag 'name: Full, role: state, type: BOOL, init: false, desc: "The level reached 4.8 m, and no pump runs until it is under 4.6 m"'
  sed -i 's/^Level := .*/LevelBad := SimLevelDead;\nIF NOT LevelBad THEN Level := LIMIT(0.0, SimLevel, 5.0); END_IF;\nIF Level >= 4.8 THEN Full := TRUE; ELSIF Level < 4.6 THEN Full := FALSE; END_IF;/; s/_Run := NOT/_Run := NOT LevelBad AND NOT Full AND NOT/' $u/control.st
  sed -i 's/^  defs:/&\n    - { id: LEVEL_BAD, tag: LevelBad, name: Level sensor gives no value, priority: high, on-delay: 2s }/' $u/nautilus.yaml
  cat > $u/safe_test.yaml <<'X'
tests:
  - name: over 4.8 m no pump runs until it is under 4.6 m, not by hand either
    given: { SimLevel: 4.9, Draw: 0.0, Auto: false, P1_Hand: true, P2_Hand: true }
    steps:
      - advance: 1s
        expect: [NOT P1_Run, NOT P2_Run]
      - given: { SimLevel: 4.7 }
        advance: 1s
        expect: [NOT P1_Run, NOT P2_Run]
      - given: { SimLevel: 4.5 }
        advance: 1s
        expect: [P1_Run, P2_Run]
  - name: a dead sensor stops the pumps
    given: { SimLevel: 2.0 }
    steps:
      - advance: 1s
        expect: [P1_Run]
      - given: { SimLevelDead: true }
        advance: 1s
        expect: [LevelBad, NOT P1_Run, NOT P2_Run]
X
else
  echo 'agent.sh: a request that it does not know' >&2
  exit 1
fi
