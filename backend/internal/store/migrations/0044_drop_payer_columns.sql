-- The ledger no longer records who paid for a turn: a session's cost is the one at API prices, whatever the credential.
ALTER TABLE metering_turns DROP COLUMN credential_mode;
ALTER TABLE metering_turns DROP COLUMN api_equivalent_usd;
ALTER TABLE metering_turn_models DROP COLUMN credential_mode;
ALTER TABLE metering_turn_models DROP COLUMN api_equivalent_usd;
