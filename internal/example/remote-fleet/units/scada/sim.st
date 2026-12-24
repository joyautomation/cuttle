(* The simulated plant behind the SCADA screen. With no field unit connected,
   this task moves the values the screen shows: the well pumps follow
   overview.fbd's Well1Called/Well2Called, and the tank balances what they
   bring in against a demand that rises and falls every six minutes.

   Only nautilus.yaml runs it; field.yaml reads the real units. A test that
   sets these values itself says `suspend: [sim]`. *)
PROGRAM Sim
VAR_EXTERNAL
    Well1Called, Well2Called : BOOL;
    Well1_Pump1, Well2_Pump1 : Pump;
    Well1_Pump1_SpeedSP      : LREAL;
    Well1_WellLevel, Well2_WellLevel : LREAL;

    Booster1_Pump1, Booster1_Pump2 : Pump;
    Booster1_TankLevel       : LREAL;
    Booster1_FM1_FlowLps     : LREAL;
    Booster1_DischargePress  : LREAL;

    CL1_ResidualPpm          : LREAL;
    SimDtS                   : LREAL;
END_VAR
VAR
    tSec : LREAL;
    (* each well pump's starter: what it is doing, and for how long *)
    on1, on2 : BOOL;
    held1    : LREAL := 999.0;
    held2    : LREAL := 999.0;
    swing, demand, fill, hz1, hz2, lead : LREAL;
    lagOn    : BOOL;
    settled  : BOOL;
END_VAR
VAR CONSTANT
    (* A starter holds what it last did this long, so a level sitting on a
       setpoint can't toggle a pump. *)
    LeadMinS   : LREAL := 30.0;
    BackupMinS : LREAL := 90.0;
    PeriodS    : LREAL := 360.0;
    TwoPi      : LREAL := 6.2831853;
    (* tank %/s: the mean demand, and what one well pump gives at 45 Hz *)
    UnitFlow   : LREAL := 0.40;
END_VAR

tSec := tSec + SimDtS;
swing := SIN(tSec / PeriodS * TwoPi);
(* In the first second the dispatch can still be reading a tank at 0 %. *)
settled := tSec > 1.0;

held1 := MIN(held1 + SimDtS, 999.0);
IF settled AND (Well1Called <> on1) AND (held1 >= LeadMinS) THEN
    on1 := Well1Called;
    held1 := 0.0;
END_IF;
held2 := MIN(held2 + SimDtS, 999.0);
IF settled AND (Well2Called <> on2) AND (held2 >= BackupMinS) THEN
    on2 := Well2Called;
    held2 := 0.0;
END_IF;

(* Speed ramps at 10 Hz/s to the operator's setpoint, or 45 Hz with none. *)
IF on1 THEN
    IF Well1_Pump1_SpeedSP > 0.0 THEN
        hz1 := LIMIT(20.0, Well1_Pump1_SpeedSP, 60.0);
    ELSE
        hz1 := 45.0;
    END_IF;
ELSE
    hz1 := 0.0;
END_IF;
Well1_Pump1.SpeedHz := Well1_Pump1.SpeedHz + LIMIT(-10.0 * SimDtS, hz1 - Well1_Pump1.SpeedHz, 10.0 * SimDtS);
Well1_Pump1.Run := Well1_Pump1.SpeedHz > 5.0;

IF on2 THEN
    hz2 := 45.0;
ELSE
    hz2 := 0.0;
END_IF;
Well2_Pump1.SpeedHz := Well2_Pump1.SpeedHz + LIMIT(-10.0 * SimDtS, hz2 - Well2_Pump1.SpeedHz, 10.0 * SimDtS);
Well2_Pump1.Run := Well2_Pump1.SpeedHz > 5.0;

(* A well pump gives nothing below 25 Hz. *)
fill := UnitFlow * (MAX(0.0, Well1_Pump1.SpeedHz - 25.0) + MAX(0.0, Well2_Pump1.SpeedHz - 25.0)) / 20.0;
demand := UnitFlow * (1.0 + 0.95 * swing);
Booster1_TankLevel := LIMIT(0.0, Booster1_TankLevel + (fill - demand) * SimDtS, 100.0);

(* A wet well draws down while its pump runs and recovers while it rests. *)
IF Well1_Pump1.Run THEN
    Well1_WellLevel := Well1_WellLevel + (25.0 - Well1_WellLevel) * SimDtS / 120.0;
ELSE
    Well1_WellLevel := Well1_WellLevel + (80.0 - Well1_WellLevel) * SimDtS / 120.0;
END_IF;
IF Well2_Pump1.Run THEN
    Well2_WellLevel := Well2_WellLevel + (25.0 - Well2_WellLevel) * SimDtS / 120.0;
ELSE
    Well2_WellLevel := Well2_WellLevel + (80.0 - Well2_WellLevel) * SimDtS / 120.0;
END_IF;

(* Booster 1: the lead pump always runs and follows demand, the lag joins on
   high flow. *)
Booster1_FM1_FlowLps := 9.0 + 6.0 * swing;
IF Booster1_FM1_FlowLps > 12.0 THEN
    lagOn := TRUE;
ELSIF Booster1_FM1_FlowLps < 8.0 THEN
    lagOn := FALSE;
END_IF;
lead := 42.0 + 8.0 * swing;
Booster1_Pump1.SpeedHz := lead;
Booster1_Pump1.Run := TRUE;
IF lagOn THEN
    Booster1_Pump2.SpeedHz := lead;
ELSE
    Booster1_Pump2.SpeedHz := 0.0;
END_IF;
Booster1_Pump2.Run := lagOn;
Booster1_DischargePress := 62.0 - 1.5 * swing;

CL1_ResidualPpm := 0.50 + 0.05 * SIN(tSec / 95.0 * TwoPi);
END_PROGRAM
