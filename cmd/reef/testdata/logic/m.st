PROGRAM PSt
(* Your control logic. The tags in nautilus.yaml are in scope as they
   are — no declaration needed: field inputs are written before the
   scan, outputs collected after. VAR is program state, retained across
   scans. Naming a tag in VAR_EXTERNAL stays legal (IEC's explicit form)
   and must then agree with its type: in nautilus.yaml —
       VAR_EXTERNAL
           Setpoint : REAL;
       END_VAR *)
VAR
    err : REAL;
END_VAR

err := Setpoint - Sensor;
Actuator := LIMIT(0.0, err, 100.0);
END_PROGRAM
