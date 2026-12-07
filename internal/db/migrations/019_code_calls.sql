-- 019_code_calls: one row for each tool call that an execute_code script made through the
-- RPC server. The rows live as long as their session. A reader limits at to the time window
-- of the execute_code call or of the turn, because a tool_call_id can repeat in a session.
-- An older binary ignores the table.

CREATE TABLE code_calls (
  id INTEGER PRIMARY KEY,
  session_id TEXT NOT NULL,
  tool_call_id TEXT NOT NULL,   -- the execute_code call
  seq INTEGER NOT NULL,         -- the start order in the script, from 1
  tool TEXT NOT NULL,           -- the real tool name
  args_head TEXT NOT NULL,      -- the cleaned main argument, at most 200 runes
  result_bytes INTEGER NOT NULL,
  is_error INTEGER NOT NULL,
  duration_ms INTEGER NOT NULL,
  at INTEGER NOT NULL           -- Unix ms of the start, like approval_log.at
);
CREATE INDEX code_calls_call ON code_calls(session_id, tool_call_id, at);
