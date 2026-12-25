-- 021_approval_reason: the reason of a decision of the check model of an auto chat. The
-- approval log and the dashboard show it. An older binary ignores the column.

-- reason is one clean line of at most 300 characters, or '' for a decision with no reason
-- and for an older row.
ALTER TABLE approval_log ADD COLUMN reason TEXT NOT NULL DEFAULT '';
