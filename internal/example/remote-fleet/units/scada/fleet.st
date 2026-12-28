(* fleet.st — rollups over the whole consumed fleet, plus the plant's own
   local chlorine analyser. A site's data tag reads the zero of its type
   (quality notConnected) until the site first births, so __Online guards
   every one of them below: a never-birthed site must not count as a
   zero reading (nautilus.joyautomation.com/guides/sparkplug-host/). *)
PROGRAM Main
VAR_EXTERNAL
    Well1__Online     : BOOL;
    Well2__Online     : BOOL;
    Booster1__Online  : BOOL;
    SitesOnline       : INT;

    Well1_Pump1       : Pump;
    Well2_Pump1       : Pump;
    Booster1_Pump1    : Pump;
    Booster1_Pump2    : Pump;
    AnyPumpRunning    : BOOL;
    Well1_Flowing     : BOOL;
    Well2_Flowing     : BOOL;
    Booster1_P1Flowing: BOOL;
    Booster1_P2Flowing: BOOL;

    Booster1_FM1_FlowLps : LREAL;
    SystemDemandLps   : LREAL;

    Booster1_TankLevel : LREAL;
    TankLevelPct       : LREAL;
    TankLowSP          : LREAL;
    TankLowAlm         : BOOL;

    CL1_ResidualPpm    : LREAL;
    ResidualLowSP      : LREAL;
    ChlorineResidualLowAlm : BOOL;
END_VAR

SitesOnline := 0;
IF Well1__Online THEN
    SitesOnline := SitesOnline + 1;
END_IF;
IF Well2__Online THEN
    SitesOnline := SitesOnline + 1;
END_IF;
IF Booster1__Online THEN
    SitesOnline := SitesOnline + 1;
END_IF;

AnyPumpRunning := (Well1__Online AND Well1_Pump1.Run)
    OR (Well2__Online AND Well2_Pump1.Run)
    OR (Booster1__Online AND (Booster1_Pump1.Run OR Booster1_Pump2.Run));

(* What the screen's pipes show flowing: its pump runs and its site is there
   to say so. A dark site's last Run = TRUE must not keep a line moving. *)
Well1_Flowing := Well1__Online AND Well1_Pump1.Run;
Well2_Flowing := Well2__Online AND Well2_Pump1.Run;
Booster1_P1Flowing := Booster1__Online AND Booster1_Pump1.Run;
Booster1_P2Flowing := Booster1__Online AND Booster1_Pump2.Run;

(* The system's own flow demand: Booster 1's discharge flow meter,
   guarded on the node's __Online (the meter is a node-level metric here:
   the phase-1 copy has no Sparkplug device scope; field.yaml's original
   published it as device FM1). *)
IF Booster1__Online THEN
    SystemDemandLps := Booster1_FM1_FlowLps;
ELSE
    SystemDemandLps := 0.0;
END_IF;

(* The tank rollup — one site's reading, guarded the same way every other
   fleet value is. A dark Booster 1 reads as an empty tank, not a frozen
   last-known level: conservative, and consistent with "never trust a
   dead site's last value" everywhere else in this project. *)
IF Booster1__Online THEN
    TankLevelPct := Booster1_TankLevel;
ELSE
    TankLevelPct := 0.0;
END_IF;
TankLowAlm := TankLevelPct < TankLowSP;

(* The plant's own local device — no Sparkplug __Online to guard on; a
   disconnected Modbus source just holds its last-read value, same
   contract as every other field driver in this codebase. *)
ChlorineResidualLowAlm := CL1_ResidualPpm < ResidualLowSP;
END_PROGRAM
