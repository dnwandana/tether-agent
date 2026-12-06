-- 018_cache_write_tokens: the prompt tokens that the provider wrote to its cache in each model
-- call. From this migration on, input_tokens holds only the uncached input. An older row has
-- its cache writes inside input_tokens and 0 here, so the sum of input_tokens,
-- cache_read_tokens, and cache_write_tokens is the prompt size for old and new rows.
-- An older binary ignores the column.

ALTER TABLE messages ADD COLUMN cache_write_tokens INTEGER NOT NULL DEFAULT 0;
