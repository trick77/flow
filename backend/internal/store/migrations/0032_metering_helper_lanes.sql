-- A helper call's prompt total, its cache-read and cache-write tokens, beside input_tokens (now the uncached
-- remainder, as in metering_turns), and its reasoning tokens, part of output_tokens. prompt_tokens is llmwire's
-- prompt total, cache included: reported by the endpoint on the OpenAI shape, the sum of the three input lanes on
-- Messages; NULL = no prompt count reported. The lanes are nullable too: NULL = the endpoint did not report the
-- lane. Rows written before this migration hold the whole prompt (cache included) in input_tokens and NULL lanes;
-- their prompt_tokens is backfilled from input_tokens, which held exactly llmwire's prompt total until now.
-- No CHECK: counts are stored as reported, no range enforced.
ALTER TABLE metering_helper_calls ADD COLUMN prompt_tokens INTEGER;
ALTER TABLE metering_helper_calls ADD COLUMN cache_read_tokens INTEGER;
ALTER TABLE metering_helper_calls ADD COLUMN cache_write_tokens INTEGER;
ALTER TABLE metering_helper_calls ADD COLUMN reasoning_tokens INTEGER;
UPDATE metering_helper_calls SET prompt_tokens = input_tokens WHERE outcome = 'ok' AND input_tokens > 0;
