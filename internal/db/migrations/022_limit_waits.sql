-- limit_waits holds one row for each session key whose work waits for the reset of a limit.
CREATE TABLE limit_waits (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    stamp       TEXT NOT NULL,              -- 4 hex characters for the buttons
    session_key TEXT NOT NULL UNIQUE,
    session_id  TEXT NOT NULL,
    user_id     TEXT NOT NULL,              -- the owner who started the turn
    entry       TEXT NOT NULL,
    state       TEXT NOT NULL,              -- waiting | running | stopped
    reset_at    INTEGER NOT NULL DEFAULT 0, -- Unix ms, 0 = not known
    next_at     INTEGER NOT NULL,           -- Unix ms, the time of the next start
    since       INTEGER NOT NULL,           -- Unix ms, the start of this wait
    tries       INTEGER NOT NULL DEFAULT 0, -- tries in a row
    continues   INTEGER NOT NULL DEFAULT 0, -- continuations since the last message of the owner
    outside     TEXT NOT NULL DEFAULT '{}'  -- JSON of tools.OutsideFacts
);
ALTER TABLE cron_jobs ADD COLUMN limit_since INTEGER NOT NULL DEFAULT 0;
ALTER TABLE cron_jobs ADD COLUMN limit_tries INTEGER NOT NULL DEFAULT 0;
ALTER TABLE cron_jobs ADD COLUMN limit_used_tools INTEGER NOT NULL DEFAULT 0;
ALTER TABLE cron_jobs ADD COLUMN limit_reset INTEGER NOT NULL DEFAULT 0;
