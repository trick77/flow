-- The ledger records no check runs: the gate that would have written them was never built, and flowd's load
-- admission records its waits as metering_waits (check_queue).
DROP TABLE metering_check_runs;
