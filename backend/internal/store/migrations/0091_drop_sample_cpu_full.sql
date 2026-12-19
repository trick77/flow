-- The full CPU pressure was stored and shown nowhere; flowd's admission gate reads its own.
ALTER TABLE system_samples DROP COLUMN cpu_full_avg10;
