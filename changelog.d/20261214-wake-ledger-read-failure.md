## Fixed

- Wake observers report blocked with unknown queue depth when the task ledger cannot be read. Dispatch, consumer stall detection, and exit scoring wait for a complete queue observation.
