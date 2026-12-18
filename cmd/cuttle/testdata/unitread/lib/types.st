TYPE
  PumpMode : (Off, Hand, Auto);
  Pump : STRUCT
    Speed : REAL;
    Mode : PumpMode := Auto;
  END_STRUCT;
END_TYPE
