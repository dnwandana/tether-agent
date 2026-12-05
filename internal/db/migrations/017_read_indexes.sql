-- 017_read_indexes: two indexes for the read queries that grow with the data. The usage
-- report, the dashboard spend, the last answer, the cost of each job, and the stopped-turn
-- read of tether doctor --issues use the first one. The child lists, the aux log, the
-- retention, the scope walk, the trace, and the child cost use the second one.
-- The partial index serves a query only when its WHERE has the exact term role = 'assistant'.
-- An older binary ignores the indexes.

CREATE INDEX IF NOT EXISTS messages_assistant_at ON messages(timestamp) WHERE role = 'assistant';
CREATE INDEX IF NOT EXISTS sessions_parent ON sessions(parent_id);
