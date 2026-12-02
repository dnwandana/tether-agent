-- 016_tool_results: the error flag and the run time of each tool call, and the tool call of
-- each approval decision. The reports of tether doctor --issues and the turn trace read them.
-- An older binary ignores the columns.

-- is_error is 1 or 0 on a tool row. It is NULL on other rows, on older rows, and on a call
-- that a stop cut.
ALTER TABLE messages ADD COLUMN is_error INTEGER;
-- duration_ms is the run time of the tool call, without the time of a file checkpoint. It is
-- NULL on other rows, on older rows, and on a call that a stop cut.
ALTER TABLE messages ADD COLUMN duration_ms INTEGER;
-- tool_call_id is the id of the tool call that asked for the decision, or '' when no tool
-- call asked.
ALTER TABLE approval_log ADD COLUMN tool_call_id TEXT NOT NULL DEFAULT '';
