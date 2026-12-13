-- The usage report reads the status changes whose held interval overlaps its window, by at.
CREATE INDEX metering_status_changes_at ON metering_status_changes (at);
