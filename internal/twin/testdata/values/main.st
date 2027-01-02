PROGRAM Main
VAR_EXTERNAL
  Level : REAL;
  Start : REAL;
  Count : INT;
  Auto : BOOL;
  Own : REAL;
  High : BOOL;
END_VAR
High := Auto AND (Level > Start) AND (Count > 0);
Own := 7.0;
END_PROGRAM
